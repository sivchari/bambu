package bambu_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

func job() bambu.PrintJob {
	return bambu.PrintJob{
		File:        bambu.ExternalPrintFile("/models/benchy v2.gcode.3mf"),
		Plate:       2,
		Filaments:   []bambu.Slot{bambu.NewSlot(0, 3), bambu.UnusedSlot, bambu.ExternalSpool, bambu.NewSlot(128, 0)},
		BedLeveling: bambu.ChoiceOn,
		Timelapse:   bambu.TimelapseExternal,
	}
}

// The project_file of the printers without a nozzle rack is fixed to the byte.
func TestStartPrint_Golden(t *testing.T) {
	t.Parallel()

	const (
		before = `{"ams_mapping":[3,-1,-1,128],"ams_mapping2":[{"ams_id":0,"slot_id":3},{"ams_id":255,"slot_id":255},` +
			`{"ams_id":255,"slot_id":0},{"ams_id":128,"slot_id":0}],"auto_bed_leveling":1,` +
			`"bed_leveling":true,"bed_levelling":true,"bed_type":"auto","command":"project_file",` +
			`"extrude_cali_flag":0,"extrude_cali_manual_mode":0,"file":"benchy v2.gcode.3mf","flow_cali":false,` +
			`"layer_inspect":false,"md5":"from_sd_card",`
		param = `"param":"Metadata/plate_2.gcode","profile_id":"0","project_id":"0","subtask_id":"0",` +
			`"subtask_name":"benchy v2","task_id":"0","timelapse":true,`
		// Left out on a printer with two extruders.
		offset = `"nozzle_offset_cali":2,`
		after  = `"use_ams":true,"vibration_cali":false}`
		ftp    = `"url":"ftp:///models/benchy v2.gcode.3mf",`
		card   = `"url":"file:///sdcard/models/benchy v2.gcode.3mf",`
	)

	for serial, want := range map[string]string{
		"22E00A000000001": before + offset + param + ftp + after,
		// An X1, P1 and A1 read their card by another address: a P1P, a P1S, an A1
		// mini and an A1 here.
		"00M00A000000001": before + offset + param + card + after,
		"01S00A000000001": before + offset + param + card + after,
		"01P00A000000001": before + offset + param + card + after,
		"03000A000000001": before + offset + param + card + after,
		"03900A000000001": before + offset + param + card + after,
		// With two extruders "cfg" goes with every print.
		h2dSerial: strings.Replace(before, `"command"`, `"cfg":"0","command"`, 1) + param + ftp + after,
	} {
		f := start(t, withSerial(serial))
		if err := connect(t, f).StartPrint(t.Context(), job()); err != nil {
			t.Fatal(err)
		}

		if got, err := json.Marshal(lastBody(t, f)); err != nil || string(got) != want {
			t.Errorf("%s: project_file = %s\nwant %s", serial, got, want)
		}
	}
}

// The external spool is not fed by the AMS, and calibrations are sent as Bambu
// Studio gives automatic.
func TestStartPrint_ExternalSpool(t *testing.T) {
	t.Parallel()

	f := start(t)
	j := job()
	j.Filaments = []bambu.Slot{bambu.ExternalSpool}
	j.BedLeveling, j.FlowCalibration = bambu.ChoiceAuto, bambu.ChoiceOn

	if err := connect(t, f).StartPrint(t.Context(), j); err != nil {
		t.Fatal(err)
	}

	got := lastBody(t, f)
	for name, want := range map[string]any{
		"use_ams": false, "bed_leveling": false, "auto_bed_leveling": float64(bambu.ChoiceAuto), "flow_cali": true,
	} {
		if got[name] != want {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
}

func TestStartPrint_Refused(t *testing.T) {
	t.Parallel()

	rack := bambutest.DefaultStatus()
	rack["device"] = map[string]any{"holder": map[string]any{"info": 0, "stat": 0}}

	for _, tt := range []struct {
		name, serial, model string
		status              map[string]any
		slot                bambu.Slot
		want                error
	}{
		{name: "H2C not asked for", serial: "31B00A000000001", slot: bambu.NewSlot(0, 0), want: bambu.ErrUntried},
		{name: "H2C configured as H2D", serial: "31B00A000000001", model: "H2D", slot: bambu.NewSlot(0, 0), want: bambu.ErrUnsupported},
		{name: "H2D with a nozzle rack", serial: h2dSerial, status: rack, slot: bambu.NewSlot(0, 0), want: bambu.ErrUnsupported},
		{name: "no such slot", serial: bambutest.DefaultSerial, slot: bambu.NewSlot(0, 4), want: bambu.ErrInvalidArgument},
		{name: "a filament without a slot", serial: bambutest.DefaultSerial, want: bambu.ErrInvalidArgument},
		{name: "a number that NewSlot does not return", serial: bambutest.DefaultSerial, slot: bambu.Slot(0x30000), want: bambu.ErrInvalidArgument},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := []option{withSerial(tt.serial)}
			if tt.status != nil {
				opts = append(opts, withStatus(tt.status))
			}

			f := start(t, opts...)
			p := f.Config()
			p.Model = tt.model

			c, err := bambu.Dial(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = c.Close() }()

			j := job()
			j.Filaments = []bambu.Slot{tt.slot}
			// Only the first row is about not asking.
			j.AllowUntried = tt.want != bambu.ErrUntried

			if err := c.StartPrint(t.Context(), j); !errors.Is(err, tt.want) || len(controls(f)) != 0 {
				t.Errorf("err = %v, want %v; sent %+v", err, tt.want, controls(f))
			}
		})
	}
}
