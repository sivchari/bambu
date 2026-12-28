package bambu_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// A P2S 01.02 has no detectors of tangles, blobs, air printing or plate
// alignment, and no filter in its air duct.
func TestStatus_SettingsOfAP2S(t *testing.T) {
	t.Parallel()

	c, _ := connected(t, bambutest.P2SStatus())
	s := c.Status()

	offered := []bambu.Setting{
		bambu.SettingAutoRecovery, bambu.SettingPromptSound, bambu.SettingDoorCheck, bambu.SettingPurifyAir,
		bambu.SettingSpaghettiDetection, bambu.SettingPurgePileupDetection, bambu.SettingNozzleClumpDetection,
		bambu.SettingForeignObjectDetection, bambu.SettingIdleHeatingProtection, bambu.SettingBuildPlateDetection,
		bambu.SettingCameraRecording, bambu.SettingCameraResolution, bambu.SettingAirDuct, bambu.SettingFilamentBackup,
	}
	slices.Sort(offered)

	if got := slices.Sorted(maps.Keys(s.Settings)); !slices.Equal(got, offered) {
		t.Errorf("settings = %q, want %q", got, offered)
	}

	calibrations := []bambu.Calibration{
		bambu.CalibrationBedLeveling, bambu.CalibrationVibration, bambu.CalibrationMotorNoise,
		bambu.CalibrationHighTemperatureBed, bambu.CalibrationNozzleClumpPosition,
	}
	if !slices.Equal(s.Calibrations, calibrations) || s.SlotsEditableWhilePrinting {
		t.Errorf("calibrations = %q, slots editable while printing: %t", s.Calibrations, s.SlotsEditableWhilePrinting)
	}

	defaultProfile := -1

	external := []bambu.Tray{{Slot: bambu.ExternalSpool, Color: "FFFFFF00", FlowProfile: &defaultProfile}}
	if !reflect.DeepEqual(s.ExternalSpools, external) {
		t.Errorf("external spools = %+v", s.ExternalSpools)
	}
}

func TestStatus_TwoExtruders(t *testing.T) {
	t.Parallel()

	c, _ := connected(t, twoExtruderStatus(), withSerial(h2dSerial))
	s := c.Status()

	nozzles := []bambu.Nozzle{
		{
			Extruder: 0, Temperature: bambu.Temperature{Current: 219, Target: 220}, Diameter: 0.4,
			Material: "hardened_steel", Flow: bambu.FlowStandard, Slot: new(bambu.NewSlot(0, 0)),
		},
		{
			Extruder: 1, Temperature: bambu.Temperature{Current: 150, Target: 260}, Diameter: 0.6,
			Material: "high_flow_tungsten_carbide", Flow: bambu.FlowHigh, Active: true, Slot: new(bambu.NewSlot(128, 0)),
		},
	}
	if !reflect.DeepEqual(s.Nozzles, nozzles) {
		t.Errorf("nozzles = %+v", s.Nozzles)
	}

	if want := (bambu.Temperature{Current: 99, Target: 100}); s.Bed != want {
		t.Errorf("bed = %+v, want %+v", s.Bed, want)
	}

	if len(s.AMS) != 2 {
		t.Fatalf("ams = %+v", s.AMS)
	}

	if extruders := [2]int{*s.AMS[0].Extruder, *s.AMS[1].Extruder}; extruders != [2]int{1, 0} {
		t.Errorf("units feed extruders %v, want [1 0]", extruders)
	}
}

// A unit on an input of the switcher feeds both nozzles.
func TestStatus_FilamentSwitcher(t *testing.T) {
	t.Parallel()

	c, _ := connected(t, switcherStatus(onInputA, onNoInput), withSerial("20P00A000000001"))
	s := c.Status()

	if !s.FilamentSwitcher || len(s.AMS) != 2 {
		t.Fatalf("status = %+v", s)
	}

	on, off := s.AMS[0], s.AMS[1]
	if got := [...]any{on.SwitchInput, on.Feeds(0), on.Feeds(1), off.Feeds(0)}; got != [...]any{"a", true, true, false} {
		t.Errorf("units = %+v", s.AMS)
	}
}

// A printer reports 0 where it does not know what is left, as for an external
// spool set by hand; only a tag makes 0 mean that the spool is used up.
func TestStatus_RemainingFilament(t *testing.T) {
	t.Parallel()

	for tag, known := range map[string]bool{"A1B2C3D400000100": true, "0000000000000000": false} {
		status := amsStatus()
		delete(status, "vt_tray")
		status["vir_slot"] = []any{map[string]any{"id": "255", "tray_type": "PLA", "tag_uid": tag, "remain": 0}}

		c, _ := connected(t, status)
		if got := c.Status().ExternalSpools[0].Remain; (got != nil) != known {
			t.Errorf("tag %s: remain = %v, want it known: %t", tag, got, known)
		}
	}
}

func TestStatus_PartialReportsMerge(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c, f := connected(t, amsStatus())

		// A tray that only carries its id has been emptied.
		f.Publish(bambutest.Push(map[string]any{"ams": map[string]any{"ams": []any{map[string]any{
			"id":   "0",
			"tray": []any{map[string]any{"id": "0", "remain": 79}, map[string]any{"id": "1"}},
		}}}}))
		f.Publish(bambutest.Push(map[string]any{"mc_percent": 38}))
		synctest.Wait()

		remain := 79
		trays := []bambu.Tray{
			{Slot: bambu.NewSlot(0, 0), Loaded: true, Present: true, Type: "PLA", Color: "FF0000FF", Remain: &remain},
			{Slot: bambu.NewSlot(0, 1), InUse: true},
			{Slot: bambu.NewSlot(0, 2)},
			{Slot: bambu.NewSlot(0, 3)},
		}

		s := c.Status()
		if s.Progress != 38 || s.Job.Name != "benchy" {
			t.Errorf("merged = %+v", s)
		}

		if got := s.AMS[0].Trays; !reflect.DeepEqual(got, trays) {
			t.Errorf("trays = %+v, want %+v", got, trays)
		}

		// A full report replaces everything learned before.
		f.SetStatus(map[string]any{"gcode_state": "IDLE"})
		synctest.Wait()

		if s = c.Status(); s.State != bambu.StateIdle || len(s.AMS) != 0 || s.Job.Name != "" {
			t.Errorf("stale fields after a full report: %+v", s)
		}

		if s, err := c.Refresh(t.Context()); err != nil || s.State != bambu.StateIdle || len(s.AMS) != 0 {
			t.Errorf("Refresh = %+v, %v", s, err)
		}
	})
}

// A partial report that changes the presence bits leaves the units in the list.
func TestStatus_UnpluggedUnits(t *testing.T) {
	t.Parallel()

	status := bambutest.DefaultStatus()
	// Bit 4 is the first AMS HT, bit 12 the mixed lite and bit 13 the rack unit.
	status["ams"] = map[string]any{"ams_exist_bits": "3010", "ams": []any{
		map[string]any{"id": "128", "info": "4", "tray": []any{map[string]any{"id": "0"}}},
		map[string]any{"id": "16", "info": "5", "tray": []any{map[string]any{"id": "0"}}},
		map[string]any{"id": "32", "info": "6", "tray": []any{map[string]any{"id": "0"}}},
	}}

	synctest.Test(t, func(t *testing.T) {
		c, f := connected(t, status)
		if got := len(c.Status().AMS); got != 3 {
			t.Fatalf("%d units listed, want 3", got)
		}

		f.Publish(bambutest.Push(map[string]any{"ams": map[string]any{"ams_exist_bits": "0"}}))
		synctest.Wait()

		if got := c.Status().AMS; len(got) != 0 {
			t.Errorf("units left: %+v", got)
		}
	})
}

// A spool the printer cannot tell the type of is there all the same.
func TestStatus_SpoolThePrinterDoesNotKnow(t *testing.T) {
	t.Parallel()

	c, _ := connected(t, p2sWith(map[string]any{"ams": map[string]any{
		"ams_exist_bits": "1", "tray_exist_bits": "1",
		"ams": []any{map[string]any{"id": "0", "info": "3", "tray": []any{map[string]any{"id": "0", "tray_type": ""}}}},
	}}))

	if tray := c.Status().AMS[0].Trays[0]; !tray.Present || tray.Loaded {
		t.Errorf("tray = %+v", tray)
	}
}

// The unit of an A1 does not say that it is an AMS lite.
func TestStatus_UnitOfAnA1(t *testing.T) {
	t.Parallel()

	c, _ := connected(t, p2sWith(map[string]any{"ams": map[string]any{"ams": []any{map[string]any{"id": "0"}}}}), withSerial(a1Serial))

	if got := c.Status().AMS[0].Type; got != bambu.AMSLite {
		t.Errorf("type = %v, want an AMS lite", got)
	}
}

// Values that no number holds must not stop the report from being read.
func TestStatus_NonsenseValues(t *testing.T) {
	t.Parallel()

	status := amsStatus()
	status["stg_cur"], status["print_error"] = 1e300, 1e300
	status["hms"] = []any{map[string]any{"attr": "-1e30", "code": 1}}

	c, _ := connected(t, status)

	if s := c.Status(); s.PrintError != nil || len(s.AMS) != 1 {
		t.Errorf("status = %+v", s)
	}
}

// The P1 and A1 families send no fun; a clear bit 4 of their flag3 says that
// commands are accepted. A set bit does not say that they are refused.
func TestStatus_DeveloperModeWithoutFun(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, serial string
		fields       map[string]any
		want         bambu.DeveloperMode
	}{
		{"bit clear on an A1", a1Serial, map[string]any{"flag3": 0x3628F}, bambu.DeveloperModeOn},
		{"bit set on an A1", a1Serial, map[string]any{"flag3": 0x3629F}, bambu.DeveloperModeUnknown},
		{"no flag3", a1Serial, nil, bambu.DeveloperModeUnknown},
		{"fun decides", a1Serial, map[string]any{"flag3": 0x3628F, "fun": "20000000"}, bambu.DeveloperModeOff},
		{"another family", p3cSerial, map[string]any{"flag3": 0x3628F}, bambu.DeveloperModeUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := bambutest.DefaultStatus()
			delete(status, "fun")

			c, _ := connected(t, with(status, tt.fields), withSerial(tt.serial))

			if got := c.Status().DeveloperMode; got != tt.want {
				t.Errorf("developer mode %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRefresh_Unanswered(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		c, f := connected(t, bambutest.DefaultStatus())
		f.Script(func(bambutest.Command) ([]bambutest.Report, bool) { return nil, true })

		began := time.Now()

		_, err := c.Refresh(t.Context())
		if !errors.Is(err, bambu.ErrNoReply) || !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != 15*time.Second {
			t.Fatalf("err = %v after %v, want ErrNoReply at the default limit", err, time.Since(began))
		}
	})
}

// The bits of fun and fun2 as observed on a P2S 01.02.00.00.
func TestStatus_InternalStorage(t *testing.T) {
	t.Parallel()

	status := bambutest.DefaultStatus()
	maps.Copy(status, map[string]any{"fun": "64039FD1B3FF9CB3", "fun2": "3973"})

	c, _ := connected(t, status)

	want := bambu.InternalStorage{FileService: true, Timelapses: true, Printing: true}
	if got := c.Status().InternalStorage; got != want {
		t.Errorf("InternalStorage = %+v, want %+v", got, want)
	}
}
