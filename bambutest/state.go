package bambutest

import (
	"maps"
	"strconv"
	"strings"
)

// Bits returns a packed status field with the given bits set, as the printer
// writes cfg, fun, fun2, aux and stat. Bits above 63 are not supported.
func Bits(n ...int) string {
	var v uint64
	for _, b := range n {
		v |= 1 << b
	}

	return strings.ToUpper(strconv.FormatUint(v, 16))
}

// P2SStatus returns the status of an idle P2S with an AMS 2 Pro and Developer
// Mode on. Tray 0 holds a spool with an RFID tag, tray 2 is empty.
//
// The fields, their types and the packed bits are those a P2S with firmware
// 01.02.00.00 reported; every value that identifies a printer, a spool or a job
// is made up, as are the loaded spools, the temperatures and the air duct mode.
// That printer reports no flag3, no vt_tray and no chamber_temper.
func P2SStatus() map[string]any {
	status := DefaultStatus()
	delete(status, "chamber_temper")
	maps.Copy(status, map[string]any{
		"nozzle_type":     "HS01",
		"nozzle_diameter": "0.4",
		// Recording, 1080p, auto recovery, filament backup, door warning, prompt
		// sound off and the calibrations of the printer.
		"cfg": "4C12017DA19",
		"fun": "64039FD193FF9CB3",
		// Among others purification, drying and foreign object detection.
		"fun2": "3973",
		// Bits 12-13: the storage is normal.
		"aux":       "2801004",
		"stat":      "40258000",
		"home_flag": -1067100784,

		"cooling_fan_speed": "0", "big_fan1_speed": "0", "big_fan2_speed": "0", "heatbreak_fan_speed": "0",
		"fan_gear": 0,
		"spd_lvl":  2,
		"job_attr": 2,
		"lights_report": []any{
			map[string]any{"node": "chamber_light", "mode": "off"},
			map[string]any{"node": "work_light", "mode": "flashing"},
		},
		"xcam": map[string]any{
			"allow_skip_parts": false, "buildplate_marker_detector": true, "cfg": 8089015,
			"first_layer_inspector": true, "halt_print_sensitivity": "medium", "print_halt": true,
			"printing_monitor": true, "spaghetti_detector": true,
		},
		"ipcam": map[string]any{
			"rtsp_url": "rtsps://192.0.2.1:322/streaming/live/1", "ipcam_dev": "1", "ipcam_record": "enable",
			"timelapse": "disable", "resolution": "1080p",
		},
		"cali_version": 0,
		"job_id":       "0",
		"subtask_id":   "0",
		"ams": map[string]any{
			"ams_exist_bits": "1", "tray_exist_bits": "b", "tray_is_bbl_bits": "1", "tray_read_done_bits": "b",
			"tray_reading_bits": "0", "tray_now": "255", "tray_pre": "255", "tray_tar": "255",
			"version": 7, "insert_flag": true, "power_on_flag": false,
			"ams": []any{map[string]any{
				// Type 3 is an AMS 2 Pro, feeding extruder 0.
				"id": "0", "info": "10001003", "humidity": "4", "humidity_raw": "21", "temp": "24.5", "dry_time": 0,
				"dry_setting":   map[string]any{"dry_filament": "", "dry_temperature": -1, "dry_duration": -1},
				"dry_sf_reason": []any{},
				"tray": []any{
					SlotStatus(0, "PLA", "GFA00", "F95959FF", "8C1D2E3F00000100"),
					SlotStatus(1, "PETG", "GFG99", "0A2CA5FF", "0000000000000000"),
					map[string]any{"id": "2"},
					SlotStatus(3, "PLA", "GFA01", "000000FF", ""),
				},
			}},
		},
		// The one external spool, with no filament set.
		"vir_slot": []any{map[string]any{
			"id": "255", "tray_type": "", "tray_info_idx": "", "tray_color": "FFFFFF00", "cols": []any{"FFFFFF00"},
			"ctype": 2, "cali_idx": -1, "remain": 0, "tray_weight": "0", "total_len": 330000,
			"nozzle_temp_min": "0", "nozzle_temp_max": "0", "tag_uid": "0000000000000000",
		}},
		"device": map[string]any{
			"airduct": map[string]any{
				"modeCur": 0, "modeFunc": 1, "modeVisable": 7, "subMode": -1, "subFunc": 0, "subVisable": 0,
				"version": 1,
				// Cooling and heating, the only two modes. Both control the
				// chamber fan; 160 is in no list of parts.
				"modeList": []any{
					airDuctMode(0, []any{1 << 4, 2 << 4, 10 << 4, 3 << 4}, []any{}),
					airDuctMode(1, []any{1 << 4, 2 << 4, 3 << 4}, []any{10 << 4}),
				},
				// The part and aux fans. No chamber fan is listed, so none can
				// be set.
				"parts": []any{
					map[string]any{"id": 1 << 4, "state": 0, "range": 100 << 16, "func": 0, "tar_state": 0},
					map[string]any{"id": 2 << 4, "state": 0, "range": 100 << 16, "func": 8, "tar_state": 0},
				},
			},
			"bed":  map[string]any{"info": map[string]any{"temp": 24}, "state": 0},
			"ctc":  map[string]any{"info": map[string]any{"temp": 23}, "state": 0},
			"type": 1, "holder": nil,
			"extruder": map[string]any{
				"state": 1,
				"info": []any{map[string]any{
					"id": 0, "temp": 25, "info": 1032, "hnow": 0, "hpre": 0, "htar": 0,
					"snow": 65535, "spre": 65535, "star": 255, "stat": 0,
				}},
			},
			"nozzle": map[string]any{
				"exist": 1, "state": 0, "src_id": 0, "tar_id": 0,
				"info": []any{map[string]any{"id": 0, "diameter": 0.4, "type": "HS01", "stat": 0, "wear": 0}},
			},
			"cam": map[string]any{
				"tl_internal_free_kb": 500000, "tl_internal_total_kb": 1000000,
				"tl_external_free_kb": 2000000, "tl_external_total_kb": 4000000,
			},
		},
	})

	return status
}

// EveryFeature returns the status of an idle printer that offers every setting
// and feature this module knows, so that each can be tried. No printer reports
// this: the P2S of [P2SStatus] lacks many of them. It has an exhaust air duct
// mode, allows slot changes during a print, stores flow dynamics profiles and
// reports in the shape other printers use: tray_now without a report of each
// extruder, vt_tray and flag3.
func EveryFeature() map[string]any {
	status := DefaultStatus()
	maps.Copy(status, map[string]any{
		// Recording, 1080p, standard speed, auto recovery, filament backup, door
		// warning, prompt sound, tangle detection and automatic blob detection.
		"cfg": Bits(3, 4, 9, 16, 18, 20, 22, 23, 44),
		// Prompt sound, tangle, motor noise, door check, nozzle blob, internal
		// timelapse, the camera detectors, cooling filter and object skipping.
		"fun": Bits(8, 9, 10, 12, 13, 28, 42, 43, 44, 45, 46, 49),
		// Internal storage, plate alignment, purification, drying, foreign object
		// and displacement checks, smart blob detection, colour lists, door
		// slow-down and air printing detection at the extruder.
		"fun2": Bits(0, 2, 4, 5, 13, 14, 15, 17, 23, 27, 32),
		// Bits 12-13: the storage is normal.
		"aux":  Bits(12),
		"stat": "0",
		// The chamber fan, which the air duct does not list.
		"big_fan2_speed": "0",
		"flag3":          1 << 3,
		"xcam": map[string]any{
			// The four detectors on, the first at medium sensitivity, and plate
			// alignment.
			"cfg":                        1<<7 | 1<<8 | 1<<10 | 1<<13 | 1<<16 | 1<<20,
			"buildplate_marker_detector": true,
		},
		"ipcam": map[string]any{
			"rtsp_url": "rtsps://192.0.2.1:322/streaming/live/1", "ipcam_record": "enable", "timelapse": "disable",
			"resolution": "1080p",
		},
		"cali_version":    1,
		"job_id":          "4711",
		"subtask_id":      "0",
		"nozzle_diameter": "0.4",
		"ams": map[string]any{
			"ams_exist_bits": "1", "tray_exist_bits": "b", "tray_now": "255",
			"ams": []any{map[string]any{
				// Type 3 is an AMS 2 Pro, feeding extruder 0.
				"id": "0", "info": "3", "humidity": "4", "humidity_raw": "21", "temp": "24.5", "dry_time": 0,
				"dry_setting":   map[string]any{"dry_filament": "", "dry_temperature": -1, "dry_duration": -1},
				"dry_sf_reason": []any{},
				"tray": []any{
					withK(SlotStatus(0, "PLA", "GFA00", "F95959FF", "8C1D2E3F00000100")),
					withK(SlotStatus(1, "PETG", "GFG99", "0A2CA5FF", "0000000000000000")),
					map[string]any{"id": "2"},
					withK(SlotStatus(3, "PLA", "GFA01", "000000FF", "")),
				},
			}},
		},
		"vt_tray": map[string]any{"id": "254", "tray_type": "", "tag_uid": "0000000000000000"},
		"device": map[string]any{
			"airduct": map[string]any{
				"modeCur": 0, "subMode": 0,
				// Cooling, heating and exhaust.
				"modeList": []any{
					airDuctMode(0, []any{1 << 4, 2 << 4, 3 << 4}, []any{}),
					airDuctMode(1, []any{1 << 4, 2 << 4, 3 << 4}, []any{}),
					airDuctMode(2, []any{3 << 4}, []any{}),
				},
				"parts": []any{
					map[string]any{"id": 1 << 4, "state": 0, "range": 100 << 16, "func": 0},
					map[string]any{"id": 2 << 4, "state": 0, "range": 100 << 16, "func": 0},
				},
			},
			"cam": map[string]any{
				"tl_internal_free_kb": 500000, "tl_internal_total_kb": 1000000,
				"tl_external_free_kb": 2000000, "tl_external_total_kb": 4000000,
			},
		},
	})

	return status
}

// withK adds the pressure advance value that printers without stored flow
// dynamics profiles report for a tray.
func withK(tray map[string]any) map[string]any {
	tray["k"] = 0.02

	return tray
}

// airDuctMode returns the report of an air duct mode. A part id is the fan
// number, 1 part, 2 aux and 3 chamber, above four bits of part type.
func airDuctMode(id int, ctrl, off []any) map[string]any {
	return map[string]any{"modeId": id, "ctrl": ctrl, "off": off}
}

// SlotStatus returns the report of a loaded AMS tray. A tag of a real spool is
// sixteen hexadecimal digits that are not all zero. An AMS 2 Pro reports no k.
func SlotStatus(id int, material, filamentID, colour, tag string) map[string]any {
	return map[string]any{
		"id": strconv.Itoa(id), "tray_type": material, "tray_info_idx": filamentID, "tray_color": colour,
		"tray_sub_brands": material + " Basic", "drying_temp": "55", "drying_time": "8",
		"cols": []any{colour}, "ctype": 2, "state": 11, "tray_weight": "1000", "total_len": 330000,
		"nozzle_temp_min": "190", "nozzle_temp_max": "240", "remain": 80, "tag_uid": tag, "cali_idx": -1,
	}
}
