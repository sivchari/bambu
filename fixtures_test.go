package bambu_test

// The statuses that fake printers report in these tests, and the serial numbers
// and slots that go with them.

import (
	"maps"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// Serial numbers by model. An A1 has the port 6000 camera.
const (
	serial    = bambutest.DefaultSerial // of a P2S
	a1Serial  = "03900A000000001"
	a2lSerial = "26A00A000000001"
	h2dSerial = "09400A000000001"
	p3cSerial = "33100A000000001"
)

// with returns a copy of a status with other fields.
func with(status map[string]any, fields map[string]any) map[string]any {
	out := maps.Clone(status)
	maps.Copy(out, fields)

	return out
}

func field(v any, key string) map[string]any {
	m, _ := v.(map[string]any)
	out, _ := m[key].(map[string]any)

	return out
}

func device(s map[string]any, key string) map[string]any { return field(s["device"], key) }

// hotend returns the entry of a nozzle id in a status.
func hotend(s map[string]any, id int) map[string]any {
	info, _ := device(s, "nozzle")["info"].([]any)
	for _, v := range info {
		if n, ok := v.(map[string]any); ok && n["id"] == id {
			return n
		}
	}

	return nil
}

// amsUnit returns the i-th AMS unit of a status.
func amsUnit(s map[string]any, i int) map[string]any {
	units, _ := field(s, "ams")["ams"].([]any)
	u, _ := units[i].(map[string]any)

	return u
}

// trayNow sets ams.tray_now and the snow of each extruder in order; a negative
// one leaves that extruder without.
func trayNow(status map[string]any, number string, snow ...int) map[string]any {
	status["ams"].(map[string]any)["tray_now"] = number

	for i, now := range snow {
		extruder := status["device"].(map[string]any)["extruder"].(map[string]any)

		info := extruder["info"].([]any)[i].(map[string]any)
		if now < 0 {
			delete(info, "snow")
		} else {
			info["snow"] = now
		}
	}

	return status
}

// tagless is the slot of the P2S status whose spool has no RFID tag.
var tagless = bambu.NewSlot(0, 1)

// p2sWith returns the status of [bambutest.EveryFeature] with fields replaced; a
// nil value removes one. The tests give it the serial number of a P2S.
func p2sWith(fields map[string]any) map[string]any {
	status := with(bambutest.EveryFeature(), fields)
	maps.DeleteFunc(status, func(_ string, v any) bool { return v == nil })

	return status
}

// unitStatus returns a P2S whose AMS unit has these fields.
func unitStatus(fields map[string]any) map[string]any {
	status := bambutest.P2SStatus()
	maps.Copy(amsUnit(status, 0), fields)

	return status
}

// inMode is a ready printer whose report says what it is set up to do.
func inMode(mode int) map[string]any {
	return p2sWith(map[string]any{"device": map[string]any{"type": mode}})
}

// pausedAt is a paused printer with filament from the numbered tray.
func pausedAt(number string) map[string]any {
	ams := maps.Clone(bambutest.EveryFeature()["ams"].(map[string]any))
	ams["tray_now"] = number

	return with(bambutest.EveryFeature(), map[string]any{"gcode_state": "PAUSE", "ams": ams})
}

const pausedCode = 0x05008072

// pausedWith is a printer that paused with the error pausedCode.
func pausedWith(fields map[string]any) map[string]any {
	status := p2sWith(map[string]any{"gcode_state": "PAUSE", "print_error": pausedCode})
	maps.Copy(status, fields)

	return status
}

// ductStatus is a P2S with its aux fan, which its air duct lists, at percent.
func ductStatus(percent int) map[string]any {
	status := bambutest.P2SStatus()
	status["device"] = bambutest.WithFan(field(status, "device"), int(bambu.FanAux), percent)

	return status
}

// legacyStatus is an idle printer of the older AMS commands: no cfg, fun2, aux
// or stat, and flag3 bit 9 unset.
func legacyStatus(fields map[string]any) map[string]any {
	status := with(bambutest.DefaultStatus(), map[string]any{"vt_tray": map[string]any{"id": "254", "tray_type": "PLA"}})

	return with(status, fields)
}

// amsStatus is a printer with one nozzle that prints from an AMS.
func amsStatus() map[string]any {
	s := bambutest.DefaultStatus()
	s["gcode_state"], s["subtask_name"] = "RUNNING", "benchy"
	s["mc_percent"], s["mc_remaining_time"] = 37, 75
	s["ams"] = map[string]any{
		"tray_now": "1", "ams_exist_bits": "1", "tray_exist_bits": "3",
		"ams": []any{map[string]any{
			"id": "0",
			"tray": []any{
				map[string]any{"id": "0", "tray_type": "PLA", "tray_color": "FF0000FF", "remain": 80},
				map[string]any{"id": "1", "tray_type": "PETG", "tray_color": "00FF00FF", "remain": -1},
				map[string]any{"id": "2"},
				map[string]any{"id": "3"},
			},
		}},
	}
	s["vt_tray"] = map[string]any{"id": "254", "tray_type": "TPU", "tray_color": "000000FF"}

	return s
}

func twoExtruderStatus() map[string]any {
	s := bambutest.DefaultStatus()
	// The single-nozzle fields are still there but must not win.
	s["nozzle_temper"] = 1.0
	s["cfg"], s["aux"], s["stat"] = "0", "0", "0"
	s["vir_slot"] = []any{map[string]any{"id": "255", "tray_type": "PLA"}, map[string]any{"id": "254"}}
	s["ams"] = map[string]any{"ams": []any{
		map[string]any{"id": "0", "info": "1103", "tray": []any{map[string]any{"id": "0", "tray_type": "PLA"}}},
		map[string]any{"id": "128", "info": "1004", "tray": []any{map[string]any{"id": "0", "tray_type": "PA-CF"}}},
	}}
	s["device"] = map[string]any{
		"bed_temp": 100<<16 | 99,
		"ctc":      map[string]any{"info": map[string]any{"temp": 60<<16 | 42}},
		"extruder": map[string]any{
			// Two extruders, the second one active.
			"state": 1<<4 | 2,
			"info": []any{
				map[string]any{"id": 0, "temp": 220<<16 | 219, "hnow": 0, "snow": 0<<8 | 0},
				map[string]any{"id": 1, "temp": 260<<16 | 150, "hnow": 1, "snow": 128<<8 | 0},
			},
		},
		"nozzle": map[string]any{"info": []any{
			// A type that names the diameter too.
			map[string]any{"id": 0, "type": "HS01-0.4"},
			map[string]any{"id": 1, "diameter": "0.6", "type": "HH05"},
		}},
		"airduct": map[string]any{"parts": []any{map[string]any{"id": 3 << 4, "state": 10}}},
	}

	return s
}

// The info of an AMS unit behind a filament switcher: no extruder of its own,
// and the input it is on in bits 24 to 27.
const (
	onInputA  = "01000e03"
	onNoInput = "0f000e03"
)

// switcherStatus is an idle X2D with a filament switcher whose AMS units have
// the given info.
func switcherStatus(infos ...string) map[string]any {
	units := make([]any, 0, len(infos))
	for i, info := range infos {
		units = append(units, map[string]any{
			"id": i, "info": info, "tray": []any{map[string]any{"id": "0", "tray_type": "PLA"}},
		})
	}

	s := twoExtruderStatus()
	// Bit 29 says that a switcher is installed.
	s["aux"] = bambutest.Bits(29)
	s["ams"] = map[string]any{"ams": units, "tray_exist_bits": "11"}

	return s
}

var feederSlot = bambu.NewSlot(32, 2)

const nothingFed = 65535

// h3cFed is an idle H3C whose extruder is fed from snow.
func h3cFed(snow int, fields map[string]any) map[string]any {
	s := bambutest.H3CStatus()
	s["cfg"], s["aux"], s["stat"] = "0", "0", "0"
	s["device"].(map[string]any)["extruder"] = map[string]any{
		"state": 1, "info": []any{map[string]any{"id": 0, "temp": 25, "snow": snow}},
	}
	maps.Copy(s, fields)

	return s
}

// p3cStatus is an idle P3C shaped after the reports its owners published: the
// built-in unit is 33 with seven slots, whose bits 37 to 43 of tray_exist_bits
// are all set, and slot k feeds the hotend of rack position k+1. A hotend says in
// snow whose filament it holds: the one on the print head that of slot 0, the one
// of position 2 none. The values are made up.
func p3cStatus() map[string]any {
	slot := func(id string) map[string]any { return map[string]any{"id": id, "tray_type": "PLA"} }
	hotend := func(address, snow int) map[string]any {
		return map[string]any{
			"id": 16 + address, "type": "HS01", "diameter": 0.4, "stat": 0, "wear": 0.0, "fila_id": "",
			"color_m": "00000000", "addr_id": address, "snow": snow,
		}
	}
	head := hotend(0, 33<<8)
	head["id"] = 0

	s := bambutest.DefaultStatus()
	s["fun"], s["cfg"], s["aux"], s["stat"] = "1000000000000000", "0", "0", "0"
	s["ams"] = map[string]any{
		"ams_exist_bits": "4000", "tray_exist_bits": "fe000000000", "tray_now": "0",
		"ams": []any{map[string]any{"id": "33", "info": "140001007", "tray": []any{slot("0"), slot("1")}}},
	}
	s["vir_slot"] = []any{
		slot("249"), slot("250"), slot("251"), slot("252"), slot("253"), slot("254"), slot("255"),
	}
	s["device"] = map[string]any{
		"holder": map[string]any{"info": 1, "info2": 0xFE5, "stat": 0},
		"nozzle": map[string]any{
			"exist": 1<<0 | 1<<17, "state": 0,
			"info": []any{head, hotend(1, 254<<8|0xFF)},
		},
		"extruder": map[string]any{"state": 1, "info": []any{map[string]any{"id": 0, "temp": 25, "snow": 33 << 8}}},
	}

	return s
}

// liteSlot is the second slot of the AMS lite of an A2L.
var liteSlot = bambu.NewSlot(16, 1)

// a2lLite is an idle A2L, in the shape of a report, whose AMS lite holds a spool
// without a tag in its second slot. fed is the snow of its extruder.
func a2lLite(fed int, fields map[string]any) map[string]any {
	return with(p2sWith(map[string]any{
		"device": map[string]any{
			"extruder": map[string]any{"state": 1, "info": []any{map[string]any{"id": 0, "temp": 22, "snow": fed}}},
		},
		"ams": map[string]any{
			// Bits 12 and 25: the unit and its second tray.
			"ams_exist_bits": "1000", "tray_exist_bits": "2000000", "tray_now": "255",
			"ams": []any{map[string]any{
				"id": "16", "info": "30001005",
				"tray": []any{
					map[string]any{"id": "0", "tray_type": "PLA"},
					map[string]any{"id": "1", "tray_type": "PLA", "tray_color": "FFFFFFFF"},
				},
			}},
		},
	}), fields)
}

// mixedLite is a printer with a mixed AMS lite, whose id is not in the 0 to 3 of
// the others.
func mixedLite(trayNow string) map[string]any {
	return with(bambutest.DefaultStatus(), map[string]any{"ams": map[string]any{
		"ams_exist_bits": "1000", "tray_now": trayNow,
		"ams": []any{map[string]any{
			// Type 5 is a mixed AMS lite.
			"id": "16", "info": "5",
			"tray": []any{map[string]any{"id": "0", "tray_type": "PLA"}, map[string]any{"id": "1", "tray_type": "PLA"}},
		}},
	}})
}
