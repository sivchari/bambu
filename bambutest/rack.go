package bambutest

// Printers with a nozzle rack. The reports are shaped like the ones published
// for an H2C and an H3C; no test value was captured by this project.

// Serial numbers of rack printers.
const (
	H2CSerial = "31B00A000000001"
	H3CSerial = "32X00A000000001"
)

// Values of the reports.
const (
	// fun bit 60: the printer has a nozzle rack.
	rackFun = "1000000000000000"
	// holder.info2 of a direct rack: calibrated, type A, nine places calibrated
	// for docking.
	directRack = 0x3FE3
	noTarget   = 255
)

// hotend returns an entry of device.nozzle.info. code is a type such as
// "HS01": S standard or H high flow, then the material.
func hotend(id int, code string, diameter float64) map[string]any {
	return map[string]any{
		"id": id, "type": code, "diameter": diameter, "stat": 0, "wear": 0.0, "fila_id": "", "color_m": "00000000",
	}
}

// H2CStatus returns the status of an idle H2C. AMS A feeds the right nozzle,
// which the rack serves, and AMS B the left one. The hotend on the print head
// (0.4 mm) belongs to rack position 2, the left one is 0.4 mm, and the rack
// holds a 0.4 mm high flow hotend in position 1, a 0.2 mm one in position 3 and
// a 0.4 mm one in position 4.
func H2CStatus() map[string]any {
	s := DefaultStatus()
	s["fun"] = rackFun
	s["fun2"] = "E"
	s["ams"] = map[string]any{
		"ams_exist_bits": "3", "tray_exist_bits": "13", "tray_now": "255",
		"ams": []any{
			unit("0", "1003", tray("0", "PLA", "GFA00", "FFFFFFFF"), tray("1", "PLA", "GFA00", "000000FF")),
			unit("1", "1103", tray("0", "PLA", "GFA01", "FF0000FF")),
		},
	}
	s["vir_slot"] = []any{tray("255", "PLA", "GFL99", "00FF00FF"), tray("254", "", "", "00000000")}

	head := hotend(0, "HS01", 0.4)
	head["fila_id"], head["color_m"] = "GFA00", "688197FF"

	s["device"] = map[string]any{
		"type":   1,
		"holder": map[string]any{"info": 1, "job": 0, "pos": 3, "stat": 0},
		"nozzle": map[string]any{
			"exist": mask(0, 1, 16, 18, 19), "state": 0, "src_id": 17, "tar_id": 17,
			"info": []any{
				head, hotend(1, "HS01", 0.4), hotend(16, "HH01", 0.4), hotend(18, "HS00", 0.2), hotend(19, "HS01", 0.4),
			},
		},
		"extruder": map[string]any{"state": 2, "info": []any{
			map[string]any{"id": 0, "temp": 30, "snow": 65535},
			map[string]any{"id": 1, "temp": 29, "snow": 65535},
		}},
	}

	return s
}

// H3CStatus returns the status of an idle H3C. Slot k of its built-in unit 32
// and the external holder 255-k feed the hotend of rack position k+1; AMS A is
// bound to the hotend of position 3. Positions 1 to 4 hold hotends: 0.4 mm
// standard, 0.4 mm standard, 0.4 mm high flow and one whose data the printer
// has not confirmed.
func H3CStatus() map[string]any {
	s := DefaultStatus()
	s["fun"] = rackFun
	s["ams"] = map[string]any{
		// Bit 0 is AMS A, bit 13 the built-in unit. Of the trays, bit 0 is that of
		// AMS A, bits 28 to 31 those of the built-in unit.
		"ams_exist_bits": "2001", "tray_exist_bits": "f0000001", "tray_now": "255",
		"ams": []any{
			unit("0", "0003", tray("0", "PETG", "GFG00", "0000FFFF")),
			unit("32", "0006",
				tray("0", "PLA", "GFA00", "000000FF"), tray("1", "PLA", "GFA00", "FFFFFFFF"),
				tray("2", "PLA", "GFA00", "FF0000FF"), tray("3", "PLA", "GFA00", "00FF00FF")),
		},
	}

	var holders []any
	for _, id := range []string{"247", "248", "249", "250", "251", "252", "253", "254", "255"} {
		holders = append(holders, tray(id, "PLA", "GFL99", "808080FF"))
	}

	s["vir_slot"] = holders

	hotend := func(address int, code string) map[string]any {
		h := hotend(16+address, code, 0.4)
		h["addr_id"] = address

		return h
	}
	bound := hotend(2, "HH01")
	bound["bind_ams"] = []any{0}
	unconfirmed := hotend(3, "HS01")
	unconfirmed["stat"] = 1

	s["device"] = map[string]any{
		"type":   1,
		"holder": map[string]any{"info": 1, "info2": directRack, "job": 0, "pos": 2, "stat": 0},
		"nozzle": map[string]any{
			"exist": mask(16, 17, 18, 19), "hc": 511, "state": 0, "src_id": noTarget, "tar_id": noTarget,
			"info": []any{hotend(0, "HS01"), hotend(1, "HS01"), bound, unconfirmed},
		},
		"extruder": map[string]any{"state": 0, "info": []any{map[string]any{"id": 0, "temp": 25, "snow": 65535}}},
	}

	return s
}

// MappingReply returns the printer's answer to get_auto_nozzle_mapping: the
// nozzle id of each project filament, -1 for one without.
func MappingReply(c Command, mapping ...int) Report {
	return Ack(c, "success", map[string]any{"mapping": mapping, "errno": 0})
}

// SetNozzleMapping sets what get_auto_nozzle_mapping is answered with. Until it
// is called, or with nothing, the printer answers that it failed.
func (p *Printer) SetNozzleMapping(mapping ...int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.mqtt.nozzleMapping = mapping
}

func unit(id, info string, trays ...any) map[string]any {
	return map[string]any{"id": id, "info": info, "humidity": "4", "tray": trays}
}

func tray(id, material, filament, colour string) map[string]any {
	return map[string]any{"id": id, "tray_type": material, "tray_info_idx": filament, "tray_color": colour}
}

func mask(ids ...int) int {
	n := 0
	for _, id := range ids {
		n |= 1 << id
	}

	return n
}
