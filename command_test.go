package bambu_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

var black = bambu.SlotFilament{
	FilamentID: "GFG99", SettingID: "GFSG99", Type: "PETG", Color: "#000000", MinNozzleTemperature: 220, MaxNozzleTemperature: 270,
}

var matte = bambu.FlowProfile{
	Index: 3, Name: "matte", FilamentID: "GFG99", SettingID: "GFSG99", K: 0.035, N: 1.4, Diameter: 0.4, NozzleID: "HS00-0.4",
}

// What each command sends, in full: one message, or two that belong together.
func TestCommands_Payloads(t *testing.T) {
	t.Parallel()

	idle, p2s, every, paused := bambutest.DefaultStatus(), bambutest.P2SStatus(), p2sWith(nil), pausedWith(nil)
	dual := twoExtruderStatus()
	h2d := []option{withSerial(h2dSerial)}
	onA2L := []option{withSerial(a2lSerial)}
	onH3C := []option{withSerial(bambutest.H3CSerial)}
	onP3C := []option{withSerial(p3cSerial)}

	older := with(amsStatus(), map[string]any{"gcode_state": "IDLE", "vt_tray": map[string]any{"id": "254", "tray_type": ""}})
	// 255: nothing is loaded in the toolhead.
	older["ams"].(map[string]any)["tray_now"] = "255"

	inspecting := bambutest.DefaultStatus()
	inspecting["xcam"] = map[string]any{"printing_monitor": true}

	// Purifying to the outside takes a chamber fan in the air duct.
	exhaust := p2sWith(nil)
	exhaust["device"] = bambutest.WithFan(field(exhaust, "device"), int(bambu.FanChamber), 0)

	rack := unitStatus(map[string]any{
		// Type 6 is a rack AMS, whose zone of two slots dries.
		"info": "6",
		"zone_info": []any{
			map[string]any{"zone_id": 1, "zone_slots": []any{0, 1, 2}},
			map[string]any{"zone_id": 2, "zone_slots": []any{2, 3}, "info": "0", "dry_sf_reason": []any{}},
		},
	})
	// The presence bits of units built into a rack are 13 and 14.
	field(rack, "ams")["ams_exist_bits"] = "2000"

	// A direct rack with flow profiles to select, fed from snow.
	h3c := func(snow int) map[string]any { return h3cFed(snow, map[string]any{"cali_version": 0}) }

	// The print head of this one is fed from slot 4 of its built-in unit.
	p3c := p3cStatus()
	trays, _ := amsUnit(p3c, 0)["tray"].([]any)
	amsUnit(p3c, 0)["tray"] = append(trays, map[string]any{"id": "4", "tray_type": "PLA"})
	p3c["device"].(map[string]any)["extruder"] = map[string]any{
		"state": 1, "info": []any{map[string]any{"id": 0, "temp": 25, "snow": 33<<8 | 4}},
	}

	for _, tt := range []struct {
		name    string
		status  map[string]any
		options []option
		run     action
		want    string
	}{
		{"pause", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.Pause(ctx) },
			`{"print":{"command":"pause","param":""}}`},
		{"resume", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.Resume(ctx) },
			`{"print":{"command":"resume","param":""}}`},
		{"stop", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.Stop(ctx) },
			`{"print":{"command":"stop","param":""}}`},
		{"speed", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.SetSpeed(ctx, bambu.SpeedSport) },
			`{"print":{"command":"print_speed","param":"3"}}`},
		{"fan by g-code", idle, nil, setFan(bambu.FanAux, 50),
			`{"print":{"command":"gcode_line","param":"M106 P2 S128\n"}}`},
		{"fan with air duct", dual, h2d, setFan(bambu.FanChamber, 80),
			`{"print":{"command":"set_fan","fan_index":3,"speed":80}}`},
		{"nozzle", idle, nil, heatNozzle(220),
			`{"print":{"command":"gcode_line","param":"M104 S220\n"}}`},
		{"left nozzle", dual, h2d, func(ctx context.Context, c *bambu.Client) error { return c.SetNozzleTemperature(ctx, 1, 350) },
			`{"print":{"command":"set_nozzle_temp","extruder_index":1,"target_temp":350}}`},
		{"bed", idle, nil, heatBed(60),
			`{"print":{"command":"gcode_line","param":"M140 S60\n"}}`},
		{"chamber", dual, h2d, heatChamber(60),
			`{"print":{"command":"set_ctt","ctt_val":60}}`},
		{"light", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.SetLight(ctx, true) },
			`{"system":{"command":"ledctrl","interval_time":1000,"led_mode":"on","led_node":"chamber_light",` +
				`"led_off_time":500,"led_on_time":500,"loop_times":1}}`},
		{"skip objects", idle, nil, func(ctx context.Context, c *bambu.Client) error { return c.SkipObjects(ctx, []int{21, 34}) },
			`{"print":{"command":"skip_objects","obj_list":[21,34]}}`},

		{"load filament", idle, nil, func(ctx context.Context, c *bambu.Client) error {
			return c.LoadFilament(ctx, bambu.NewSlot(1, 2), bambu.FilamentTemperatures{Current: 220, Target: 240})
		}, `{"print":{"ams_id":1,"command":"ams_change_filament","curr_temp":220,"slot_id":2,"tar_temp":240,"target":6}}`},
		{"unload from the active extruder", dual, h2d, unload,
			`{"print":{"ams_id":128,"command":"ams_change_filament","curr_temp":210,"slot_id":255,"tar_temp":210,"target":255}}`},
		// 255 as the target means unload, so the older firmware takes 254.
		{"external spool on older firmware", legacyStatus(nil), nil, load(bambu.ExternalSpool),
			`{"print":{"ams_id":254,"command":"ams_change_filament","curr_temp":210,"slot_id":0,"tar_temp":210,"target":254}}`},
		{"external spool on newer firmware", legacyStatus(map[string]any{"cfg": "0", "aux": "0", "stat": "0"}), nil, load(bambu.ExternalSpool),
			`{"print":{"ams_id":255,"command":"ams_change_filament","curr_temp":210,"slot_id":0,"tar_temp":210,"target":255}}`},
		// Bambu Studio names the unit as target of a unit from 16 on.
		{"load from a mixed AMS lite", a2lLite(0xFFFF, nil), onA2L, load(liteSlot),
			`{"print":{"ams_id":16,"command":"ams_change_filament","curr_temp":210,"slot_id":1,"tar_temp":210,"target":16}}`},
		// With a switcher the printer is told which extruder to load.
		{"load into an extruder", switcherStatus(onInputA), []option{withSerial("20P00A000000001")},
			func(ctx context.Context, c *bambu.Client) error {
				return c.LoadFilamentInto(ctx, bambu.NewSlot(0, 0), 1, bambu.FilamentTemperatures{})
			}, `{"print":{"ams_id":0,"command":"ams_change_filament","curr_temp":210,"extruder_id":1,"slot_id":0,"tar_temp":210,"target":0}}`},

		// A direct rack is addressed as Bambu Studio 02.09 does it, and an unload
		// names the slot, so that its own feeder retracts.
		{"load a rack unit", h3c(nothingFed), onH3C, load(feederSlot),
			`{"print":{"ams_id":32,"command":"ams_change_filament","curr_temp":210,"extruder_id":0,"slot_id":2,"tar_temp":210,"target":32}}`},
		{"unload a rack unit", h3c(32<<8 | 2), onH3C, unload,
			`{"print":{"ams_id":32,"command":"ams_change_filament","curr_temp":210,"extruder_id":0,"slot_id":253,"tar_temp":210,"target":255}}`},
		{"unload the third holder", h3c(253 << 8), onH3C, unload,
			`{"print":{"ams_id":253,"command":"ams_change_filament","curr_temp":210,"extruder_id":0,"slot_id":255,"tar_temp":210,"target":255}}`},
		{"flow profile of a rack unit", h3c(nothingFed), onH3C, selectProfile(feederSlot, bambu.FlowProfile{Index: -1}),
			`{"print":{"ams_id":32,"cali_idx":-1,"command":"extrusion_cali_sel","filament_id":"GFA00",` +
				`"nozzle_diameter":"0.4","slot_id":2,"tray_id":30}}`},
		// As a P3C was reported to take them.
		{"load on a P3C", p3c, onP3C, load(bambu.NewSlot(33, 4)),
			`{"print":{"ams_id":33,"command":"ams_change_filament","curr_temp":210,"extruder_id":0,"slot_id":4,"tar_temp":210,"target":33}}`},
		{"unload on a P3C", p3c, onP3C, unload,
			`{"print":{"ams_id":33,"command":"ams_change_filament","curr_temp":210,"extruder_id":0,"slot_id":251,"tar_temp":210,"target":255}}`},

		{"set a slot", every, nil, func(ctx context.Context, c *bambu.Client) error { return c.SetSlotFilament(ctx, tagless, black) },
			`{"print":{"ams_id":0,"cols":["000000FF"],"command":"ams_filament_setting","ctype":2,"nozzle_temp_max":270,` +
				`"nozzle_temp_min":220,"setting_id":"GFSG99","slot_id":1,"tray_color":"000000FF","tray_id":1,` +
				`"tray_info_idx":"GFG99","tray_type":"PETG"}}`},
		{"set the external spool", older, nil, func(ctx context.Context, c *bambu.Client) error {
			return c.SetSlotFilament(ctx, bambu.ExternalSpool, black)
		},
			`{"print":{"ams_id":255,"command":"ams_filament_setting","nozzle_temp_max":270,"nozzle_temp_min":220,` +
				`"setting_id":"GFSG99","slot_id":0,"tray_color":"000000FF","tray_id":254,"tray_info_idx":"GFG99","tray_type":"PETG"}}`},
		{"reset a slot", p2s, nil, func(ctx context.Context, c *bambu.Client) error { return c.ResetSlot(ctx, tagless) },
			`{"print":{"ams_id":0,"command":"ams_filament_setting","nozzle_temp_max":0,"nozzle_temp_min":0,"setting_id":"",` +
				`"slot_id":1,"tray_color":"FFFFFF00","tray_id":1,"tray_info_idx":"","tray_type":""}}`},
		{"read a tag", p2s, nil, readTag(tagless),
			`{"print":{"ams_id":0,"command":"ams_get_rfid","mode":0,"slot_id":1}}`},
		{"read a tag on an older printer", older, nil, readTag(tagless),
			`{"print":{"command":"gcode_line","param":"M620 R1\n"}}`},

		{"recover: resume", paused, nil, recoverError(pausedCode, bambu.ActionResume),
			`{"print":{"command":"resume","err":"83918962","job_id":"4711","param":"reserve"}}`},
		{"recover: don't remind", paused, nil, recoverError(pausedCode, bambu.ActionDontRemind),
			`{"print":{"command":"idle_ignore","err":"83918962","type":0}}`},
		{"recover: retry", paused, nil, recoverError(pausedCode, bambu.ActionRetry),
			`{"print":{"command":"ams_control","param":"resume"}}`},
		{"recover: recheck nozzle", paused, nil, recoverError(pausedCode, bambu.ActionRecheckNozzle),
			`{"print":{"command":"refresh_nozzle"}}`},
		{"recover: stop buzzer", paused, nil, recoverError(pausedCode, bambu.ActionStopBuzzer),
			`{"print":{"command":"buzzer_ctrl","mode":0}}`},
		{"recover: clear, then close the dialog", paused, nil, recoverError(pausedCode, bambu.ActionClear),
			`{"print":{"command":"clean_print_error","print_error":83918962,"subtask_id":"0"}}` +
				`{"system":{"action":"close","command":"uiop","err":"05008072","name":"print_error","source":1,"type":"dialog"}}`},
		{"close the error dialog", pausedWith(map[string]any{"gcode_state": "FAILED"}), nil,
			func(ctx context.Context, c *bambu.Client) error { return c.CloseErrorDialog(ctx, pausedCode) },
			`{"system":{"action":"close","command":"uiop","err":"05008072","name":"print_error","source":1,"type":"dialog"}}`},

		{"calibration", p2s, nil, calibrate(bambu.CalibrationBedLeveling, bambu.CalibrationVibration),
			`{"print":{"command":"calibration","option":6}}`},
		{"flow profile", p2s, nil, selectProfile(tagless, matte),
			`{"print":{"ams_id":0,"cali_idx":3,"command":"extrusion_cali_sel","filament_id":"GFG99",` +
				`"nozzle_diameter":"0.4","slot_id":1,"tray_id":1}}`},

		{"setting with an option number", every, nil, configure(bambu.SettingAutoRecovery, "on"),
			`{"print":{"auto_recovery":true,"command":"print_option","option":1}}`},
		{"setting that is on or off", every, nil, configure(bambu.SettingPromptSound, "off"),
			`{"print":{"command":"print_option","sound_enable":false}}`},
		{"air purification", exhaust, nil, configure(bambu.SettingPurifyAir, "outside"),
			`{"print":{"air_purification":2,"command":"print_option"}}`},
		{"nozzle blob detection", every, nil, configure(bambu.SettingNozzleBlobDetection, "auto"),
			`{"print":{"command":"print_option","nozzle_blob_detect_v2":2}}`},
		{"idle heating protection", p2s, nil, configure(bambu.SettingIdleHeatingProtection, "off"),
			`{"print":{"command":"set_against_continued_heating_mode","enable":false}}`},
		{"door check", every, nil, configure(bambu.SettingDoorCheck, "slow_down"),
			`{"system":{"command":"set_door_stat","config":3}}`},
		{"switching a detector off keeps the sensitivity", every, nil, configure(bambu.SettingSpaghettiDetection, "off"),
			`{"xcam":{"command":"xcam_control_set","control":false,"enable":false,"halt_print_sensitivity":"medium",` +
				`"module_name":"spaghetti_detector","print_halt":true}}`},
		{"detector of older firmware", inspecting, []option{withSerial("00M00A000000001")}, configure(bambu.SettingAIMonitoring, "never_halt"),
			`{"xcam":{"command":"xcam_control_set","control":true,"enable":true,"halt_print_sensitivity":"never_halt",` +
				`"module_name":"printing_monitor","print_halt":true}}`},
		{"camera recording", every, nil, configure(bambu.SettingCameraRecording, "off"),
			`{"camera":{"command":"ipcam_record_set","control":"disable"}}`},
		{"camera resolution", every, nil, configure(bambu.SettingCameraResolution, "1080p"),
			`{"camera":{"command":"ipcam_resolution_set","resolution":"1080p"}}`},
		{"air duct", every, nil, configure(bambu.SettingAirDuct, "heating"),
			`{"print":{"command":"set_airduct","modeId":1,"submode":-1}}`},

		// The softening point of a filament may lie above what the dryer reaches.
		{"start drying", p2s, nil, dry(bambu.DryingRequest{Filament: "PETG", Temperature: 65, Hours: 8, CoolingTemperature: 100, RotateSpool: true}),
			`{"print":{"ams_id":0,"close_power_conflict":false,"command":"ams_filament_drying","cooling_temp":100,` +
				`"duration":8,"filament":"PETG","humidity":0,"mode":1,"rotate_tray":true,"temp":65,"zone_id":0}}`},
		{"stop drying", p2s, nil, func(ctx context.Context, c *bambu.Client) error { return c.StopDrying(ctx, 0) },
			`{"print":{"ams_id":0,"close_power_conflict":false,"command":"ams_filament_drying","cooling_temp":0,` +
				`"duration":0,"filament":"","humidity":0,"mode":0,"rotate_tray":false,"temp":0}}`},
		{"dry a rack zone", rack, nil, dry(bambu.DryingRequest{Filament: "ABS", Temperature: 85, Hours: 72}),
			`{"print":{"ams_id":0,"close_power_conflict":false,"command":"ams_filament_drying","cooling_temp":50,` +
				`"duration":72,"filament":"ABS","humidity":0,"mode":1,"rotate_tray":false,"temp":85,"zone_id":2}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c, f := connected(t, tt.status, tt.options...)

				if err := tt.run(t.Context(), c); err != nil {
					t.Fatal(err)
				}

				// Not every command is waited for.
				synctest.Wait()

				var got strings.Builder
				for _, cmd := range controls(f) {
					got.WriteString(`{"` + cmd.Section + `":` + sentJSON(t, cmd) + `}`)
				}

				if got.String() != tt.want {
					t.Errorf("sent %s\nwant %s", got.String(), tt.want)
				}
			})
		})
	}
}

// A stored profile with a value outside what a printer can apply is left out, and
// so is one of another nozzle. A P2S with nothing stored refuses the request
// instead of sending an empty table.
func TestFlowProfiles_LeavesOutUnusable(t *testing.T) {
	t.Parallel()

	c, f := connected(t, bambutest.P2SStatus())
	f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
		return []bambutest.Report{{"print": map[string]any{
			"command": "extrusion_cali_get", "sequence_id": cmd.SequenceID(), "nozzle_diameter": "0.4",
			"filaments": []any{
				map[string]any{
					"cali_idx": 3, "name": "matte", "filament_id": "GFG99", "setting_id": "GFSG99", "k_value": "0.035",
					"n_coef": "1.4", "nozzle_id": "HS00-0.4",
				},
				map[string]any{"cali_idx": 4, "filament_id": "GFG99", "k_value": "0.05", "nozzle_diameter": "0.6"},
				map[string]any{"cali_idx": 5, "filament_id": "GFG99", "k_value": "99"},
			},
		}}}, cmd.Name() == "extrusion_cali_get"
	})

	if got, err := c.FlowProfiles(t.Context(), 0); err != nil || !reflect.DeepEqual(got, []bambu.FlowProfile{matte}) {
		t.Errorf("profiles = %+v, %v", got, err)
	}

	f.Script(answer("extrusion_cali_get", "fail", map[string]any{"reason": "Cann't find", "filaments": []any{}}))

	if got, err := c.FlowProfiles(t.Context(), 0.4); err != nil || len(got) != 0 {
		t.Errorf("no table: %+v, %v", got, err)
	}
}

func TestCommands_ReplyDecidesOutcome(t *testing.T) {
	t.Parallel()

	reply := func(reports func(bambutest.Command) []bambutest.Report) bambutest.Script {
		return func(cmd bambutest.Command) ([]bambutest.Report, bool) { return reports(cmd), true }
	}

	for _, tt := range []struct {
		name   string
		script bambutest.Script
		// waited is how long the call takes: nothing with a reply, else the reply
		// timeout.
		waited time.Duration
		want   error
	}{
		{"success in upper case", answer("pause", "SUCCESS", nil), 0, nil},
		{"rejected", answer("pause", "failed", map[string]any{"reason": "no print running"}), 0, bambu.ErrRejected},
		{"error code without result", reply(func(c bambutest.Command) []bambutest.Report {
			c.Body["err_code"] = 1234

			return []bambutest.Report{{"print": c.Body}}
		}), 0, bambu.ErrRejected},
		{"verification", answer("pause", "failed", map[string]any{"reason": "mqtt message verify failed"}), 0, bambu.ErrDeveloperModeOff},
		{"silence", reply(func(bambutest.Command) []bambutest.Report { return nil }), 10 * time.Second, bambu.ErrNoReply},
		{"reply to another sequence id", reply(func(c bambutest.Command) []bambutest.Report {
			c.Body["sequence_id"] = "1"

			return []bambutest.Report{bambutest.Ack(c, "success", nil)}
		}), 10 * time.Second, bambu.ErrNoReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c, f := connected(t, bambutest.DefaultStatus())
				f.Script(tt.script)

				began := time.Now()

				err := c.Pause(t.Context())
				if !errors.Is(err, tt.want) || time.Since(began) != tt.waited {
					t.Fatalf("err = %v after %v, want %v after %v", err, time.Since(began), tt.want, tt.waited)
				}

				// A reason would say that the sending was what did not end.
				var ce *bambu.CommandError
				if tt.waited != 0 && (!errors.As(err, &ce) || ce.Reason != "") {
					t.Errorf("err = %#v, want a CommandError without a reason", err)
				}
			})
		})
	}
}

// A command whose connection is lost or whose caller gives up may have been
// carried out. One whose caller has already given up is not sent.
func TestCommands_InterruptedMayHaveRun(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	c, f := connected(t, bambutest.DefaultStatus())
	f.Script(func(bambutest.Command) ([]bambutest.Report, bool) {
		cancel()

		return nil, true
	})

	err := c.Stop(ctx)
	if !errors.Is(err, bambu.ErrNoReply) || !errors.Is(err, context.Canceled) || errors.Is(err, bambu.ErrUnreachable) {
		t.Errorf("cancelled: %v", err)
	}

	if err := c.Stop(ctx); errors.Is(err, bambu.ErrNoReply) || len(controls(f)) != 1 {
		t.Errorf("already cancelled: %v, %d commands", err, len(controls(f)))
	}

	f.Script(func(bambutest.Command) ([]bambutest.Report, bool) {
		f.DropMQTT()

		return nil, true
	})

	if err := c.Err(); err != nil {
		t.Errorf("connected: Err = %v", err)
	}

	err = c.Stop(t.Context())
	if !errors.Is(err, bambu.ErrNoReply) || !errors.Is(err, bambu.ErrUnreachable) || !strings.Contains(err.Error(), "connection lost") {
		t.Errorf("connection lost: %v", err)
	}

	<-c.Done()

	if err := c.Err(); !errors.Is(err, bambu.ErrUnreachable) {
		t.Errorf("connection lost: Err = %v", err)
	}

	// So may one whose sending fails, the message that closes a dialog included.
	status := p2sWith(map[string]any{"print_error": pausedCode})
	for name, run := range map[string]action{
		"stop": stop,
		"close the dialog": func(ctx context.Context, c *bambu.Client) error {
			return c.CloseErrorDialog(ctx, pausedCode)
		},
	} {
		var s stall

		c, err := bambu.Dial(t.Context(), s.wrap(start(t, withStatus(status)).Config()))
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = c.Close() })
		s.broken.Store(true)

		err = run(t.Context(), c)
		if !errors.Is(err, bambu.ErrNoReply) || !errors.Is(err, bambu.ErrUnreachable) {
			t.Errorf("%s, sending fails: %v", name, err)
		}
	}
}

func TestCommand_QuietConnectionKeepsReplyTimeout(t *testing.T) {
	t.Parallel()

	const reply = 10 * time.Second

	for _, tt := range []struct {
		name  string
		quiet func(*stall)
		// limits are those of commands given one after the other. The reply timeout
		// is the default; a shorter one is the deadline of the context.
		limits []time.Duration
	}{
		{"no acknowledgement", func(s *stall) { s.silent.Store(true) }, []time.Duration{reply}},
		// The writer of the connection takes the first command off the caller's
		// hands; the next ones cannot be handed over. All end before the first
		// ping, which would stop the clock of the bubble behind the stuck write.
		{"sending blocks", func(s *stall) { s.stuck.Store(true) }, []time.Duration{reply, reply, time.Second, time.Second}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var s stall

				c, err := bambu.Dial(t.Context(), s.wrap(start(t).Config()))
				if err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { _ = c.Close() })
				tt.quiet(&s)

				for _, limit := range tt.limits {
					ctx, cancel := t.Context(), context.CancelFunc(func() {})
					if limit != reply {
						ctx, cancel = context.WithTimeout(ctx, limit)
					}

					defer cancel()

					began := time.Now()
					err := c.SetLight(ctx, true)

					// The command may have left, so it is not reported as unsent.
					if !errors.Is(err, bambu.ErrNoReply) || errors.Is(err, bambu.ErrUnreachable) || time.Since(began) != limit {
						t.Fatalf("err = %v after %v, want ErrNoReply after %v", err, time.Since(began), limit)
					}
				}
			})
		})
	}
}

// The second message that clears an error is not answered, and a connection that
// takes no more must not hold the call for ever.
func TestRecoverError_ClearOnAStuckConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var s stall

		f := start(t, withStatus(pausedWith(nil)))

		c, err := bambu.Dial(t.Context(), s.wrap(f.Config()))
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = c.Close() })
		f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
			s.stuck.Store(true)

			return []bambutest.Report{bambutest.Ack(cmd, "success", nil)}, cmd.Name() == "clean_print_error"
		})

		began := time.Now()

		if err := c.RecoverError(t.Context(), pausedCode, bambu.ActionClear); err != nil || time.Since(began) != 10*time.Second {
			t.Errorf("RecoverError = %v after %v", err, time.Since(began))
		}
	})
}
