package bambu_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// h2cPrint is a plate with filament 1 on the left nozzle, from AMS B, and
// filament 4 on the right one, from AMS A. Filaments 2 and 3 are not used.
func h2cPrint() (bambu.PrintJob, bambu.RackSlicing) {
	job := bambu.PrintJob{
		File: bambu.ExternalPrintFile("/two.gcode.3mf"), Plate: 1, AllowUntried: true,
		Filaments: []bambu.Slot{bambu.NewSlot(1, 0), bambu.UnusedSlot, bambu.UnusedSlot, bambu.NewSlot(0, 0)},
	}
	slicing := bambu.RackSlicing{
		Filaments: []bambu.SlicedFilament{
			{Number: 1, Extruder: 1, Nozzle: 0, Diameter: 0.4, Flow: bambu.FlowStandard},
			{Number: 4, Extruder: 0, Nozzle: 1, Diameter: 0.4, Flow: bambu.FlowStandard},
		},
		Changes: []int{4, 1, 4},
	}

	return job, slicing
}

// h3cPrint is a plate for an H3C with a filament from a built-in unit and one
// from the third external holder.
func h3cPrint() (bambu.PrintJob, bambu.RackSlicing) {
	job := bambu.PrintJob{
		File: bambu.ExternalPrintFile("/one.gcode.3mf"), Plate: 1, AllowUntried: true,
		Filaments: []bambu.Slot{bambu.NewSlot(32, 1), bambu.NewSlot(253, 0)},
	}
	slicing := bambu.RackSlicing{
		Filaments: []bambu.SlicedFilament{
			{Number: 1, Diameter: 0.4, Flow: bambu.FlowStandard},
			{Number: 2, Diameter: 0.4, Flow: bambu.FlowHigh},
		},
		Changes: []int{1, 2},
	}

	return job, slicing
}

func rackPrinter(t *testing.T, serial string, status map[string]any, mapping ...int) (*bambutest.Printer, *bambu.Client) {
	t.Helper()

	f := start(t, withSerial(serial), withStatus(status))
	f.SetNozzleMapping(mapping...)

	return f, connect(t, f)
}

func names(commands []bambutest.Command) []string {
	out := []string{}
	for _, c := range commands {
		out = append(out, c.Name())
	}

	return out
}

// sentJSON returns a received command without its sequence id.
func sentJSON(t *testing.T, c bambutest.Command) string {
	t.Helper()

	if c.SequenceID() == "" {
		t.Error("no sequence id")
	}

	// A copy: the fake may still be answering the command, which reads its body.
	body := maps.Clone(c.Body)
	delete(body, "sequence_id")

	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestStartPrint_RackPayloads(t *testing.T) {
	t.Parallel()

	f, c := rackPrinter(t, bambutest.H2CSerial, bambutest.H2CStatus(), 1, -1, -1, 17)
	job, slicing := h2cPrint()

	plan, err := c.PlanRackPrint(t.Context(), job, slicing)
	if err != nil {
		t.Fatal(err)
	}

	if err := plan.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	sent := controls(f)
	if got := names(sent); !slices.Equal(got, []string{"get_auto_nozzle_mapping", "project_file"}) {
		t.Fatalf("commands = %v", got)
	}

	noSource := strings.Repeat(",65535", 28)
	wantRequest := `{"ams_mapping":[65535,256,65535,65535,0` + noSource + `],"calibration":0,` +
		`"command":"get_auto_nozzle_mapping","extrude_cali_manual_mode":0,"fila_info":[` +
		`{"cate":"GFA01","color":"FF0000FF","direction":1,"group":0,"id":1,"nozzle_d":"0.40","nozzle_v":"Standard"},` +
		`{"cate":"GFA00","color":"FFFFFFFF","direction":2,"group":1,"id":4,"nozzle_d":"0.40","nozzle_v":"Standard"}],` +
		`"filament_seq":[-1,1,-1,-1,0],"nozzle_info":[` +
		`{"cate":"GFA00","color":"688197FF","nozzle_d":"0.40","nozzle_v":"Standard","pos":17,"wear":0},` +
		`{"cate":"","color":"00000000","nozzle_d":"0.40","nozzle_v":"Standard","pos":1,"wear":0},` +
		`{"cate":"","color":"00000000","nozzle_d":"0.40","nozzle_v":"High Flow","pos":16,"wear":0},` +
		`{"cate":"","color":"00000000","nozzle_d":"0.20","nozzle_v":"Standard","pos":18,"wear":0},` +
		`{"cate":"","color":"00000000","nozzle_d":"0.40","nozzle_v":"Standard","pos":19,"wear":0}]}`

	if got := sentJSON(t, sent[0]); got != wantRequest {
		t.Errorf("request = %s\nwant %s", got, wantRequest)
	}

	wantPrint := `{"ams_mapping":[4,-1,-1,0],"ams_mapping2":[{"ams_id":1,"slot_id":0},{"ams_id":255,"slot_id":255},` +
		`{"ams_id":255,"slot_id":255},{"ams_id":0,"slot_id":0}],"auto_bed_leveling":0,` +
		`"bed_leveling":false,"bed_levelling":false,"bed_type":"auto","cfg":"0","command":"project_file",` +
		`"extrude_cali_flag":0,"extrude_cali_manual_mode":0,"file":"two.gcode.3mf","flow_cali":false,"layer_inspect":false,` +
		`"md5":"from_sd_card","nozzle_mapping":[1,-1,-1,17],"param":"Metadata/plate_1.gcode","profile_id":"0",` +
		`"project_id":"0","subtask_id":"0","subtask_name":"two","task_id":"0","timelapse":false,` +
		`"url":"ftp:///two.gcode.3mf","use_ams":true,"vibration_cali":false}`

	if got := sentJSON(t, sent[1]); got != wantPrint {
		t.Errorf("project_file = %s\nwant %s", got, wantPrint)
	}
}

// A direct rack feeds one extruder, chooses no hotend and is asked nothing.
func TestStartPrint_DirectRack(t *testing.T) {
	t.Parallel()

	f, c := rackPrinter(t, bambutest.H3CSerial, bambutest.H3CStatus())
	job, slicing := h3cPrint()

	plan, err := c.PlanRackPrint(t.Context(), job, slicing)
	if err != nil {
		t.Fatal(err)
	}

	if err := plan.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	sent := controls(f)
	if got := names(sent); !slices.Equal(got, []string{"project_file"}) {
		t.Fatalf("commands = %v", got)
	}

	want := `{"ams_mapping":[29,253],"ams_mapping2":[{"ams_id":32,"slot_id":1},{"ams_id":253,"slot_id":0}],` +
		`"auto_bed_leveling":0,"bed_leveling":false,"bed_levelling":false,"bed_type":"auto","command":"project_file",` +
		`"extrude_cali_flag":0,"extrude_cali_manual_mode":0,"file":"one.gcode.3mf","flow_cali":false,"layer_inspect":false,` +
		`"md5":"from_sd_card","nozzle_offset_cali":2,"param":"Metadata/plate_1.gcode","profile_id":"0",` +
		`"project_id":"0","subtask_id":"0","subtask_name":"one","task_id":"0","timelapse":false,` +
		`"url":"ftp:///one.gcode.3mf","use_ams":true,"vibration_cali":false}`

	if got := sentJSON(t, sent[0]); got != want {
		t.Errorf("project_file = %s\nwant %s", got, want)
	}
}

// Nothing at all is sent for a print that cannot be shown to be safe.
func TestPlanRackPrint_Refused(t *testing.T) {
	t.Parallel()

	type row struct {
		name, want string
		// direct is a row of an H3C, the others are of an H2C.
		direct  bool
		status  func(map[string]any)
		slicing func(*bambu.PrintJob, *bambu.RackSlicing)
	}

	for _, tt := range []row{
		{name: "printing", want: "RUNNING", status: func(s map[string]any) { s["gcode_state"] = "RUNNING" }},
		{name: "rack moving", want: "at rest", status: func(s map[string]any) { device(s, "holder")["stat"] = 1 }},
		// Bits 4-7 of the state of the nozzles count the hotends being read.
		{name: "reading hotends", want: "reading its hotends", status: func(s map[string]any) { device(s, "nozzle")["state"] = 1 << 4 }},
		{name: "another kind of rack", want: "direct nozzle rack", status: func(s map[string]any) { device(s, "holder")["info2"] = 0x3FE3 }},
		{name: "no room to change hotends", want: "remove at least one hotend", status: func(s map[string]any) {
			var info []any
			for _, id := range []int{0, 1, 16, 17, 18, 19, 20, 21} {
				info = append(info, map[string]any{"id": id, "type": "HS01", "diameter": 0.4, "stat": 0})
			}

			device(s, "nozzle")["info"] = info
			delete(device(s, "nozzle"), "exist")
		}},
		{name: "hotend unconfirmed", want: "not confirmed", status: func(s map[string]any) { hotend(s, 1)["stat"] = 1 }},
		{name: "left nozzle of another size", want: "0.6 mm", status: func(s map[string]any) { hotend(s, 1)["diameter"] = 0.6 }},
		{name: "no rack hotend fits", want: "no hotend on the print head or in the rack", status: func(s map[string]any) {
			hotend(s, 0)["diameter"], hotend(s, 19)["diameter"] = 0.6, 0.6
		}},
		{name: "slots feed the other nozzles", want: "right nozzle", status: func(s map[string]any) { amsUnit(s, 0)["info"] = "1103" }},
		{name: "empty tray", want: "is empty", status: func(s map[string]any) { field(s, "ams")["tray_exist_bits"] = "3" }},
		{name: "nozzles that move filaments", want: "dynamic", slicing: func(_ *bambu.PrintJob, s *bambu.RackSlicing) { s.DynamicNozzleMap = true }},
		{name: "nozzles of two sizes", want: "different diameters", slicing: func(_ *bambu.PrintJob, s *bambu.RackSlicing) { s.Filaments[0].Diameter = 0.2 }},
		{name: "filament without source", want: "has no source", slicing: func(j *bambu.PrintJob, _ *bambu.RackSlicing) { j.Filaments[0] = bambu.UnusedSlot }},

		{name: "slot's hotend of another flow", want: "flow type", direct: true, slicing: func(j *bambu.PrintJob, _ *bambu.RackSlicing) {
			j.Filaments[0] = bambu.NewSlot(32, 2)
		}},
		{
			name: "AMS bound to two hotends", want: "which single hotend", direct: true,
			status:  func(s map[string]any) { hotend(s, 17)["bind_ams"] = []any{0} },
			slicing: func(j *bambu.PrintJob, _ *bambu.RackSlicing) { j.Filaments[0] = bambu.NewSlot(0, 0) },
		},
		{name: "lost tool", want: "lost its tool", direct: true, status: func(s map[string]any) { device(s, "nozzle")["exist"] = 1<<16 | 1<<17 | 1<<19 }},
		{name: "place not calibrated", want: "calibrated", direct: true, status: func(s map[string]any) { device(s, "holder")["info2"] = 0x3FE3 &^ (1 << 6) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			serial, status := bambutest.H2CSerial, bambutest.H2CStatus()
			job, slicing := h2cPrint()

			if tt.direct {
				serial, status = bambutest.H3CSerial, bambutest.H3CStatus()
				job, slicing = h3cPrint()
			}

			if tt.status != nil {
				tt.status(status)
			}

			if tt.slicing != nil {
				tt.slicing(&job, &slicing)
			}

			f, c := rackPrinter(t, serial, status, 1, -1, -1, 17)

			plan, err := c.PlanRackPrint(t.Context(), job, slicing)
			if plan != nil || !errors.Is(err, bambu.ErrRackCheck) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("plan %v, err %v, want one saying %q", plan, err, tt.want)
			}

			if got := controls(f); len(got) != 0 {
				t.Errorf("sent %v", names(got))
			}
		})
	}
}

// A P3C prints only what is in its hotends already, so a print is planned only
// when the hotend says that it holds the filament of the slot.
func TestPlanRackPrint_P3CFilamentInHotend(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, want string
		// snow is what the hotend of the slot reports, nil when it reports none.
		snow any
	}{
		{name: "loaded", snow: 33 << 8},
		{name: "hotend empty", want: "is not in its hotend", snow: 255<<8 | 0xFF},
		{name: "another slot's filament", want: "is not in its hotend", snow: 33<<8 | 1},
		{name: "not reported", want: "does not say which filament"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := p3cStatus()
			delete(hotend(status, 0), "snow")

			if tt.snow != nil {
				hotend(status, 0)["snow"] = tt.snow
			}

			f, c := rackPrinter(t, p3cSerial, status)
			job := bambu.PrintJob{
				File: bambu.ExternalPrintFile("/one.gcode.3mf"), Plate: 1, AllowUntried: true,
				Filaments: []bambu.Slot{bambu.NewSlot(33, 0)},
			}
			slicing := bambu.RackSlicing{
				Filaments: []bambu.SlicedFilament{{Number: 1, Diameter: 0.4, Flow: bambu.FlowStandard}},
				Changes:   []int{1},
			}

			plan, err := c.PlanRackPrint(t.Context(), job, slicing)

			switch {
			case tt.want == "" && (plan == nil || err != nil):
				t.Fatalf("err = %v, want a plan", err)
			case tt.want != "" && (plan != nil || !errors.Is(err, bambu.ErrRackCheck) || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("plan %v, err %v, want one saying %q", plan, err, tt.want)
			}

			if got := controls(f); len(got) != 0 {
				t.Errorf("sent %v", names(got))
			}
		})
	}
}

// The printer's answer is not corrected: one that does not fit is refused.
func TestPlanRackPrint_BadMapping(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, want string
		reply      map[string]any
	}{
		{"sides swapped", "sliced for the left hotend", map[string]any{"mapping": []any{17, -1, -1, 1}}},
		{"left hotend for the right", "sliced for the right nozzle", map[string]any{"mapping": []any{1, -1, -1, 1}}},
		{"empty position", "does not show which single hotend", map[string]any{"mapping": []any{1, -1, -1, 20}}},
		{"other diameter", "0.2 mm", map[string]any{"mapping": []any{1, -1, -1, 18}}},
		{"unused filament named", "which the plate does not use", map[string]any{"mapping": []any{1, 17, -1, 19}}},
		{"success with an error", "reports error", map[string]any{"errno": 5, "mapping": []any{1, -1, -1, 17}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f, c := rackPrinter(t, bambutest.H2CSerial, bambutest.H2CStatus())
			f.Script(answer("get_auto_nozzle_mapping", "success", tt.reply))
			job, slicing := h2cPrint()

			plan, err := c.PlanRackPrint(t.Context(), job, slicing)
			if plan != nil || !errors.Is(err, bambu.ErrRackCheck) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("plan %v, err %v, want one saying %q", plan, err, tt.want)
			}
		})
	}
}

func TestStartPrint_RackChangedSincePlan(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(map[string]any){
		"hotend swapped": func(s map[string]any) { hotend(s, 19)["type"] = "HH01" },
		"another spool": func(s map[string]any) {
			units, _ := amsUnit(s, 0)["tray"].([]any)
			tray, _ := units[0].(map[string]any)
			tray["tray_color"] = "123456FF"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, c := rackPrinter(t, bambutest.H2CSerial, bambutest.H2CStatus(), 1, -1, -1, 17)
			job, slicing := h2cPrint()

			plan, err := c.PlanRackPrint(t.Context(), job, slicing)
			if err != nil {
				t.Fatal(err)
			}

			changed := bambutest.H2CStatus()
			change(changed)
			f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
				return []bambutest.Report{bambutest.Full(changed)}, cmd.Name() == "pushall"
			})

			if err := plan.Start(t.Context()); !errors.Is(err, bambu.ErrRackCheck) {
				t.Fatalf("err = %v", err)
			}

			if got := names(controls(f)); !slices.Equal(got, []string{"get_auto_nozzle_mapping"}) {
				t.Errorf("commands = %v", got)
			}
		})
	}
}

// A plan starts its print once, and it is the only thing that starts one. A
// plan of a dry run starts nothing.
func TestStartPrint_RackPlanStartsOnce(t *testing.T) {
	t.Parallel()

	f, c := rackPrinter(t, bambutest.H2CSerial, bambutest.H2CStatus(), 1, -1, -1, 17)
	job, slicing := h2cPrint()
	job.AllowUntried = false

	if _, err := c.PlanRackPrint(t.Context(), job, slicing); !errors.Is(err, bambu.ErrUntried) || len(controls(f)) != 0 {
		t.Fatalf("PlanRackPrint = %v, want ErrUntried and nothing sent", err)
	}

	job.AllowUntried = true

	plan, err := c.PlanRackPrint(t.Context(), job, slicing)
	if err != nil {
		t.Fatal(err)
	}

	for _, d := range []*bambu.Client{c, c.DryRun()} {
		if err := d.StartPrint(t.Context(), job); !errors.Is(err, bambu.ErrUnsupported) {
			t.Errorf("without a plan: %v", err)
		}

		other := job
		other.AllowUntried = false

		if err := d.StartPrint(t.Context(), other); !errors.Is(err, bambu.ErrUntried) {
			t.Errorf("not asked for: %v", err)
		}
	}

	dry, err := c.DryRun().PlanRackPrint(t.Context(), job, slicing)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []*bambu.RackPlan{dry, plan} {
		if err := p.Start(t.Context()); err != nil {
			t.Fatal(err)
		}

		if err := p.Start(t.Context()); !errors.Is(err, bambu.ErrInvalidArgument) {
			t.Errorf("second start: %v", err)
		}
	}

	want := []string{"get_auto_nozzle_mapping", "get_auto_nozzle_mapping", "project_file"}
	if got := names(controls(f)); !slices.Equal(got, want) {
		t.Errorf("commands = %v", got)
	}
}

// A printer configured as another model is not planned for: it would be taken
// to have the other kind of rack.
func TestPlanRackPrint_OtherModel(t *testing.T) {
	t.Parallel()

	f := start(t, withSerial(bambutest.H2CSerial), withStatus(bambutest.H2CStatus()))
	p := f.Config()
	p.Model = "H3C"

	c, err := bambu.Dial(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = c.Close() }()

	job, slicing := h2cPrint()
	if _, err := c.PlanRackPrint(t.Context(), job, slicing); !errors.Is(err, bambu.ErrUnsupported) || len(controls(f)) != 0 {
		t.Errorf("err = %v, want ErrUnsupported and nothing sent", err)
	}
}
