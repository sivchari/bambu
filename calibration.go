package bambu

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

// Calibration is one of the self-calibrations a printer can run.
type Calibration string

// Calibrations.
const (
	CalibrationMicroLidar          Calibration = "micro_lidar"
	CalibrationBedLeveling         Calibration = "bed_leveling"
	CalibrationVibration           Calibration = "vibration"
	CalibrationMotorNoise          Calibration = "motor_noise"
	CalibrationNozzleOffset        Calibration = "nozzle_offset"
	CalibrationHighTemperatureBed  Calibration = "high_temperature_bed"
	CalibrationNozzleClumpPosition Calibration = "nozzle_clump_position"
)

// calibrationBits are in the order of the bits of the command's option.
var calibrationBits = []Calibration{
	CalibrationMicroLidar, CalibrationBedLeveling, CalibrationVibration, CalibrationMotorNoise,
	CalibrationNozzleOffset, CalibrationHighTemperatureBed, CalibrationNozzleClumpPosition,
}

// oldX1Firmware is the first X1 firmware that takes the calibration command;
// Bambu Studio sends older ones a G-code file.
const oldX1Firmware = "00.00.15.79"

// calibrations lists what a printer of a known model can calibrate.
func calibrations(b packed, m Model) []Calibration {
	if !m.Known() {
		return nil
	}

	t := modelTraits(m)
	motorNoise := set(b.trusted().fun, funMotorNoise) || set(b.home, homeMotorNoise)

	supported := []bool{t.lidar, true, true, motorNoise, t.nozzleOffset, t.highTempBed, t.clumpPosition}

	var out []Calibration

	for i, c := range calibrationBits {
		if supported[i] {
			out = append(out, c)
		}
	}

	return out
}

// Calibrate starts the given calibrations. The printer must be idle and its
// plate empty: it moves and heats.
func (c *Client) Calibrate(ctx context.Context, items ...Calibration) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()

	if len(items) == 0 {
		return fmt.Errorf("%w: nothing to calibrate", ErrInvalidArgument)
	}

	if !s.Complete {
		return errIncomplete
	}

	option := 0

	for _, item := range items {
		if !slices.Contains(s.Calibrations, item) {
			return fmt.Errorf("%w: %s has no calibration %q", ErrUnsupported, c.model.Name, item)
		}

		option |= 1 << slices.Index(calibrationBits, item)
	}

	if err := errMode[s.Mode]; err != nil {
		return err
	}

	switch s.State {
	case StateIdle, StateFinish, StateFailed:
	case StateSlicing, StatePrepare, StateRunning, StatePause:
		return fmt.Errorf("%w: calibration needs an idle printer, it is %s", ErrState, s.State)
	default:
		return fmt.Errorf("%w: calibration needs an idle printer", ErrState)
	}

	if slices.Contains(items, CalibrationHighTemperatureBed) && slices.ContainsFunc(s.Nozzles, func(n Nozzle) bool {
		return s.filamentLoaded(n.Extruder)
	}) {
		return fmt.Errorf("%w: unload the filament before calibrating the hot bed", ErrState)
	}

	c.mu.Lock()
	mainboard := c.mainboardFirmware
	c.mu.Unlock()

	// The versions have the same width, so they compare as text.
	if modelTraits(c.model).lidar && mainboard != "" && mainboard < oldX1Firmware {
		return fmt.Errorf("%w: firmware %s is too old to be told to calibrate", ErrUnsupported, mainboard)
	}

	return c.send(ctx, "print", "calibration", object{"option": option})
}

// FlowProfile is a flow dynamics (pressure advance) calibration the printer has
// stored.
type FlowProfile struct {
	// Index selects the profile; -1 stands for the filament's default.
	Index      int
	Name       string
	FilamentID string
	SettingID  string
	K          float64
	N          float64
	// Diameter is that of the nozzle the profile was measured with.
	Diameter float64
	// NozzleID is the printer's code for the nozzle's kind.
	NozzleID string
	Extruder int
	// NozzlePosition and NozzleSerial name one hotend of a nozzle rack.
	NozzlePosition *int
	NozzleSerial   string
}

var nozzleDiameters = []float64{0.2, 0.4, 0.6, 0.8}

// FlowProfiles reads the stored flow dynamics profiles for a nozzle diameter,
// zero meaning the nozzle now fitted.
func (c *Client) FlowProfiles(ctx context.Context, diameter float64) ([]FlowProfile, error) {
	s := c.latest()
	if !s.StoresFlowProfiles {
		return nil, fmt.Errorf("%w: the printer does not report stored flow dynamics profiles", ErrUnsupported)
	}

	if diameter == 0 {
		for _, n := range s.Nozzles {
			if n.Active {
				diameter = n.Diameter
			}
		}
	}

	i := slices.IndexFunc(nozzleDiameters, func(n float64) bool { return math.Abs(n-diameter) < 0.001 })
	if i < 0 {
		return nil, fmt.Errorf("%w: nozzle diameter %g is not 0.2, 0.4, 0.6 or 0.8", ErrInvalidArgument, diameter)
	}

	fields := object{"filament_id": "", "nozzle_diameter": strconv.FormatFloat(nozzleDiameters[i], 'f', 1, 64)}

	// Printers with several hotends send their whole table.
	if c.model.Extruders > 1 || s.Rack != nil {
		delete(fields, "nozzle_diameter")
	}

	query := &waiter{command: "extrusion_cali_get", answer: "filaments", asks: true}
	reply, err := c.exchange(ctx, "print", fields, query, nil)

	// An empty table is refused with a reason instead of being sent.
	//
	// Observed on a P2S 01.02 with Developer Mode on: every form of the request
	// tried, Bambu Studio's included, failed with this reason, an empty
	// filaments list and no errno or err_code, and the printer reported
	// cali_version 0. Inferred: this means that nothing is stored. No reply of a
	// printer that stores a profile has been seen.
	var refused *CommandError
	if errors.As(err, &refused) && errors.Is(refused.Err, ErrRejected) && refused.Command == "extrusion_cali_get" &&
		refused.Reason == "Cann't find" && refused.Code == 0 && refused.Errno == 0 {
		return []FlowProfile{}, nil
	}

	if err != nil {
		return nil, err
	}

	out := []FlowProfile{}

	for _, v := range list(reply["filaments"]) {
		row := obj(v)

		d, ok := number(row["nozzle_diameter"])
		if !ok {
			d = num(reply["nozzle_diameter"])
		}

		k, ok := number(row["k_value"])
		index := optional(row["cali_idx"])

		// Rows outside this range are leftovers Bambu Studio drops too.
		if !ok || k < 0 || k > 10 || index == nil || (d != 0 && math.Abs(d-diameter) >= 0.001) {
			continue
		}

		profile := FlowProfile{
			Index: *index, Name: str(row["name"]), FilamentID: str(row["filament_id"]), SettingID: str(row["setting_id"]),
			K: k, N: num(row["n_coef"]), Diameter: d, NozzleID: str(row["nozzle_id"]), Extruder: integer(row["extruder_id"]),
			NozzleSerial: str(row["nozzle_sn"]),
		}
		if p := optional(row["nozzle_pos"]); p != nil && *p >= 0 {
			profile.NozzlePosition = p
		}

		out = append(out, profile)
	}

	return out, nil
}

// SelectFlowProfile has a slot print with a stored flow dynamics profile of its
// filament and nozzle. A profile with Index -1 selects the default again.
func (c *Client) SelectFlowProfile(ctx context.Context, slot Slot, p FlowProfile) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s, tray, err := c.editableSlot(slot)
	if err != nil {
		return err
	}

	if !s.StoresFlowProfiles {
		return fmt.Errorf("%w: the printer does not report stored flow dynamics profiles", ErrUnsupported)
	}

	if tray.FilamentID == "" {
		return fmt.Errorf("%w: set the filament of the slot first", ErrState)
	}

	diameter := s.NozzleDiameter(slot)

	i := slices.IndexFunc(nozzleDiameters, func(n float64) bool { return math.Abs(n-diameter) < 0.001 })
	if i < 0 {
		return fmt.Errorf("%w: the diameter of the nozzle this slot feeds is not known, or it can feed nozzles of "+
			"different diameters; choose the profile on the printer", ErrState)
	}

	text := strconv.FormatFloat(nozzleDiameters[i], 'f', 1, 64)
	filament := tray.FilamentID

	switch {
	case p.Index < -1:
		return fmt.Errorf("%w: profile index %d", ErrInvalidArgument, p.Index)
	case p.Index >= 0 && p.FilamentID != tray.FilamentID:
		return fmt.Errorf("%w: the profile is for another filament than the slot's", ErrInvalidArgument)
	case p.Index >= 0 && math.Abs(p.Diameter-diameter) >= 0.001:
		return fmt.Errorf("%w: the profile is for a %g mm nozzle, %s mm is fitted", ErrInvalidArgument, p.Diameter, text)
	}

	// The calibration table numbers an external spool by its id and a tray as
	// tray_now does.
	slotID, trayID := slot.Tray(), slot.Unit()
	if slot.Kind() == SlotExternal {
		slotID = 0
	}

	if !slot.fromOutside() {
		trayID = s.trayNumber(slot)
	}

	fields := object{
		"tray_id": trayID, "ams_id": slot.Unit(), "slot_id": slotID,
		"cali_idx": p.Index, "filament_id": filament, "nozzle_diameter": text,
	}
	if p.Index >= 0 && p.NozzlePosition != nil {
		fields["nozzle_pos"], fields["nozzle_sn"] = *p.NozzlePosition, p.NozzleSerial
	}

	return c.send(ctx, "print", "extrusion_cali_sel", fields)
}
