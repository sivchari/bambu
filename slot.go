package bambu

import (
	"fmt"
)

// The unit ids that stand for something else than a unit, or for a unit of its
// own kind.
const (
	// externalMain and externalDeputy are the external spools, and unused both
	// ids of [UnusedSlot].
	externalMain   = 255
	externalDeputy = 254
	unused         = 255
	// lowestHolder is the id of the ninth external holder of a direct rack; the
	// ids count down from externalMain.
	lowestHolder = 247
	// firstHT is the id of the first AMS HT unit; there are eight.
	firstHT = 128
	lastHT  = 135
	// liteUnit is the unit id of the mixed AMS lite of an A2L.
	liteUnit = 16
	// rackUnitA and rackUnitB are the unit ids of the units built into a direct
	// rack, AMS 3H and 3P. The 33 of a P3C is what others reported, untried here
	// (https://github.com/greghesp/ha-bambulab/issues/2422#issuecomment-7337439355,
	// https://github.com/maziggy/bambuddy/issues/3737#issuecomment-7218898824).
	rackUnitA = 32
	rackUnitB = 33
)

// Slot addresses a filament source: a tray of an AMS unit, or a spool that feeds
// from outside of every unit. [Slot.Kind] tells which. A Slot is one that
// [NewSlot] returns or a constant of this package; the zero Slot, like any other
// value, addresses nothing.
//
// The number of a Slot is not part of the API and may change: what to store is
// [Slot.Unit] and [Slot.Tray].
//
// A printer with a direct nozzle rack also has units built into the rack and
// further external holders; a print uses those only through a [RackPlan].
type Slot uint32

// A Slot holds the unit id of the print command in its second byte and the tray
// in its first. slotSet above them tells tray 0 of unit 0 from the zero Slot.
const slotSet Slot = 1 << 16

// Slots that are not in an AMS.
const (
	// ExternalSpool is the external spool of the only or the right extruder.
	ExternalSpool Slot = 0x1FF00
	// ExternalSpoolLeft is the external spool of the left extruder.
	ExternalSpoolLeft Slot = 0x1FE00
	// UnusedSlot marks a project filament that a plate does not use.
	UnusedSlot Slot = 0x1FFFF
)

// NewSlot returns the slot that the printer's commands name by the two ids, both
// counted from 0, and the zero Slot when either is not from 0 to 255.
func NewSlot(unit, tray int) Slot {
	if unit < 0 || unit > 255 || tray < 0 || tray > 255 {
		return 0
	}

	return slotSet | Slot(unit)<<8 | Slot(tray)
}

// Unit returns the id of the slot's unit, [AMS.ID] for a tray of an AMS, and -1
// for a value that addresses nothing.
func (s Slot) Unit() int {
	if s&^0xFFFF != slotSet {
		return -1
	}

	return int(s>>8) & 0xFF
}

// Tray returns the number of the slot's tray in its unit, and -1 for a value
// that addresses nothing.
func (s Slot) Tray() int {
	if s&^0xFFFF != slotSet {
		return -1
	}

	return int(s) & 0xFF
}

// SlotKind is what a [Slot] addresses.
type SlotKind int

// Slot kinds.
const (
	// SlotInvalid is a slot that addresses nothing this package knows.
	SlotInvalid SlotKind = iota
	// SlotAMS is a tray of an AMS unit, ids 0 to 3 with four trays each.
	SlotAMS
	// SlotAMSHT is the tray of an AMS HT unit, ids 128 to 135.
	SlotAMSHT
	// SlotAMSLite is a tray of the AMS lite of an A2L, id 16.
	SlotAMSLite
	// SlotRackUnit is a tray of a unit built into a direct rack.
	SlotRackUnit
	// SlotExternal is one of the two external spools.
	SlotExternal
	// SlotHolder is a further external holder of a direct rack.
	SlotHolder
	// SlotUnused is [UnusedSlot].
	SlotUnused
)

// String names the kind.
func (k SlotKind) String() string {
	switch k {
	case SlotAMS:
		return "AMS"
	case SlotAMSHT:
		return "AMS HT"
	case SlotAMSLite:
		return "AMS lite"
	case SlotRackUnit:
		return "rack unit"
	case SlotExternal:
		return "external spool"
	case SlotHolder:
		return "external holder"
	case SlotUnused:
		return "unused"
	case SlotInvalid:
		return "invalid"
	default:
		return "invalid"
	}
}

// Kind returns what the slot addresses.
func (s Slot) Kind() SlotKind {
	switch id, tray := s.Unit(), s.Tray(); {
	case id >= 0 && id < 4 && tray >= 0 && tray < 4:
		return SlotAMS
	case id >= firstHT && id <= lastHT && tray == 0:
		return SlotAMSHT
	case id == liteUnit && tray >= 0 && tray < 4:
		return SlotAMSLite
	case (id == rackUnitA || id == rackUnitB) && tray >= 0 && tray < feederMaximum:
		return SlotRackUnit
	case (id == externalMain || id == externalDeputy) && tray == 0:
		return SlotExternal
	case id >= lowestHolder && id < externalDeputy && tray == 0:
		return SlotHolder
	case id == unused && tray == unused:
		return SlotUnused
	default:
		return SlotInvalid
	}
}

// String names the slot as a person would, for example "AMS A slot 2".
func (s Slot) String() string {
	switch s.Kind() {
	case SlotAMS:
		return fmt.Sprintf("AMS %c slot %d", 'A'+s.Unit(), s.Tray()+1)
	case SlotAMSHT:
		return fmt.Sprintf("AMS HT %c", 'A'+s.Unit()-firstHT)
	case SlotAMSLite:
		return fmt.Sprintf("AMS lite slot %d", s.Tray()+1)
	case SlotRackUnit:
		return fmt.Sprintf("rack feeder %d slot %d", s.Unit(), s.Tray()+1)
	case SlotExternal:
		if s == ExternalSpoolLeft {
			return "left external spool"
		}

		return "external spool"
	case SlotHolder:
		return fmt.Sprintf("external holder %d", externalMain-s.Unit()+1)
	case SlotUnused:
		return "unused"
	case SlotInvalid:
	}

	if s.Unit() < 0 {
		return "(none)"
	}

	return fmt.Sprintf("ams_id %d slot_id %d", s.Unit(), s.Tray())
}

// Addressable reports whether a command can name the slot. [SlotRackUnit] and
// [SlotHolder] exist only on a printer with a direct rack.
func (s Slot) Addressable() bool {
	k := s.Kind()

	return k != SlotInvalid && k != SlotUnused
}

// fromOutside reports a spool that feeds from outside of every unit.
func (s Slot) fromOutside() bool {
	k := s.Kind()

	return k == SlotExternal || k == SlotHolder
}

// globalTray is the printer's number for a slot: four per AMS, the unit id for
// an AMS HT, and from 24 for the AMS lite of an A2L, as Bambu Studio counts.
// bambuddy sends 0 to 3 for the lite, and neither has been tried here.
func (s Slot) globalTray() int {
	switch s.Kind() {
	case SlotAMS:
		return s.Unit()*4 + s.Tray()
	case SlotAMSLite:
		return firstTrayOfLiteMixed + s.Tray()
	case SlotAMSHT, SlotRackUnit, SlotExternal, SlotHolder, SlotUnused, SlotInvalid:
	}

	return s.Unit()
}
