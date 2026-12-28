package bambu

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Setting names a printer setting that [Client.SetSetting] changes. Its values
// are strings; [Status.Settings] lists those a printer accepts.
type Setting string

// Settings. Switches take "on" and "off". The detectors that have a sensitivity
// take "off", "low", "medium" and "high".
//
// Timelapse is not one: it is chosen for each print, with [PrintJob.Timelapse],
// and a P2S refuses ipcam_timelapse.
const (
	SettingAutoRecovery            Setting = "auto_recovery"
	SettingPromptSound             Setting = "prompt_sound"
	SettingFilamentTangleDetection Setting = "filament_tangle_detection"
	// SettingNozzleBlobDetection also takes "auto" on some printers.
	SettingNozzleBlobDetection Setting = "nozzle_blob_detection"
	// SettingAirPrintingDetection is the camera's detector, the two after it
	// watch the extruder and the AMS.
	SettingAirPrintingDetection         Setting = "air_printing_detection"
	SettingExtruderAirPrintingDetection Setting = "extruder_air_printing_detection"
	SettingAMSAirPrintingDetection      Setting = "ams_air_printing_detection"
	// SettingAIMonitoring is the single detector of older printers; it also
	// takes "never_halt".
	SettingAIMonitoring           Setting = "ai_monitoring"
	SettingSpaghettiDetection     Setting = "spaghetti_detection"
	SettingPurgePileupDetection   Setting = "purge_pileup_detection"
	SettingNozzleClumpDetection   Setting = "nozzle_clump_detection"
	SettingFirstLayerInspection   Setting = "first_layer_inspection"
	SettingBuildPlateDetection    Setting = "build_plate_detection"
	SettingBuildPlateAlignment    Setting = "build_plate_alignment_detection"
	SettingForeignObjectDetection Setting = "foreign_object_detection"
	SettingDisplacementDetection  Setting = "displacement_detection"
	SettingIdleHeatingProtection  Setting = "idle_heating_protection"
	SettingFilamentBackup         Setting = "filament_backup"
	SettingCameraRecording        Setting = "camera_recording"
	SettingCameraResolution       Setting = "camera_resolution"
	// SettingDoorCheck takes "off", "notify", "pause" and on some printers
	// "slow_down".
	SettingDoorCheck Setting = "door_check"
	// SettingPurifyAir takes "off" and "on", or "off", "inside" and "outside" on
	// printers with an exhaust fan.
	SettingPurifyAir Setting = "purify_air_after_print"
	// SettingAirDuct takes "cooling", "heating" and "full_cooling". It can be
	// changed only while the printer says that no job is in progress.
	SettingAirDuct Setting = "air_duct_mode"
	// SettingAirDuctFilter filters the air while the air duct is cooling.
	SettingAirDuctFilter Setting = "air_duct_filter"
)

// SettingState is one setting as the printer reports it.
type SettingState struct {
	// Value is the current value, empty when the printer has not reported it.
	Value string
	// Choices are the values SetSetting accepts; none while the printer does not
	// let the setting be changed.
	Choices []string
}

const (
	valueOff = "off"
	valueOn  = "on"
)

var (
	switchChoices   = []string{valueOff, valueOn}
	levelChoices    = []string{valueOff, "low", "medium", "high"}
	monitorChoices  = []string{valueOff, "never_halt", "low", "medium", "high"}
	blobChoices     = []string{valueOff, valueOn, "auto"}
	doorChoices     = []string{valueOff, "notify", "pause", "slow_down"}
	exhaustChoices  = []string{valueOff, "inside", "outside"}
	airDuctModes    = []string{"cooling", "heating", "exhaust", "full_cooling"}
	airDuctExhaust  = 2
	airDuctCooling  = 0
	detectorModules = map[Setting]string{
		SettingAIMonitoring:           "printing_monitor",
		SettingSpaghettiDetection:     "spaghetti_detector",
		SettingPurgePileupDetection:   "pileup_detector",
		SettingNozzleClumpDetection:   "clump_detector",
		SettingAirPrintingDetection:   "airprint_detector",
		SettingFirstLayerInspection:   "first_layer_inspector",
		SettingBuildPlateDetection:    "buildplate_marker_detector",
		SettingBuildPlateAlignment:    "plate_offset_switch",
		SettingForeignObjectDetection: "fod_check",
		SettingDisplacementDetection:  "model_movement_check",
	}
	// printOptions are the settings print_option switches with a boolean.
	printOptions = map[Setting]string{
		SettingPromptSound:                  "sound_enable",
		SettingFilamentTangleDetection:      "filament_tangle_detect",
		SettingExtruderAirPrintingDetection: "air_printing_detection",
		SettingAMSAirPrintingDetection:      "air_print_detect",
		SettingFilamentBackup:               "auto_switch_filament",
	}
)

// pick returns the name at i, or nothing.
func pick[T ~string](names []T, i uint64) T {
	if i >= uint64(len(names)) {
		return ""
	}

	return names[i]
}

func switchValue(on bool) string {
	if on {
		return valueOn
	}

	return valueOff
}

// settingsReport is the fields of a status that describe settings.
type settingsReport struct {
	packed
	xcam, ipcam, duct object
	out               map[Setting]SettingState
}

func (r *settingsReport) add(s Setting, value string, choices []string) {
	r.out[s] = SettingState{Value: value, Choices: slices.Clone(choices)}
}

// state reads a switch from cfg, else from home_flag; -1 means a field does not
// carry it.
func (r *settingsReport) state(cfgBit, homeBit int) string {
	switch {
	case r.cfgOK && cfgBit >= 0:
		return switchValue(set(r.cfg, cfgBit))
	case r.homeOK && homeBit >= 0:
		return switchValue(set(r.home, homeBit))
	default:
		return ""
	}
}

// reported is state for a setting that is only known to exist when its value is.
func (r *settingsReport) reported(s Setting, cfgBit, homeBit int) {
	if v := r.state(cfgBit, homeBit); v != "" {
		r.add(s, v, switchChoices)
	}
}

func (r *settingsReport) switches(m traits) {
	r.reported(SettingAutoRecovery, cfgAutoRecovery, homeAutoRecovery)

	homeSays := func(bit int) bool { return r.homeOK && set(r.home, bit) }

	if set(r.fun, funPromptSound) || homeSays(homeHasPromptSound) || m.promptSound {
		r.add(SettingPromptSound, r.state(cfgPromptSound, homePromptSound), switchChoices)
	}

	if set(r.fun, funTangleDetection) || homeSays(homeHasTangle) {
		r.add(SettingFilamentTangleDetection, r.state(cfgTangleDetection, homeTangleDetection), switchChoices)
	}

	switch {
	case set(r.fun2, fun2BlobChoice):
		var v string
		if r.cfgOK {
			v = pick(blobChoices, r.cfg>>cfgBlobChoice&3)
		}

		r.add(SettingNozzleBlobDetection, v, blobChoices)
	case set(r.fun, funBlobDetection) || homeSays(homeHasBlobDetection):
		r.add(SettingNozzleBlobDetection, r.state(cfgBlobDetection, homeBlobDetection), switchChoices)
	}

	if set(r.fun2, fun2ExtruderAirPrinting) {
		r.add(SettingExtruderAirPrintingDetection, r.state(cfgExtruderAirPrinting, -1), switchChoices)
	}

	if homeSays(homeHasAMSAirPrinting) {
		r.add(SettingAMSAirPrintingDetection, switchValue(set(r.home, homeAMSAirPrinting)), switchChoices)
	}

	if set(r.fun, funIdleHeating) && r.cfgOK {
		// 2 means the printer does not offer it at the moment.
		switch v := r.cfg >> cfgIdleHeating & 3; v {
		case 2:
			r.add(SettingIdleHeatingProtection, "", nil)
		default:
			r.add(SettingIdleHeatingProtection, switchValue(v != 0), switchChoices)
		}
	}
}

func (r *settingsReport) safety() {
	if set(r.fun, funDoor) && r.cfgOK {
		choices := doorChoices[:3]
		if set(r.fun2, fun2DoorSlowDown) {
			choices = doorChoices
		}

		r.add(SettingDoorCheck, pick(doorChoices, r.cfg>>cfgDoorCheck&3), choices)
	}

	if set(r.fun2, fun2PurifyAir) && r.cfgOK {
		v := r.cfg >> cfgPurifyAir & 3

		// With an exhaust fan in the air duct there is a choice where the air goes.
		exhaustFan := slices.ContainsFunc(list(r.duct["parts"]), func(part any) bool {
			return FanKind((integer(obj(part)["id"])>>airDuctPartFan)&0xFF) == FanChamber
		})

		if exhaustFan {
			r.add(SettingPurifyAir, pick(exhaustChoices, v), exhaustChoices)
		} else {
			r.add(SettingPurifyAir, switchValue(v != 0), switchChoices)
		}
	}
}

// level reads a detector that has a sensitivity from xcam.cfg.
func (r *settingsReport) level(s Setting, funBit, onBit int) {
	if !set(r.fun, funBit) {
		return
	}

	var v string

	if r.xcfgOK {
		v = valueOff
		if set(r.xcfg, onBit) {
			// The two bits above the switch hold the sensitivity.
			if v = pick(levelChoices[1:], r.xcfg>>(onBit+1)&3); v == "" {
				v = valueOn
			}
		}
	}

	r.add(s, v, levelChoices)
}

func (r *settingsReport) bool(key string) string {
	b, ok := r.xcam[key].(bool)
	if !ok {
		return ""
	}

	return switchValue(b)
}

// monitoring reads the single detector that printers without xcam.cfg have.
func (r *settingsReport) monitoring(m traits) {
	if !m.aiMonitor || r.xcam == nil || r.xcam["cfg"] != nil {
		return
	}

	var v string

	on := r.bool("printing_monitor")
	if on == "" {
		on = r.bool("spaghetti_detector")
	}

	switch {
	case r.cfgOK:
		v = valueOff
		if set(r.cfg, cfgMonitoring) {
			v = pick(monitorChoices[1:], r.cfg>>cfgMonitoringLevel&3)
		}
	case on == "":
		return
	case on == valueOn:
		v = valueOn
		if level := str(r.xcam["halt_print_sensitivity"]); slices.Contains(monitorChoices[1:], level) {
			v = level
		}
	default:
		v = valueOff
	}

	r.add(SettingAIMonitoring, v, monitorChoices)
}

func (r *settingsReport) detectors(m traits) {
	r.monitoring(m)
	r.level(SettingSpaghettiDetection, funSpaghetti, xcfgSpaghetti)
	r.level(SettingPurgePileupDetection, funPurgePileup, xcfgPurgePileup)
	r.level(SettingNozzleClumpDetection, funNozzleClump, xcfgNozzleClump)
	r.level(SettingAirPrintingDetection, funAirPrinting, xcfgAirPrinting)

	xc := func(bit int) string {
		if !r.xcfgOK {
			return ""
		}

		return switchValue(set(r.xcfg, bit))
	}

	if set(r.fun2, fun2BuildPlateAlignment) {
		r.add(SettingBuildPlateAlignment, xc(xcfgBuildPlateAlignment), switchChoices)
	}

	if set(r.fun2, fun2ForeignObject) {
		r.add(SettingForeignObjectDetection, xc(xcfgForeignObject), switchChoices)
	}

	if set(r.fun2, fun2Displacement) {
		r.add(SettingDisplacementDetection, xc(xcfgDisplacement), switchChoices)
	}

	if _, ok := r.xcam["buildplate_marker_detector"]; ok || r.xcfgOK {
		r.add(SettingBuildPlateDetection, r.bool("buildplate_marker_detector"), switchChoices)
	}

	if m.firstLayer && r.xcam != nil {
		v := r.state(cfgFirstLayerInspection, -1)
		if v == "" {
			v = r.bool("first_layer_inspector")
		}

		r.add(SettingFirstLayerInspection, v, switchChoices)
	}
}

func (r *settingsReport) camera(m traits) {
	if r.ipcam == nil {
		return
	}

	recording := r.state(cfgRecording, -1)
	if recording == "" {
		switch str(r.ipcam["ipcam_record"]) {
		case "enable":
			recording = valueOn
		case "disable":
			recording = valueOff
		}
	}

	if recording != "" {
		r.add(SettingCameraRecording, recording, switchChoices)
	}

	var choices []string
	for _, v := range list(r.ipcam["resolution_supported"]) {
		choices = append(choices, str(v))
	}

	if len(choices) == 0 {
		choices = m.resolutions
	}

	value := strings.ToLower(str(r.ipcam["resolution"]))
	if r.cfgOK {
		value = []string{"720p", "1080p"}[r.cfg>>cfgHighResolution&1]
	}

	if len(choices) > 0 && value != "" {
		r.add(SettingCameraResolution, value, choices)
	}
}

func (r *settingsReport) airDuct(seriesO bool) {
	if !r.full || r.duct == nil {
		return
	}

	current, ok := number(r.duct["modeCur"])

	var choices []string

	for i, v := range list(r.duct["modeList"]) {
		// Bambu Studio offers only the first two modes of the H2 series.
		if seriesO && i >= 2 {
			break
		}

		id := integer(obj(v)["modeId"])
		if id >= 0 && id < len(airDuctModes) && id != airDuctExhaust {
			choices = append(choices, airDuctModes[id])
		}
	}

	var value string
	if ok && current >= 0 {
		value = pick(airDuctModes, uint64(current))
	}

	r.add(SettingAirDuct, value, choices)

	if set(r.fun, funAirDuctFilter) && ok && int(current) == airDuctCooling {
		r.add(SettingAirDuctFilter, switchValue(integer(r.duct["subMode"]) == 1), switchChoices)
	}
}

func parseSettings(p object, b packed, m Model) map[Setting]SettingState {
	r := &settingsReport{
		packed: b.trusted(), xcam: obj(p["xcam"]), ipcam: obj(p["ipcam"]),
		duct: obj(obj(p["device"])["airduct"]), out: map[Setting]SettingState{},
	}
	t := modelTraits(m)

	r.switches(t)
	r.safety()
	r.detectors(t)
	r.camera(t)
	r.airDuct(t.seriesO)

	if len(list(obj(p["ams"])["ams"])) > 0 {
		r.reported(SettingFilamentBackup, cfgFilamentBackup, homeFilamentBackup)
	}

	if len(r.out) == 0 {
		return nil
	}

	return r.out
}

// SetSetting changes one setting to one of the choices [Status.Settings] lists
// for it. A setting the printer does not report cannot be changed.
func (c *Client) SetSetting(ctx context.Context, setting Setting, value string) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	status := c.latest()
	if !status.Complete {
		return errIncomplete
	}

	state, ok := status.Settings[setting]

	switch {
	case !ok:
		return fmt.Errorf("%w: the printer does not report the setting %q", ErrUnsupported, setting)
	case len(state.Choices) == 0:
		return fmt.Errorf("%w: %s cannot be changed now", ErrState, setting)
	case !slices.Contains(state.Choices, value):
		return fmt.Errorf("%w: %s takes one of %s", ErrInvalidArgument, setting, strings.Join(state.Choices, ", "))
	case setting == SettingAirDuct && status.State.Busy():
		return fmt.Errorf("%w: the air duct mode cannot be changed during a print", ErrState)
	case setting == SettingAirDuct && !status.State.known():
		return errStateUnknown
	}

	section, command, fields := settingCommand(setting, value, state)

	return c.send(ctx, section, command, fields)
}

// settingCommand builds the command that gives a setting a value its state
// allows.
func settingCommand(setting Setting, value string, state SettingState) (section, command string, fields object) {
	on := value != valueOff
	control := "disable"

	if on {
		control = "enable"
	}

	option := func(key string, v any) (string, string, object) { return "print", "print_option", object{key: v} }

	if module, ok := detectorModules[setting]; ok {
		fields = object{"module_name": module, "control": on, "enable": on, "print_halt": true}

		// Switching a detector off keeps the sensitivity it had.
		level := value
		if !on {
			level = state.Value
		}

		if slices.Contains(monitorChoices[1:], level) {
			fields["halt_print_sensitivity"] = level
		}

		return "xcam", "xcam_control_set", fields
	}

	if key, ok := printOptions[setting]; ok {
		return option(key, on)
	}

	switch setting {
	case SettingAutoRecovery:
		return "print", "print_option", object{"auto_recovery": on, "option": slices.Index(switchChoices, value)}
	case SettingNozzleBlobDetection:
		if slices.Contains(state.Choices, "auto") {
			return option("nozzle_blob_detect_v2", slices.Index(blobChoices, value))
		}

		return option("nozzle_blob_detect", on)
	case SettingPurifyAir:
		mode := slices.Index(exhaustChoices, value)
		if mode < 0 {
			mode = slices.Index(switchChoices, value)
		}

		return option("air_purification", mode)
	case SettingIdleHeatingProtection:
		return "print", "set_against_continued_heating_mode", object{"enable": on}
	case SettingDoorCheck:
		return "system", "set_door_stat", object{"config": slices.Index(doorChoices, value)}
	case SettingCameraRecording:
		return "camera", "ipcam_record_set", object{"control": control}
	case SettingCameraResolution:
		return "camera", "ipcam_resolution_set", object{"resolution": value}
	case SettingAirDuct:
		return "print", "set_airduct", object{"modeId": slices.Index(airDuctModes, value), "submode": -1}
	default: // SettingAirDuctFilter
		return "print", "set_airduct", object{"modeId": airDuctCooling, "submode": slices.Index(switchChoices, value)}
	}
}
