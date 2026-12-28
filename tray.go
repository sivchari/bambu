package bambu

import (
	"slices"
	"strings"
)

// Tray is a filament position.
type Tray struct {
	// Slot is what commands name the tray by.
	Slot Slot
	// InUse reports that the filament of the tray is in a nozzle: an extruder or
	// tray_now names it. With one nozzle, tray_now 254 is the external spool, and
	// also holder 254 of a rack. With two, tray_now does not say which it means:
	// 255 counts as [ExternalSpool] unless every extruder says what feeds it, and
	// 254 counts as [ExternalSpoolLeft] even then.
	InUse bool
	// Loaded reports that the printer knows which material is in the tray.
	Loaded bool
	// Present reports the AMS's physical detection, true when it has none.
	Present  bool
	Type     string
	SubBrand string
	// FilamentID is the filament id of the preset, for example "GFA00".
	FilamentID string
	// Color is RRGGBBAA.
	Color string
	// Remain is the remaining filament in percent, nil when unknown.
	Remain               *int
	MinNozzleTemperature int
	MaxNozzleTemperature int
	// RFID reports a spool with an RFID tag, which sets the slot itself.
	RFID bool
	// K is the flow dynamics factor in use, zero when not reported.
	K float64
	// FlowProfile is the index of the selected flow dynamics profile, -1 for the
	// default.
	FlowProfile *int
}

// Tray returns what the printer reports for a slot: a tray of an AMS unit, or an
// external spool or holder.
func (s Status) Tray(slot Slot) (Tray, bool) {
	// A tray that was reported with ids out of range has the zero Slot too.
	if slot == 0 {
		return Tray{}, false
	}

	trays := s.ExternalSpools

	if !slot.fromOutside() {
		unit, _ := s.Unit(slot.Unit())
		trays = unit.Trays
	}

	i := slices.IndexFunc(trays, func(t Tray) bool { return t.Slot == slot })
	if i < 0 {
		return Tray{}, false
	}

	return trays[i], true
}

func parseTray(unit int, t object) Tray {
	tray := Tray{
		Slot:                 NewSlot(unit, integer(t["id"])),
		Type:                 str(t["tray_type"]),
		SubBrand:             str(t["tray_sub_brands"]),
		FilamentID:           str(t["tray_info_idx"]),
		Color:                str(t["tray_color"]),
		MinNozzleTemperature: integer(t["nozzle_temp_min"]),
		MaxNozzleTemperature: integer(t["nozzle_temp_max"]),
	}
	tray.Loaded = tray.Type != ""
	tray.Present = tray.Loaded
	// An empty and an all-zero tag id both mean that there is no tag.
	tray.RFID = strings.Trim(str(t["tag_uid"]), "0") != ""
	tray.K = max(num(t["k"]), 0)
	tray.FlowProfile = optional(t["cali_idx"])

	// Only a tagged spool is measured. Without a tag a printer reports -1, or 0
	// as for an external spool set by hand, which does not say it is empty.
	if remain := optional(t["remain"]); remain != nil && tray.Loaded && (*remain > 0 || *remain == 0 && tray.RFID) {
		tray.Remain = remain
	}

	return tray
}

// parseExternal reads the spools outside the AMS: vir_slot lists one per
// extruder with ids 255 (main) and 254; older printers have only vt_tray, which
// is the main one.
func parseExternal(p object) []Tray {
	var out []Tray

	for _, v := range list(p["vir_slot"]) {
		tray := parseTray(0, obj(v))
		// An external spool is listed with its unit id as the tray id.
		tray.Slot = NewSlot(tray.Slot.Tray(), 0)
		out = append(out, tray)
	}

	if vt := obj(p["vt_tray"]); len(out) == 0 && vt != nil {
		tray := parseTray(0, vt)
		tray.Slot = ExternalSpool
		out = append(out, tray)
	}

	return out
}

// active returns what [Status.Active] is.
func (s *snapshot) active() *Slot {
	if slot := s.activeSlot(); slot != nil {
		return new(*slot)
	}

	switch {
	case s.slotPerExtruder:
		if slices.ContainsFunc(s.Nozzles, func(n Nozzle) bool { return n.Active }) {
			return new(UnusedSlot)
		}

		return nil
	case s.trayNow == nil || len(s.Nozzles) > 1:
		return nil
	case *s.trayNow == unused:
		return new(UnusedSlot)
	case *s.trayNow == externalDeputy:
		// On a rack that lists a holder 254 the number is that one's too.
		if _, listed := s.Tray(ExternalSpoolLeft); listed {
			return nil
		}

		return new(ExternalSpool)
	}

	if slot, ok := s.trayOf(*s.trayNow); ok {
		return &slot
	}

	return nil
}

// inUse returns what [Tray.InUse] is for the tray of a slot the printer lists.
func (s *snapshot) inUse(slot Slot) bool {
	if slices.ContainsFunc(s.Nozzles, func(n Nozzle) bool { return n.Slot != nil && *n.Slot == slot }) {
		return true
	}

	if s.trayNow == nil {
		return false
	}

	switch tray, twoNozzles := *s.trayNow, len(s.Nozzles) > 1; {
	case tray == unused:
		return slot == ExternalSpool && twoNozzles && !s.slotPerExtruder
	case tray == externalDeputy && !twoNozzles:
		return slot == ExternalSpool || slot == ExternalSpoolLeft
	default:
		return tray == s.trayNumber(slot)
	}
}

// extruderOf returns the extruder a slot feeds.
func extruderOf(slot Slot, unit *AMS) int {
	switch {
	case slot == ExternalSpoolLeft:
		return 1
	case unit != nil && unit.Extruder != nil:
		return *unit.Extruder
	default:
		return 0
	}
}

// filamentLoaded reports whether filament is or may be in the extruder's
// toolhead.
func (s *snapshot) filamentLoaded(extruder int) bool {
	if slices.ContainsFunc(s.Nozzles, func(n Nozzle) bool {
		return n.Extruder == extruder && n.Slot != nil && n.Slot.Kind() != SlotUnused
	}) {
		return true
	}

	// tray_now does not say which of two extruders holds the filament, so
	// without the report of each one either may.
	if len(s.Nozzles) > 1 {
		return !s.slotPerExtruder
	}

	return s.trayNow != nil && *s.trayNow != unused
}

// activeSlot returns the slot that the printer says feeds the active extruder,
// or nil when its report does not say so per extruder.
func (s Status) activeSlot() *Slot {
	i := slices.IndexFunc(s.Nozzles, func(n Nozzle) bool { return n.Active && n.Slot != nil && n.Slot.Kind() != SlotUnused })
	if i < 0 {
		return nil
	}

	return s.Nozzles[i].Slot
}

// loadedUnit returns the AMS id the active extruder is fed from, 255 for an
// external spool or nothing. It returns false when the printer says per extruder
// what feeds it and names nothing for the active one, and when tray_now is a
// tray of no unit it lists.
func (s *snapshot) loadedUnit() (int, bool) {
	if slot := s.activeSlot(); slot != nil {
		return slot.Unit(), true
	}

	// tray_now may name the tray of the other extruder.
	if s.slotPerExtruder {
		return 0, false
	}

	if n := s.trayNow; n == nil || *n == externalMain || *n == externalDeputy {
		return externalMain, true
	}

	slot, ok := s.trayOf(*s.trayNow)

	return slot.Unit(), ok
}

// trayOf returns the slot of a unit that the printer numbers n, the reverse of
// trayNumber, and false when n is not the number of one slot.
func (s Status) trayOf(n int) (Slot, bool) {
	switch {
	case n >= 0 && n < 16:
		return NewSlot(n/4, n%4), true
	case n >= firstHT && n <= lastHT:
		return NewSlot(n, 0), true
	}

	// The other numbers belong to a mixed AMS lite or a unit built into a rack.
	var found []Slot

	for _, u := range s.AMS {
		for _, t := range u.Trays {
			if s.trayNumber(t.Slot) == n {
				found = append(found, t.Slot)
			}
		}
	}

	if len(found) != 1 {
		return 0, false
	}

	return found[0], true
}

// trayNumber returns the number under which the printer reports the tray of a
// slot as loaded. A mixed AMS lite and the units built into a rack number their
// trays apart from the other units.
func (s Status) trayNumber(slot Slot) int {
	if unit, ok := s.Unit(slot.Unit()); ok {
		switch unit.Type {
		case AMSLiteMixed:
			return firstTrayOfLiteMixed + slot.Tray()
		case AMSRackA:
			return firstTrayOfA + slot.Tray()
		case AMSRackB:
			return firstTrayOfB + slot.Tray()
		case AMSUnknown, AMSClassic, AMSLite, AMS2Pro, AMSHT:
		}
	}

	return slot.globalTray()
}
