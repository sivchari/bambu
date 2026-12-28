package bambu

import "slices"

// AMSType is the kind of an AMS unit.
type AMSType int

// Kinds of AMS units, numbered as the printer reports them.
const (
	AMSUnknown AMSType = iota
	AMSClassic
	AMSLite
	AMS2Pro
	AMSHT
	AMSLiteMixed
	AMSRackA
	AMSRackB
)

var amsTypeNames = []string{
	"unknown", "AMS", "AMS lite", "AMS 2 Pro", "AMS HT", "AMS lite (mixed)", "rack AMS A", "rack AMS B",
}

// String returns the product name of the kind.
func (t AMSType) String() string {
	if t < 0 || int(t) >= len(amsTypeNames) {
		return amsTypeNames[AMSUnknown]
	}

	return amsTypeNames[t]
}

// AMS is one AMS unit.
type AMS struct {
	ID int
	// HumidityLevel is the printer's own scale from 1 (wet) to 5 (dry).
	HumidityLevel   *int
	HumidityPercent *int
	Temperature     *float64
	// Extruder is the extruder the unit feeds, on printers with two.
	Extruder *int
	// SwitchInput is the input of a filament switcher the unit is on, "a" or
	// "b"; such a unit has no Extruder and feeds either.
	SwitchInput string
	Trays       []Tray
	// Type is AMSUnknown when not reported.
	Type AMSType
	// Drying is nil for a unit that neither dries on request nor reports a
	// drying under way.
	Drying *Drying
}

// Unit returns the AMS unit with the id.
func (s Status) Unit(id int) (AMS, bool) {
	i := slices.IndexFunc(s.AMS, func(a AMS) bool { return a.ID == id })
	if i < 0 {
		return AMS{}, false
	}

	return s.AMS[i], true
}

// Feeds reports whether the unit can feed the extruder, 0 the right one and 1
// the left.
func (a AMS) Feeds(extruder int) bool {
	if a.SwitchInput != "" {
		return extruder == 0 || extruder == 1
	}

	return a.Extruder != nil && *a.Extruder == extruder
}

// The filament switcher of the X2D and H2D lets an AMS unit on one of its two
// inputs feed either extruder. Loading through it names the extruder; a print
// names trays as it does without one, since the sliced file says which nozzle
// prints which filament.
const (
	// noExtruder is what the info of a unit says in place of an extruder when it
	// is not wired to one.
	noExtruder = 0xE
)

// switcherReady reports that an installed switcher has been set up on the
// printer: every AMS unit is on one of its inputs.
func (s Status) switcherReady() bool {
	return s.FilamentSwitcher && len(s.AMS) > 0 &&
		!slices.ContainsFunc(s.AMS, func(a AMS) bool { return a.SwitchInput == "" })
}

func parseAMS(p object, b packed) []AMS {
	ams := obj(p["ams"])
	trays, traysOK := hexBits(ams["tray_exist_bits"])

	var out []AMS

	for _, v := range list(ams["ams"]) {
		u := obj(v)
		unit := AMS{ID: integer(u["id"])}

		// Where tray_exist_bits has the first tray of the unit and how many it has
		// there, for the units whose bits are known.
		first, bits := unit.ID*4, 0
		builtIn := false

		switch kind := unitType(u); {
		case unit.ID >= 0 && unit.ID < 4:
			bits = 4
		case unit.ID == liteUnit && kind == AMSLiteMixed:
			first, bits = firstTrayOfLiteMixed, 4
		case kind == AMSRackA:
			first, bits, builtIn = firstTrayOfA, feederMaximum, true
		case kind == AMSRackB:
			first, bits, builtIn = firstTrayOfB, feederMaximum, true
		}

		if unplugged(ams, unit.ID, unitType(u)) {
			continue
		}

		if level := optional(u["humidity"]); level != nil && *level >= 1 && *level <= 5 {
			unit.HumidityLevel = level
		}

		if percent := optional(u["humidity_raw"]); percent != nil && *percent > 0 {
			unit.HumidityPercent = percent
		}

		// Units without sensors report a temperature of zero.
		if temp, ok := number(u["temp"]); ok && temp > 0 {
			unit.Temperature = &temp
		}

		if info, ok := hexBits(u["info"]); ok {
			unit.Type = AMSType(info & 0xF)

			switch e := int((info >> amsInfoExtruder) & 0xF); {
			case e < noExtruder:
				unit.Extruder = &e
			case e == noExtruder && set(b.aux, auxSwitcher):
				// The input is 0 for B and 1 for A (DevFilaSystem.cpp).
				switch (info >> amsInfoSwitchInput) & 0xF {
				case 0:
					unit.SwitchInput = "b"
				case 1:
					unit.SwitchInput = "a"
				}
			}
		}

		for _, t := range list(u["tray"]) {
			tray := parseTray(unit.ID, obj(t))
			if id := tray.Slot.Tray(); traysOK && id >= 0 && id < bits {
				if trays&(1<<(first+id)) == 0 {
					tray = Tray{Slot: tray.Slot}
				} else if _, ok := obj(t)["tray_type"]; ok && !builtIn {
					// A spool the printer does not know has a type too, a blank one.
					// A P3C was reported to set the bits of its empty built-in slots
					// as well (https://github.com/greghesp/ha-bambulab/issues/2487).
					tray.Present = true
				}
			}

			unit.Trays = append(unit.Trays, tray)
		}

		out = append(out, unit)
	}

	return out
}

// unitType returns the type of a unit as its info field tells it.
func unitType(unit object) AMSType {
	info, _ := hexBits(unit["info"])

	return AMSType(info & 0xF)
}

// unplugged reports whether the presence bits say that a unit is gone, which a
// partial report does not take out of the list. The bits are numbered as in
// Bambu Studio; a unit without a known bit counts as present.
func unplugged(ams object, id int, kind AMSType) bool {
	exist, ok := hexBits(ams["ams_exist_bits"])
	if !ok {
		return false
	}

	var bit int

	switch {
	case kind == AMSLiteMixed:
		bit = 12
	case kind == AMSRackA:
		bit = 13
	case kind == AMSRackB:
		bit = 14
	case id >= firstHT && id <= lastHT:
		bit = 4 + id - firstHT
	case id >= 0 && id < 4:
		bit = id
	default:
		return false
	}

	return !set(exist, bit)
}
