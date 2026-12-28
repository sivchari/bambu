package bambu_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

func load(slot bambu.Slot) action {
	return func(ctx context.Context, c *bambu.Client) error {
		return c.LoadFilament(ctx, slot, bambu.FilamentTemperatures{})
	}
}

func loadInto(slot bambu.Slot, extruder int) action {
	return func(ctx context.Context, c *bambu.Client) error {
		return c.LoadFilamentInto(ctx, slot, extruder, bambu.FilamentTemperatures{})
	}
}

func unload(ctx context.Context, c *bambu.Client) error {
	return c.UnloadFilament(ctx, bambu.FilamentTemperatures{})
}

func startPrint(ctx context.Context, c *bambu.Client) error { return c.StartPrint(ctx, job()) }

func pause(ctx context.Context, c *bambu.Client) error { return c.Pause(ctx) }

func resume(ctx context.Context, c *bambu.Client) error { return c.Resume(ctx) }

func stop(ctx context.Context, c *bambu.Client) error { return c.Stop(ctx) }

func skip(ctx context.Context, c *bambu.Client) error { return c.SkipObjects(ctx, []int{1}) }

// inPart has the printer answer a request for its status with a part of it.
func inPart(f *bambutest.Printer) {
	f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
		return []bambutest.Report{bambutest.Push(f.Status)}, cmd.Name() == "pushall"
	})
}

func heatNozzle(celsius int) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SetNozzleTemperature(ctx, 0, celsius) }
}

func heatBed(celsius int) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SetBedTemperature(ctx, celsius) }
}

func heatChamber(celsius int) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SetChamberTemperature(ctx, celsius) }
}

func setFan(fan bambu.FanKind, percent int) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SetFan(ctx, fan, percent) }
}

func calibrate(items ...bambu.Calibration) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.Calibrate(ctx, items...) }
}

func configure(setting bambu.Setting, value string) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SetSetting(ctx, setting, value) }
}

func dry(r bambu.DryingRequest) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.StartDrying(ctx, 0, r) }
}

func readTag(slot bambu.Slot) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.ReadRFID(ctx, slot) }
}

func selectProfile(slot bambu.Slot, profile bambu.FlowProfile) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.SelectFlowProfile(ctx, slot, profile) }
}

func recoverError(code uint32, a bambu.Action) action {
	return func(ctx context.Context, c *bambu.Client) error { return c.RecoverError(ctx, code, a) }
}

// Nothing moves, heats or changes on a printer that is busy or may be, that is
// set up for something else, or that lacks what the command needs.
func TestControl_Refused(t *testing.T) {
	t.Parallel()

	const empty, absent, fromB = 0xFFFF, -1, 0x0100

	p2s := func(fields map[string]any) map[string]any { return with(bambutest.P2SStatus(), fields) }
	running := p2s(map[string]any{"gcode_state": "RUNNING"})
	noState := p2s(map[string]any{"gcode_state": ""})
	changing := p2s(map[string]any{"ams_status": 0x100})
	loaded := trayNow(bambutest.P2SStatus(), "0")
	twoNoState := with(twoExtruderStatus(), map[string]any{"gcode_state": ""})
	cooling := with(twoExtruderStatus(), map[string]any{"gcode_state": "RUNNING"})
	cooling["device"].(map[string]any)["airduct"] = map[string]any{"modeCur": 0}

	// An air duct whose mode 1 keeps the chamber fan off.
	held := p2sWith(nil)
	held["device"] = bambutest.WithFan(field(held, "device"), int(bambu.FanChamber), 0)
	duct := device(held, "airduct")
	duct["modeCur"] = 1
	duct["modeList"] = []any{map[string]any{"modeId": 1, "ctrl": []any{int(bambu.FanPart) << 4}, "off": []any{int(bambu.FanChamber) << 4}}}

	// A slot behind a switcher that feeds a 0.4 mm nozzle on the right and a
	// 0.6 mm one on the left.
	twoSizes := switcherStatus(onInputA)
	twoSizes["cali_version"] = 0
	amsUnit(twoSizes, 0)["tray"] = []any{map[string]any{"id": "0", "tray_type": "PLA", "tray_info_idx": "GFL99"}}
	twoSizes["device"].(map[string]any)["nozzle"] = map[string]any{"info": []any{
		map[string]any{"id": 0, "diameter": 0.4, "type": "HS01"},
		map[string]any{"id": 1, "diameter": 0.6, "type": "HS01"},
	}}

	setSlot := func(slot bambu.Slot, nozzleMax int) action {
		return func(ctx context.Context, c *bambu.Client) error {
			f := black
			f.MaxNozzleTemperature = nozzleMax

			return c.SetSlotFilament(ctx, slot, f)
		}
	}
	drying := bambu.DryingRequest{Filament: "PETG", Temperature: 45, Hours: 1}
	rotating := bambu.DryingRequest{Filament: "PETG", Temperature: 45, Hours: 1, RotateSpool: true}
	tooHot := bambu.DryingRequest{Filament: "PETG", Temperature: 66, Hours: 4}

	onH2D := []option{withSerial(h2dSerial)}
	onX2D := []option{withSerial("20P00A000000001")}
	onH3C := []option{withSerial(bambutest.H3CSerial)}
	// The version of the X1's second processor is what counts.
	oldX1 := []option{withSerial("00M00A000000001"), func(f *bambutest.Printer) {
		f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
			return []bambutest.Report{{"info": map[string]any{
				"command": "get_version", "sequence_id": cmd.SequenceID(),
				"module": []any{map[string]any{"name": "rv1126", "sw_ver": "00.00.14.00"}},
			}}}, cmd.Name() == "get_version"
		})
	}}

	for _, tt := range []struct {
		name    string
		status  map[string]any // nil is that of a P2S
		options []option
		run     action
		want    error
	}{
		{"load while printing", running, nil, load(bambu.NewSlot(0, 1)), bambu.ErrState},
		{"unload while printing", running, nil, unload, bambu.ErrState},
		{"load while changing filament", changing, nil, load(bambu.NewSlot(0, 1)), bambu.ErrState},
		{"print while changing filament", changing, nil, startPrint, bambu.ErrState},
		{"print while printing", running, nil, startPrint, bambu.ErrState},
		{"print while paused", pausedAt("255"), nil, startPrint, bambu.ErrState},
		// The job takes one of its filaments from the external spool.
		{"print from an external spool behind a switcher", switcherStatus(onInputA), onX2D, startPrint, bambu.ErrState},
		{"paused, load an AMS slot", pausedAt("255"), nil, load(bambu.NewSlot(0, 1)), bambu.ErrState},
		{"paused, unload an AMS slot", pausedAt("1"), nil, unload, bambu.ErrState},

		{"nozzle without a state", noState, nil, heatNozzle(200), bambu.ErrState},
		{"bed without a state", noState, nil, heatBed(60), bambu.ErrState},
		{"chamber without a state", twoNoState, onH2D, heatChamber(60), bambu.ErrState},
		{"drying without a state", noState, nil, dry(drying), bambu.ErrState},
		{"tag without a state", noState, nil, readTag(bambu.NewSlot(0, 2)), bambu.ErrState},
		{"calibration without a state", p2sWith(map[string]any{"gcode_state": ""}), nil, calibrate(bambu.CalibrationBedLeveling), bambu.ErrState},
		{"air duct while printing", p2sWith(map[string]any{"gcode_state": "RUNNING"}), nil, configure(bambu.SettingAirDuct, "heating"), bambu.ErrState},
		{"calibration while printing", p2sWith(map[string]any{"gcode_state": "RUNNING"}), nil, calibrate(bambu.CalibrationBedLeveling), bambu.ErrState},
		{"chamber cooling while printing", cooling, onH2D, heatChamber(60), bambu.ErrState},

		{"print in laser mode", inMode(0x010), onH2D, startPrint, bambu.ErrState},
		{"calibration in laser mode", inMode(0x010), onH2D, calibrate(bambu.CalibrationBedLeveling), bambu.ErrState},
		{"nozzle in laser mode", inMode(0x010), onH2D, heatNozzle(200), bambu.ErrState},
		{"load in laser mode", inMode(0x010), onH2D, load(bambu.NewSlot(0, 0)), bambu.ErrState},

		{"first layer inspection on a P2S", nil, nil, func(ctx context.Context, c *bambu.Client) error {
			j := job()
			j.FirstLayerInspection = true

			return c.StartPrint(ctx, j)
		}, bambu.ErrUnsupported},

		{"nozzle too hot", bambutest.DefaultStatus(), nil, heatNozzle(301), bambu.ErrInvalidArgument},
		{"bed too hot", bambutest.DefaultStatus(), nil, heatBed(111), bambu.ErrInvalidArgument},
		{"chamber too hot", bambutest.DefaultStatus(), []option{withSerial("03W00A000000001")}, heatChamber(61), bambu.ErrInvalidArgument},
		{"dryer too hot", nil, nil, dry(tooHot), bambu.ErrInvalidArgument},
		{"an empty drying request", nil, nil, dry(bambu.DryingRequest{}), bambu.ErrInvalidArgument},
		{"the dryer's reasons", unitStatus(map[string]any{"dry_sf_reason": []any{1, 3}}), nil, dry(drying), bambu.ErrState},
		{"rotate a spool with filament loaded", loaded, nil, dry(rotating), bambu.ErrState},

		{"hot bed calibration with filament loaded", loaded, nil, calibrate(bambu.CalibrationHighTemperatureBed), bambu.ErrState},
		// AMS A feeds one extruder and AMS B the other: while either may hold
		// filament, the bed is not heated and no tag is read.
		{"hot bed calibration, one extruder silent", trayNow(bambutest.H2CStatus(), "255", empty, absent), nil, calibrate(bambu.CalibrationHighTemperatureBed), bambu.ErrState},
		{"tag, neither extruder says", trayNow(bambutest.H2CStatus(), "255", absent, absent), nil, readTag(bambu.NewSlot(1, 0)), bambu.ErrState},
		{"tag with filament loaded", loaded, nil, readTag(tagless), bambu.ErrState},
		{"calibration on old X1 firmware", nil, oldX1, calibrate(bambu.CalibrationBedLeveling), bambu.ErrUnsupported},

		{"fan that the air duct mode holds", held, nil, setFan(bambu.FanChamber, 50), bambu.ErrState},
		{"fan that the air duct does not list", nil, nil, setFan(bambu.FanChamber, 50), bambu.ErrState},

		// Which spool a command reaches.
		{"load the zero slot", nil, nil, load(0), bambu.ErrInvalidArgument},
		{"read the tag of the zero slot", nil, nil, readTag(0), bambu.ErrInvalidArgument},
		{"set the zero slot", nil, nil, setSlot(0, 270), bambu.ErrInvalidArgument},
		{"profile for the zero slot", nil, nil, selectProfile(0, bambu.FlowProfile{Index: -1}), bambu.ErrInvalidArgument},
		{"load a number that NewSlot does not return", nil, nil, load(bambu.Slot(0x30000)), bambu.ErrInvalidArgument},
		{"a slot no unit has", nil, nil, load(bambu.NewSlot(0, 4)), bambu.ErrInvalidArgument},
		{"left spool on older firmware", legacyStatus(nil), nil, load(bambu.ExternalSpoolLeft), bambu.ErrInvalidArgument},
		{"a slot the rack unit does not list", h3cFed(nothingFed, nil), onH3C, load(bambu.NewSlot(32, 8)), bambu.ErrInvalidArgument},
		{"the other extruder holds the tray", trayNow(bambutest.H2CStatus(), "4", empty, fromB), nil, unload, bambu.ErrState},
		{"unload from a tray of no listed unit", mixedLite("40"), nil, unload, bambu.ErrState},
		{"a load that names no extruder", switcherStatus(onInputA), onX2D, load(bambu.NewSlot(0, 0)), bambu.ErrInvalidArgument},
		{"a switcher that is not set up", switcherStatus(onInputA, onNoInput), onX2D, loadInto(bambu.NewSlot(0, 0), 0), bambu.ErrState},
		{"an external spool behind a switcher", switcherStatus(onInputA), onX2D, loadInto(bambu.ExternalSpool, 0), bambu.ErrState},
		{"edit an RFID spool", nil, nil, setSlot(bambu.NewSlot(0, 0), 270), bambu.ErrState},
		{"slot hotter than the printer", nil, nil, setSlot(tagless, 301), bambu.ErrInvalidArgument},
		{"slot that may be in use", trayNow(p2sWith(map[string]any{"gcode_state": "INIT"}), "1"), nil, setSlot(tagless, 270), bambu.ErrState},
		// flag3 bit 3, which a P2S 01.02 does not report, allows slot changes
		// during a print.
		{"reset the external spool that prints", trayNow(p2s(map[string]any{"gcode_state": "RUNNING", "flag3": 1 << 3}), "254"), nil, func(ctx context.Context, c *bambu.Client) error {
			return c.ResetSlot(ctx, bambu.ExternalSpool)
		}, bambu.ErrState},
		{"profile for two different nozzles", twoSizes, onX2D, selectProfile(bambu.NewSlot(0, 0), bambu.FlowProfile{Index: -1}), bambu.ErrState},

		{"recover another error", pausedWith(nil), nil, recoverError(pausedCode+1, bambu.ActionResume), bambu.ErrState},
		// Bits 4-7 of job_attr above 1: a job only the printer continues.
		{"resume what only the printer continues", pausedWith(map[string]any{"job_attr": 2 << 4}), nil, recoverError(pausedCode, bambu.ActionResume), bambu.ErrState},

		// A field of a status received in part may be zero only for not having
		// been reported.
		{"print on part of a status", nil, []option{inPart}, startPrint, bambu.ErrState},
		{"resume on part of a status", pausedWith(nil), []option{inPart}, resume, bambu.ErrState},
		{"answer an error on part of a status", pausedWith(nil), []option{inPart}, recoverError(pausedCode, bambu.ActionResume), bambu.ErrState},
		{"heat the nozzle on part of a status", nil, []option{inPart}, heatNozzle(200), bambu.ErrState},
		{"heat the bed on part of a status", nil, []option{inPart}, heatBed(60), bambu.ErrState},
		{"heat the chamber on part of a status", nil, []option{withSerial(h2dSerial), inPart}, heatChamber(40), bambu.ErrState},
		{"turn a fan up on part of a status", nil, []option{inPart}, setFan(bambu.FanPart, 50), bambu.ErrState},
		{"skip on part of a status", running, []option{inPart}, skip, bambu.ErrState},
		{"load on part of a status", nil, []option{inPart}, load(tagless), bambu.ErrState},
		{"unload on part of a status", loaded, []option{inPart}, unload, bambu.ErrState},
		{"calibrate on part of a status", nil, []option{inPart}, calibrate(bambu.CalibrationBedLeveling), bambu.ErrState},
		{"set a slot on part of a status", nil, []option{inPart}, setSlot(tagless, 270), bambu.ErrState},
		{"read a tag on part of a status", nil, []option{inPart}, readTag(tagless), bambu.ErrState},
		{"dry on part of a status", nil, []option{inPart}, dry(drying), bambu.ErrState},
		{"change a setting on part of a status", bambutest.EveryFeature(), []option{inPart}, configure(bambu.SettingPromptSound, "on"), bambu.ErrState},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				status := tt.status
				if status == nil {
					status = bambutest.P2SStatus()
				}

				c, f := connected(t, status, tt.options...)

				if err := tt.run(t.Context(), c); !errors.Is(err, tt.want) {
					t.Errorf("error = %v, want %v", err, tt.want)
				}

				if sent := controls(f); len(sent) != 0 {
					t.Errorf("sent %+v", sent)
				}
			})
		})
	}
}

// A printer of an unknown model is only read. Every method that changes
// something is here.
func TestControl_UnknownModel(t *testing.T) {
	t.Parallel()

	c, f := connected(t, bambutest.EveryFeature(), withSerial("XXXAAAAAA000001"))
	job, slicing := h2cPrint()

	for name, run := range map[string]action{
		"Pause":            func(ctx context.Context, c *bambu.Client) error { return c.Pause(ctx) },
		"Resume":           func(ctx context.Context, c *bambu.Client) error { return c.Resume(ctx) },
		"Stop":             func(ctx context.Context, c *bambu.Client) error { return c.Stop(ctx) },
		"SetSpeed":         func(ctx context.Context, c *bambu.Client) error { return c.SetSpeed(ctx, bambu.SpeedSport) },
		"SetLight":         func(ctx context.Context, c *bambu.Client) error { return c.SetLight(ctx, true) },
		"SkipObjects":      func(ctx context.Context, c *bambu.Client) error { return c.SkipObjects(ctx, []int{1}) },
		"SetSlotFilament":  func(ctx context.Context, c *bambu.Client) error { return c.SetSlotFilament(ctx, tagless, black) },
		"ResetSlot":        func(ctx context.Context, c *bambu.Client) error { return c.ResetSlot(ctx, tagless) },
		"StopDrying":       func(ctx context.Context, c *bambu.Client) error { return c.StopDrying(ctx, 0) },
		"CloseErrorDialog": func(ctx context.Context, c *bambu.Client) error { return c.CloseErrorDialog(ctx, pausedCode) },
		"PlanRackPrint": func(ctx context.Context, c *bambu.Client) error {
			_, err := c.PlanRackPrint(ctx, job, slicing)

			return err
		},
		"StartPrint":            startPrint,
		"LoadFilament":          load(bambu.NewSlot(0, 0)),
		"LoadFilamentInto":      loadInto(bambu.NewSlot(0, 0), 0),
		"UnloadFilament":        unload,
		"SetNozzleTemperature":  heatNozzle(200),
		"SetBedTemperature":     heatBed(60),
		"SetChamberTemperature": heatChamber(40),
		"SetFan":                setFan(bambu.FanPart, 50),
		"Calibrate":             calibrate(bambu.CalibrationBedLeveling),
		"SetSetting":            configure(bambu.SettingPromptSound, "on"),
		"StartDrying":           dry(bambu.DryingRequest{Filament: "PETG", Temperature: 45, Hours: 1}),
		"ReadRFID":              readTag(tagless),
		"SelectFlowProfile":     selectProfile(bambu.NewSlot(0, 0), bambu.FlowProfile{Index: -1}),
		"RecoverError":          recoverError(pausedCode, bambu.ActionResume),
	} {
		if err := run(t.Context(), c); !errors.Is(err, bambu.ErrUnsupported) {
			t.Errorf("%s: error = %v, want ErrUnsupported", name, err)
		}
	}

	if sent := controls(f); len(sent) != 0 {
		t.Errorf("sent %+v", sent)
	}
}

// Next to what is refused, this still goes out.
func TestControl_Allowed(t *testing.T) {
	t.Parallel()

	change := map[string]any{"command": "ams_change_filament"}

	for _, tt := range []struct {
		name    string
		status  map[string]any
		options []option
		run     action
		want    map[string]any // fields of the command sent
	}{
		{"a heater off in any state", with(bambutest.P2SStatus(), map[string]any{"gcode_state": ""}), nil, heatNozzle(0), map[string]any{"param": "M104 S0\n"}},
		{"a heater off in any mode", inMode(0x010), []option{withSerial(h2dSerial)}, heatBed(0), map[string]any{"param": "M140 S0\n"}},
		// A dryer heats its own unit, whatever the printer is set up for.
		{"dry in laser mode", inMode(0x010), []option{withSerial(h2dSerial)}, dry(bambu.DryingRequest{Filament: "PETG", Temperature: 45, Hours: 1}), map[string]any{"command": "ams_filament_drying"}},
		{"paused, load the external spool", pausedAt("255"), nil, load(bambu.ExternalSpool), change},
		{"paused, unload the external spool", pausedAt("254"), nil, unload, change},
		{"unload the active extruder", trayNow(bambutest.H2CStatus(), "4", 1, 0x0100), nil, unload, map[string]any{"ams_id": 0.0}},
		// Without snow, tray_now is all there is.
		{"unload a rack unit by tray_now", trayNow(bambutest.H3CStatus(), "29", -1), []option{withSerial(bambutest.H3CSerial)}, unload, map[string]any{"ams_id": 32.0}},
		{"off for a fan that the air duct does not list", bambutest.P2SStatus(), nil, setFan(bambu.FanChamber, 0), map[string]any{"command": "set_fan"}},

		// What halts or switches off needs nothing of the status.
		{"pause on part of a status", bambutest.P2SStatus(), []option{inPart}, pause, map[string]any{"command": "pause"}},
		{"stop on part of a status", bambutest.P2SStatus(), []option{inPart}, stop, map[string]any{"command": "stop"}},
		{"nozzle off on part of a status", bambutest.P2SStatus(), []option{inPart}, heatNozzle(0), map[string]any{"param": "M104 S0\n"}},
		{"bed off on part of a status", bambutest.P2SStatus(), []option{inPart}, heatBed(0), map[string]any{"command": "set_bed_temp", "temp": 0.0}},
		{"chamber off on part of a status", bambutest.P2SStatus(), []option{withSerial(h2dSerial), inPart}, heatChamber(0), map[string]any{"command": "set_ctt"}},
		{"fan off on part of a status", bambutest.P2SStatus(), []option{inPart}, setFan(bambu.FanPart, 0), map[string]any{"command": "set_fan"}},
		{"stop drying on part of a status", bambutest.P2SStatus(), []option{inPart}, func(ctx context.Context, c *bambu.Client) error {
			return c.StopDrying(ctx, 0)
		}, map[string]any{"command": "ams_filament_drying", "mode": 0.0}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c, f := connected(t, tt.status, tt.options...)

				if err := tt.run(t.Context(), c); err != nil {
					t.Fatal(err)
				}

				body := lastBody(t, f)
				for k, v := range tt.want {
					if body[k] != v {
						t.Errorf("%s = %v, want %v in %v", k, body[k], v, body)
					}
				}
			})
		})
	}
}

// A dry run is made before a person confirms, so it must send nothing, whether
// it refuses or not.
func TestDryRun_SendsNothing(t *testing.T) {
	t.Parallel()

	c, f := connected(t, bambutest.P2SStatus())
	d := c.DryRun()

	for name, run := range map[string]action{
		"nozzle": heatNozzle(200),
		"load":   load(bambu.NewSlot(0, 0)),
		"print":  startPrint,
		"pause":  func(ctx context.Context, c *bambu.Client) error { return c.Pause(ctx) },
	} {
		if err := run(t.Context(), d); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	if cmds := controls(f); len(cmds) != 0 {
		t.Errorf("sent %+v", cmds)
	}

	// The one message that waits for no reply is refused as the real one is.
	closed, _ := connected(t, p2sWith(map[string]any{"print_error": pausedCode}))
	if err := errors.Join(closed.Close(), closed.DryRun().CloseErrorDialog(t.Context(), pausedCode)); !errors.Is(err, bambu.ErrUnreachable) {
		t.Errorf("CloseErrorDialog on a closed connection = %v, want ErrUnreachable", err)
	}
}
