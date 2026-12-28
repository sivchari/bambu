package bambu

import (
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"
)

// FilamentTemperatures are the nozzle temperatures of a filament change, of the
// old and the new filament. Zero means 210 degrees.
type FilamentTemperatures struct {
	Current int
	Target  int
}

// defaultFilamentTemp is what Bambu Studio sends for a filament change when it
// knows nothing better.
const defaultFilamentTemp = 210

// The times at which Bambu Studio does not change filament.
var (
	errPausedUnitChange = fmt.Errorf("%w: only an external spool can be changed while a job is paused", ErrState)
	errChangingFilament = fmt.Errorf("%w: a filament change is under way", ErrState)
	errUpgrading        = fmt.Errorf("%w: the firmware is being upgraded", ErrState)
	errSwitcherExternal = fmt.Errorf("%w: with a filament switcher an external spool is not loaded or unloaded from here", ErrState)
	errSwitcherNotSetUp = fmt.Errorf("%w: the filament switcher has not been set up; set it up on the printer", ErrState)
)

// LoadFilament has the printer load the filament of a slot into its extruder.
// The slot must be [Slot.Addressable]. For the AMS lite of an A2L and for the
// units and further external holders of a direct rack the command follows Bambu
// Studio and is not confirmed on hardware; what the printer then reports in
// [Nozzle.Slot] tells what it fed.
//
// It fails with [ErrState] while a job is in progress, except that an external
// spool can be loaded while the job is paused; while another filament change or
// a firmware upgrade is under way; and while the printer does not report its
// state. On a printer with a filament switcher it fails with
// [ErrInvalidArgument]: there [Client.LoadFilamentInto] names the extruder.
func (c *Client) LoadFilament(ctx context.Context, slot Slot, temps FilamentTemperatures) error {
	return c.load(ctx, slot, nil, temps)
}

// LoadFilamentInto has a printer with a filament switcher load the filament of
// a slot into the extruder, 0 the right one and 1 the left. The slot is of an
// AMS unit on an input of the switcher.
//
// It fails as [Client.LoadFilament] does, and with [ErrUnsupported] on a printer
// without a switcher.
func (c *Client) LoadFilamentInto(ctx context.Context, slot Slot, extruder int, temps FilamentTemperatures) error {
	return c.load(ctx, slot, &extruder, temps)
}

// load loads slot. extruder is set by [Client.LoadFilamentInto] only, for a
// printer with a filament switcher.
func (c *Client) load(ctx context.Context, slot Slot, extruder *int, temps FilamentTemperatures) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if !s.Complete {
		return errIncomplete
	}

	if extruder != nil {
		if !s.FilamentSwitcher {
			return fmt.Errorf("%w: this printer has no filament switcher, so the slot decides the nozzle", ErrUnsupported)
		}

		if *extruder < 0 || *extruder >= c.model.Extruders {
			return fmt.Errorf("%w: extruder %d is not between 0 and %d", ErrInvalidArgument, *extruder, c.model.Extruders-1)
		}
	}

	if !slot.Addressable() {
		return fmt.Errorf("%w: no filament slot %v", ErrInvalidArgument, slot)
	}

	if kind := slot.Kind(); kind == SlotRackUnit || kind == SlotHolder {
		if !s.directRack() {
			return fmt.Errorf("%w: only a printer with a direct rack has the slot %v", ErrUnsupported, slot)
		}

		if _, ok := s.Tray(slot); !ok {
			return fmt.Errorf("%w: the printer reports no filament slot %v", ErrInvalidArgument, slot)
		}
	}

	if err := errMode[s.Mode]; err != nil {
		return err
	}

	switch {
	case s.State == StatePause && !slot.fromOutside():
		return errPausedUnitChange
	case s.State != StatePause && !s.State.atRest():
		return fmt.Errorf("%w: filament cannot be changed while the printer is %q", ErrState, s.State)
	case s.changingFilament:
		return errChangingFilament
	case s.upgrading:
		return errUpgrading
	// With a switcher, Bambu Studio neither loads nor unloads an external spool.
	case s.FilamentSwitcher && slot.fromOutside():
		return errSwitcherExternal
	case s.FilamentSwitcher && !s.switcherReady():
		return errSwitcherNotSetUp
	}

	oldExternal := slot.Kind() == SlotExternal && !s.amsProtocol
	if oldExternal && slot == ExternalSpoolLeft {
		return fmt.Errorf("%w: this printer has one external spool", ErrInvalidArgument)
	}

	amsID, target := slot.Unit(), slot.globalTray()

	// Bambu Studio names the unit itself for every unit id from 16 on.
	if slot.Kind() == SlotAMSLite {
		target = slot.Unit()
	}

	// Firmware without the newer AMS commands has one external spool and loads it
	// as 254, because it takes 255 to mean unload.
	if oldExternal {
		amsID, target = externalDeputy, externalDeputy
	}

	fields := object{}
	if s.FilamentSwitcher {
		if extruder == nil {
			return fmt.Errorf("%w: with a filament switcher, say which extruder to load", ErrInvalidArgument)
		}

		fields["extruder_id"] = *extruder
	}

	// Bambu Studio's page for a direct rack names the only extruder.
	if s.directRack() {
		fields["extruder_id"] = 0
	}

	return c.changeFilament(ctx, amsID, slot.Tray(), target, temps, fields)
}

// UnloadFilament has the printer unload the active extruder.
//
// It fails with [ErrState] when [Client.LoadFilament] would for the source the
// filament came from, when every extruder says what feeds it and nothing feeds
// the active one, and when the printer names a loaded tray of no unit it lists.
func (c *Client) UnloadFilament(ctx context.Context, temps FilamentTemperatures) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if !s.Complete {
		return errIncomplete
	}

	unit, ok := s.loadedUnit()

	switch {
	case !ok && s.slotPerExtruder:
		return fmt.Errorf("%w: the printer reports no filament in the active extruder; "+
			"if some is stuck there, unload it on the printer", ErrState)
	case !ok:
		return fmt.Errorf("%w: it is not known which unit the loaded filament comes from", ErrState)
	}

	// A paused job allows only what is known to come from an external spool.
	told := s.trayNow != nil || s.activeSlot() != nil
	external := told && unit >= lowestHolder && unit <= externalMain

	if err := errMode[s.Mode]; err != nil {
		return err
	}

	switch {
	case s.State == StatePause && !external:
		return errPausedUnitChange
	case s.State != StatePause && !s.State.atRest():
		return fmt.Errorf("%w: filament cannot be changed while the printer is %q", ErrState, s.State)
	case s.changingFilament:
		return errChangingFilament
	case s.upgrading:
		return errUpgrading
	case s.FilamentSwitcher && external:
		return errSwitcherExternal
	case s.FilamentSwitcher && !s.switcherReady():
		return errSwitcherNotSetUp
	}

	slotID, fields := unused, object{}

	// On a direct rack 255 as the slot would leave the feeder to the printer:
	// Bambu Studio names the slot, counted back from 255, for one of a unit.
	if s.directRack() {
		fields["extruder_id"] = 0

		if slot := s.activeSlot(); slot != nil && !slot.fromOutside() {
			slotID = unused - slot.Tray()
		}
	}

	// 255 as the target means unload.
	return c.changeFilament(ctx, unit, slotID, unused, temps, fields)
}

// changeFilament sends ams_change_filament with fields added to it, unless the
// temperatures do not allow it.
func (c *Client) changeFilament(ctx context.Context, amsID, slotID, target int, temps FilamentTemperatures, fields object) error {
	if temps.Current == 0 {
		temps.Current = defaultFilamentTemp
	}

	if temps.Target == 0 {
		temps.Target = defaultFilamentTemp
	}

	for _, t := range []int{temps.Current, temps.Target} {
		if t < 0 || t > c.model.MaxNozzleTemperature {
			return fmt.Errorf("%w: filament temperature %d is not between 0 and %d",
				ErrInvalidArgument, t, c.model.MaxNozzleTemperature)
		}
	}

	maps.Copy(fields, object{
		"ams_id": amsID, "slot_id": slotID, "target": target, "curr_temp": temps.Current, "tar_temp": temps.Target,
	})

	return c.send(ctx, "print", "ams_change_filament", fields)
}

// SlotFilament is what a filament slot is set to hold, the values of a Bambu
// Studio filament preset and a colour.
type SlotFilament struct {
	// FilamentID is the preset's filament id, for example "GFL99".
	FilamentID string
	// SettingID is the preset's setting id.
	SettingID string
	// Type is the material type, for example "PLA".
	Type string
	// Color is RRGGBB or RRGGBBAA.
	Color string
	// MinNozzleTemperature and MaxNozzleTemperature are the preset's printing
	// range.
	MinNozzleTemperature int
	MaxNozzleTemperature int
}

// emptyColor is what Bambu Studio sends to clear a slot.
const emptyColor = "FFFFFF00"

// editableSlot returns a slot whose filament information may be changed now.
func (c *Client) editableSlot(slot Slot) (*snapshot, Tray, error) {
	s := c.latest()
	if !s.Complete {
		return s, Tray{}, errIncomplete
	}

	tray, ok := s.Tray(slot)
	if !ok || !slot.Addressable() {
		return s, Tray{}, fmt.Errorf("%w: the printer reports no filament slot %v", ErrInvalidArgument, slot)
	}

	if !s.State.MayBeBusy() {
		return s, tray, nil
	}

	if !s.SlotsEditableWhilePrinting {
		return s, tray, fmt.Errorf("%w: this printer does not change slots during a print", ErrState)
	}

	if tray.InUse {
		return s, tray, fmt.Errorf("%w: the print is using this slot", ErrState)
	}

	return s, tray, nil
}

// SetSlotFilament tells the printer what a slot holds. A spool with an RFID tag
// describes itself and cannot be changed.
func (c *Client) SetSlotFilament(ctx context.Context, slot Slot, f SlotFilament) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s, tray, err := c.editableSlot(slot)
	if err != nil {
		return err
	}

	if tray.RFID {
		return fmt.Errorf("%w: the spool in this slot has an RFID tag, which sets its filament", ErrState)
	}

	if f.FilamentID == "" || f.Type == "" {
		return fmt.Errorf("%w: a filament needs an id and a type", ErrInvalidArgument)
	}

	color := strings.ToUpper(strings.TrimPrefix(f.Color, "#"))
	if len(color) == 6 {
		color += "FF"
	}

	// The printer accepts lower case and then stores black.
	if _, err := hex.DecodeString(color); err != nil || len(color) != 8 {
		return fmt.Errorf("%w: colour %q is not RRGGBB or RRGGBBAA", ErrInvalidArgument, f.Color)
	}

	if f.MinNozzleTemperature <= 0 || f.MinNozzleTemperature > f.MaxNozzleTemperature {
		return fmt.Errorf("%w: nozzle temperature range %d to %d",
			ErrInvalidArgument, f.MinNozzleTemperature, f.MaxNozzleTemperature)
	}

	if f.MaxNozzleTemperature > c.model.MaxNozzleTemperature {
		return fmt.Errorf("%w: nozzle temperature %d is not between 0 and %d",
			ErrInvalidArgument, f.MaxNozzleTemperature, c.model.MaxNozzleTemperature)
	}

	f.Color = color

	return c.sendFilament(ctx, slot, f, s.multiColorSlots)
}

// ResetSlot clears what the printer knows about a slot. In an AMS unit, what an
// RFID tag says cannot be cleared; on an external spool it can.
func (c *Client) ResetSlot(ctx context.Context, slot Slot) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	_, tray, err := c.editableSlot(slot)
	if err != nil {
		return err
	}

	if tray.RFID && !slot.fromOutside() {
		return fmt.Errorf("%w: the spool in this slot has an RFID tag, which sets its filament", ErrState)
	}

	return c.sendFilament(ctx, slot, SlotFilament{Color: emptyColor}, false)
}

func (c *Client) sendFilament(ctx context.Context, slot Slot, f SlotFilament, multiColor bool) error {
	trayID := slot.Tray()
	if slot.Kind() == SlotExternal {
		// Both external spools are addressed with this tray id.
		trayID = externalDeputy
	}

	fields := object{
		"ams_id": slot.Unit(), "slot_id": slot.Tray(), "tray_id": trayID,
		"tray_info_idx": f.FilamentID, "setting_id": f.SettingID, "tray_color": f.Color, "tray_type": f.Type,
		"nozzle_temp_min": f.MinNozzleTemperature, "nozzle_temp_max": f.MaxNozzleTemperature,
	}
	if multiColor {
		// 2 is the colour type of a single colour.
		fields["cols"], fields["ctype"] = []string{f.Color}, 2
	}

	return c.send(ctx, "print", "ams_filament_setting", fields)
}

// ReadRFID has the AMS read the tag of the spool in a slot again. The AMS moves
// the spool, so it needs the printer to say that no job is in progress, with no
// filament loaded.
func (c *Client) ReadRFID(ctx context.Context, slot Slot) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if !s.Complete {
		return errIncomplete
	}

	if _, ok := s.Tray(slot); !ok || slot.fromOutside() {
		return fmt.Errorf("%w: the printer reports no AMS slot %v", ErrInvalidArgument, slot)
	}

	switch {
	case s.State.Busy():
		return fmt.Errorf("%w: RFID tags are not read during a print", ErrState)
	case !s.State.known():
		return errStateUnknown
	}

	unit, _ := s.Unit(slot.Unit())
	if s.filamentLoaded(extruderOf(slot, &unit)) {
		return fmt.Errorf("%w: filament is or may be loaded in the toolhead; unload it first", ErrState)
	}

	if s.amsProtocol {
		return c.send(ctx, "print", "ams_get_rfid", object{"ams_id": slot.Unit(), "slot_id": slot.Tray(), "mode": 0})
	}

	if slot.Kind() != SlotAMS {
		return fmt.Errorf("%w: this firmware cannot read the tag of this slot", ErrUnsupported)
	}

	return c.send(ctx, "print", "gcode_line", object{"param": fmt.Sprintf("M620 R%d\n", slot.globalTray())})
}
