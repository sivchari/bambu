package bambu

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

// Nozzle is one extruder with its nozzle. Extruder 0 is the only or the right
// one, 1 is the left one; [Model.ExtruderName] has what a model calls them.
type Nozzle struct {
	Extruder    int
	Temperature Temperature
	// Diameter is in millimetres, zero when not reported.
	Diameter float64
	// Material is, for example, "hardened_steel" or
	// "high_flow_tungsten_carbide".
	Material string
	// Flow is empty when the report does not say it.
	Flow   Flow
	Active bool
	// Slot is what the extruder says feeds it: [UnusedSlot] for nothing, nil when
	// the printer does not say.
	Slot *Slot
}

// Nozzle returns the extruder with its nozzle, 0 being the only or the right
// one.
func (s Status) Nozzle(extruder int) (Nozzle, bool) {
	i := slices.IndexFunc(s.Nozzles, func(n Nozzle) bool { return n.Extruder == extruder })
	if i < 0 {
		return Nozzle{}, false
	}

	return s.Nozzles[i], true
}

// NozzleDiameter is the diameter of the nozzle that prints from the slot, zero
// when it is not known or the slot can reach nozzles of different diameters. On
// a direct rack it is that of the hotend the slot leads to.
func (s Status) NozzleDiameter(slot Slot) float64 {
	if !slot.Addressable() {
		return 0
	}

	var diameters []float64

	if s.directRack() {
		for _, h := range s.Rack.Hotends {
			if slices.Contains(h.FedBy, slot) {
				diameters = append(diameters, h.Diameter)
			}
		}
	} else {
		unit, _ := s.Unit(slot.Unit())
		extruder := extruderOf(slot, &unit)
		either := unit.SwitchInput != ""

		for _, n := range s.Nozzles {
			if either || n.Extruder == extruder {
				diameters = append(diameters, n.Diameter)
			}
		}
	}

	if len(diameters) == 0 ||
		slices.ContainsFunc(diameters, func(d float64) bool { return math.Abs(d-diameters[0]) >= 0.001 }) {
		return 0
	}

	return diameters[0]
}

func parseNozzles(p object) []Nozzle {
	device := obj(p["device"])
	extruder := obj(device["extruder"])

	info := map[int]object{}
	for _, n := range list(obj(device["nozzle"])["info"]) {
		info[integer(obj(n)["id"])] = obj(n)
	}

	var out []Nozzle

	// Newer printers describe each extruder, with packed temperatures.
	for _, e := range list(extruder["info"]) {
		head := obj(e)
		temp, _ := unpack(head["temp"])
		n := Nozzle{Extruder: integer(head["id"]), Temperature: temp}
		n.Active = n.Extruder == (integer(extruder["state"])>>extruderActive)&0xF

		nozzle := n.Extruder
		if now, ok := number(head["hnow"]); ok {
			nozzle = int(now)
		}

		t := decodeNozzleType(str(info[nozzle]["type"]), num(info[nozzle]["diameter"]))
		n.Diameter, n.Material, n.Flow = t.diameter, t.material, t.flow

		if now, ok := number(head["snow"]); ok {
			slot := NewSlot((int(now)>>8)&0xFF, int(now)&0xFF)
			if slot.Tray() != 0xFF {
				n.Slot = &slot
			}
		}

		out = append(out, n)
	}

	if len(out) == 0 {
		out = []Nozzle{{
			Temperature: Temperature{Current: num(p["nozzle_temper"]), Target: num(p["nozzle_target_temper"])},
			Active:      true,
		}}
	}

	// A single nozzle is also described by the older top-level fields.
	if len(out) == 1 {
		if out[0].Diameter == 0 {
			out[0].Diameter = num(p["nozzle_diameter"])
		}

		if out[0].Material == "" {
			t := decodeNozzleType(str(p["nozzle_type"]), out[0].Diameter)
			out[0].Diameter, out[0].Material, out[0].Flow = t.diameter, t.material, t.flow
		}
	}

	return out
}

// nozzleType is what a nozzle type of a report says.
type nozzleType struct {
	// base is the type without the diameter that may follow it.
	base     string
	material string
	// flow is zero when the type says nothing about it.
	flow     Flow
	diameter float64
}

// decodeNozzleType reads a nozzle type such as "HS01-0.4": H for a hotend, the
// flow class, the material and, sometimes, the diameter, which stands in for the
// reported one. Older firmware names the material instead, which says nothing
// else.
func decodeNozzleType(code string, reported float64) nozzleType {
	base, size, _ := strings.Cut(code, "-")
	t := nozzleType{base: base, material: base, diameter: reported}

	// The last two characters of a code like "HS01" number the material, as in
	// Bambu Studio (DevNozzleSystem.cpp). A name or an unknown code stays as it
	// is.
	if len(base) == 4 && !strings.Contains(base, "_") {
		metal := ""

		switch base[2:] {
		case "00":
			metal = "stainless_steel"
		case "01":
			metal = "hardened_steel"
		case "05":
			metal = "tungsten_carbide"
		}

		switch {
		case metal == "":
		case base[1] == 'H' || base[1] == 'E':
			t.material = "high_flow_" + metal
		default:
			t.material = metal
		}
	}

	if len(code) < 4 || code[0] != 'H' || strings.Contains(code, "_") {
		return t
	}

	// The second letter names the flow class.
	switch code[1] {
	case 'S', 'A', 'X':
		t.flow = FlowStandard
	case 'H', 'E':
		t.flow = FlowHigh
	case 'U':
		t.flow = FlowTPUHigh
	case 'T':
		t.flow = FlowTPU285
	case 'B':
		t.flow = FlowE3DHigh
	}

	if d, err := strconv.ParseFloat(size, 64); err == nil && d > 0 && d < 10 {
		t.diameter = math.Round(d*10) / 10
	}

	return t
}
