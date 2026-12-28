package bambu

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// State is the printer's gcode_state.
type State string

// Known states.
const (
	StateIdle    State = "IDLE"
	StateSlicing State = "SLICING"
	StatePrepare State = "PREPARE"
	StateRunning State = "RUNNING"
	StatePause   State = "PAUSE"
	StateFinish  State = "FINISH"
	StateFailed  State = "FAILED"
)

// Busy reports whether a job is in progress.
func (s State) Busy() bool {
	return s == StateSlicing || s == StatePrepare || s == StateRunning || s == StatePause
}

// MayBeBusy reports whether a job may be in progress: the printer does not say
// that it is at rest. It is also true of a state this package does not know, so
// what protects a print asks this rather than [State.Busy].
func (s State) MayBeBusy() bool { return !s.atRest() }

// atRest reports whether the printer says that no job is in progress. An unknown
// or empty state is not at rest.
func (s State) atRest() bool {
	return s == StateIdle || s == StateFinish || s == StateFailed
}

// known reports whether the printer says what it is doing.
func (s State) known() bool { return s.Busy() || s.atRest() }

// DeveloperMode tells whether the printer accepts unsigned commands.
type DeveloperMode int

// Developer Mode values. Unknown is not the same as on.
const (
	DeveloperModeUnknown DeveloperMode = iota
	DeveloperModeOn
	DeveloperModeOff
)

// String returns "on", "off" or "unknown".
func (d DeveloperMode) String() string {
	switch d {
	case DeveloperModeOn:
		return "on"
	case DeveloperModeOff:
		return "off"
	case DeveloperModeUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// SpeedLevel is one of the four speed profiles; zero means not reported.
type SpeedLevel int

// Speed profiles.
const (
	SpeedSilent SpeedLevel = iota + 1
	SpeedStandard
	SpeedSport
	SpeedLudicrous
)

// String returns "silent", "standard", "sport", "ludicrous" or "unknown".
func (l SpeedLevel) String() string {
	switch l {
	case SpeedSilent:
		return "silent"
	case SpeedStandard:
		return "standard"
	case SpeedSport:
		return "sport"
	case SpeedLudicrous:
		return "ludicrous"
	default:
		return "unknown"
	}
}

// Job is the current or last job.
type Job struct {
	Name string
	File string
}

// Stage is what the printer is doing within a job.
type Stage struct {
	ID int
	// Name is empty for stages this package does not know.
	Name string
}

// HMS is one Health Management System entry.
type HMS struct {
	Attr uint32
	Code uint32
	// ID is the code as Bambu's wiki writes it, XXXX_XXXX_XXXX_XXXX.
	ID string
	// Severity is fatal, serious, common, info or unknown.
	Severity string
	Module   int
}

// PrintError is the error that stopped or paused a job.
type PrintError struct {
	Code uint32
	ID   string
}

// Status is the printer's state as last reported.
type Status struct {
	// Complete reports that a full report was received. Otherwise fields may be
	// zero only for not having been reported, so what decides by them fails with
	// [ErrState]: printing, resuming, answering an error so that the job goes on,
	// skipping objects, heating, turning a fan up, drying, calibrating, loading,
	// unloading, reading tags and changing slots or settings. Pausing, stopping
	// and turning a heater or a fan off need no full report, nor does turning a
	// dryer off once [AMS.CanDry] is true of its AMS unit.
	Complete   bool
	ReceivedAt time.Time

	State State
	Job   Job
	Stage *Stage
	// Right after a start, Progress and Layer can still be those of the job
	// before: a P2S reported its layer for some seconds.
	Progress    int
	Layer       int
	TotalLayers int
	Remaining   time.Duration
	Speed       SpeedLevel

	Nozzles []Nozzle
	Bed     Temperature
	Chamber *Temperature
	Fans    FanSpeeds
	// Light is whether the chamber light, or the second one, is on or flashing,
	// nil when the printer does not report it.
	Light *bool

	AMS []AMS
	// Active is the slot whose filament is in the active extruder, [UnusedSlot]
	// when nothing is in it and nil when the printer does not say. An extruder
	// that says what feeds it is believed; else tray_now is read, which on a
	// printer with two extruders does not say which of them it means.
	Active         *Slot
	ExternalSpools []Tray
	// JobSlots is the source the printer names for each filament of its job, in
	// filament order, [UnusedSlot] where it names none. It is how the printer
	// read the job, not what has been fed; [Nozzle.Slot] is that.
	JobSlots []Slot
	Mode     Mode
	Module   Module

	// HMS holds the printer's internal codes too, so a code can be here with no
	// warning on its screen.
	HMS        []HMS
	PrintError *PrintError

	DeveloperMode DeveloperMode
	Storage       Storage
	// InternalStorage is what the printer offers of the storage built into it.
	InternalStorage InternalStorage
	// LiveView is whether an RTSP camera serves its stream, which is switched on
	// at the printer, nil when the printer does not say.
	LiveView        *bool
	WiFiSignal      string
	SkippedObjects  []int
	FirmwareVersion string
	// Rack is the nozzle rack and its hotends, nil on a printer without one. On a
	// printer that has one by its model or serial number and does not report it,
	// its Kind is RackUnknown.
	Rack *Rack

	// The fields below are left at their zero value when the printer does not
	// report them.

	// DoorOpen is only set on printers that sense their door.
	DoorOpen *bool
	// Settings are the settings the printer reports that it has.
	Settings map[Setting]SettingState
	// SlotsEditableWhilePrinting reports that the filament of an unused slot can
	// be set during a print.
	SlotsEditableWhilePrinting bool
	// Recording reports that the camera is recording now; whether it records
	// prints at all is [SettingCameraRecording].
	Recording      *bool
	TimelapseSpace *TimelapseSpace
	// Calibrations are those the printer can run.
	Calibrations []Calibration
	// CanSkipObjects is what the printer says of skipping objects of a running
	// job, nil when it does not say.
	CanSkipObjects *bool
	// StoresFlowProfiles reports that the printer keeps flow dynamics profiles.
	StoresFlowProfiles bool
	JobID              string
	SubtaskID          string
	// ResumeOnPrinter reports a job that can only be continued on the printer.
	ResumeOnPrinter bool

	// FilamentSwitcher reports an installed switcher that lets an AMS unit on one
	// of its two inputs feed either extruder.
	FilamentSwitcher bool
}

// snapshot is a [Status] with what else the report says that commands are judged
// by. Nothing changes it once it is built.
type snapshot struct {
	Status

	// rack is Status.Rack with what else is known of it, nil when the report
	// shows no rack.
	rack *rackState
	// trayNow is ams.tray_now, the printer's number for the tray it has loaded.
	trayNow *int
	// dryers are what a drying command needs to name a dryer, by AMS id.
	dryers map[int]dryerPart
	// printsInCutMode is set for a model that prints while set to cut.
	printsInCutMode bool
	// multiColorSlots reports that a slot takes a list of colours.
	multiColorSlots bool
	// amsProtocol reports that the printer takes the newer AMS commands, which
	// number the external spools differently.
	amsProtocol bool
	// slotPerExtruder reports that every extruder says what feeds it, if anything.
	slotPerExtruder bool
	// changingFilament and upgrading report work that no filament change may
	// interrupt.
	changingFilament bool
	upgrading        bool
	// obstacle names what else than a job keeps the printer from starting one.
	obstacle string
	// secondLight reports a second chamber light.
	secondLight bool
	// bedTempCommand reports that the printer takes set_bed_temp.
	bedTempCommand bool
	// airDuct reports a printer whose fans are set by set_fan.
	airDuct bool
	// coolingDuct reports an air duct that is set to cool.
	coolingDuct bool
	// unlistedFans are those the parts of the air duct leave out.
	unlistedFans []FanKind
	// heldFans are those the current air duct mode lets nobody set, and ductMode
	// names that mode, empty when it is not one this package knows.
	heldFans []FanKind
	ductMode string
}

// stageNames says what each value of stg_cur stands for, numbered as in Bambu
// Studio (get_stage_string in DeviceManager.cpp).
var stageNames = []string{
	"printing", "leveling the bed", "heating the bed", "compensating for vibration",
	"swapping filament", "paused by an M400 command", "paused because the filament ran out",
	"heating the hotend", "calibrating flow dynamics", "scanning the bed", "checking the first layer",
	"detecting the plate type", "calibrating the lidar", "homing the toolhead", "wiping the nozzle",
	"verifying the hotend temperature", "paused on the user's request",
	"paused because the front cover came off", "calibrating the lidar", "calibrating the flow rate",
	"paused by a nozzle temperature fault", "paused by a bed temperature fault",
	"pulling the filament out", "paused because a motor lost steps", "feeding the filament in",
	"cancelling motor noise", "paused because the AMS disconnected",
	"paused because the heatbreak fan is slow", "paused by a chamber temperature fault",
	"letting the chamber cool", "paused by a command in the G-code",
	"demonstrating motor noise cancellation", "paused because filament clumped on the nozzle",
	"paused by a filament cutter fault", "paused because the first layer is faulty",
	"paused because the nozzle is clogged", "measuring motion accuracy before calibration",
	"calibrating motion accuracy", "measuring motion accuracy after calibration",
	"calibrating the nozzle offsets", "leveling the bed while it is hot",
	"inspecting the quick release lever", "inspecting the door and top cover", "calibrating the laser module",
	"inspecting the platform", "locating the BirdsEye camera", "calibrating the overhead BirdsEye camera",
	"leveling the bed, first pass", "leveling the bed, second pass", "warming the chamber",
	"changing the bed temperature", "drawing calibration lines", "inspecting the material",
	"calibrating the camera for live view", "waiting until the bed is at temperature",
	"checking where the material sits", "calibrating the cutter's offset", "probing the surface",
	"heat soaking before the first layer", "finding the home position of the blade holder",
	"calibrating the camera's offset", "calibrating where the blade holder sits",
	"trying out the hotend swap", "letting the chamber temperature even out",
	"getting the hotend ready", "calibrating where nozzle clumps are detected",
	"cleaning the chamber air", "taking measurements of the rotary attachment",
	"parking the toolhead over the purge chute", "lowering the nozzle temperature",
	"centering the toolhead over the bed", "fitting arcs to the toolpath", "identifying the hotend",
	"verifying the plate's alignment", "searching the bed for foreign objects",
	"searching under the bed for foreign objects", "priming before the print", "getting the AMS ready",
}

// developerMode reads fun, which decides whenever it is there. A printer of the
// P1 or A1 family sends none, and its flag3 can only say that the mode is on.
func developerMode(p object, b packed, m Model) DeveloperMode {
	if p["fun"] != nil {
		switch {
		case !b.funOK:
			return DeveloperModeUnknown
		case set(b.fun, funUnsignedRefused):
			return DeveloperModeOff
		default:
			return DeveloperModeOn
		}
	}

	// Others reported bit 4 of flag3 clear on these printers with Developer Mode
	// on and set with it off, but also one A1 mini with the bit set and, as far
	// as its owner said, the mode on
	// (https://github.com/greghesp/ha-bambulab/issues/1851#issuecomment-7133977718).
	if b.flag3OK && modelTraits(m).devModeInFlag3 && !set(b.flag3, flag3SignatureRequired) {
		return DeveloperModeOn
	}

	return DeveloperModeUnknown
}

func hasNozzleRack(p object) bool {
	device := obj(p["device"])

	holder := obj(device["holder"])
	if holder["info"] != nil || holder["info2"] != nil {
		return true
	}

	for _, n := range list(obj(device["nozzle"])["info"]) {
		// The second hexadecimal digit of a nozzle id marks a nozzle in the rack.
		if (integer(obj(n)["id"])>>nozzleIDPlace)&0xF == 1 {
			return true
		}
	}

	return false
}

// parseStatus reads a merged push_status object of a printer of model m.
func parseStatus(p object, m Model) *snapshot {
	b := unpackBits(p)
	device := obj(p["device"])
	extruder := obj(device["extruder"])
	duct := obj(device["airduct"])

	s := &snapshot{Status: Status{
		State:       State(str(p["gcode_state"])),
		Job:         Job{Name: str(p["subtask_name"]), File: str(p["gcode_file"])},
		Progress:    integer(p["mc_percent"]),
		Layer:       integer(p["layer_num"]),
		TotalLayers: integer(p["total_layer_num"]),
		Remaining:   time.Duration(integer(p["mc_remaining_time"])) * time.Minute,
		Speed:       SpeedLevel(integer(p["spd_lvl"])),
		Bed:         Temperature{Current: num(p["bed_temper"]), Target: num(p["bed_target_temper"])},
		Storage:     storage(p, b),
		WiFiSignal:  str(p["wifi_signal"]),
		Nozzles:     parseNozzles(p),

		FilamentSwitcher: set(b.aux, auxSwitcher),
		Fans:             parseFans(p),
		AMS:              parseAMS(p, b),
		ExternalSpools:   parseExternal(p),
		JobSlots:         parseJobSlots(p),
		HMS:              parseHMS(p),
	}}

	s.InternalStorage = internalStorage(b)
	s.DeveloperMode = developerMode(p, b, m)
	s.trayNow = optional(obj(p["ams"])["tray_now"])

	if s.rack = parseRack(p, b); s.rack != nil {
		s.Rack = &s.rack.Rack
	}

	s.bedTempCommand = set(b.fun, funBedTempCommand)
	s.airDuct = b.full && duct != nil

	// The same test as in Bambu Studio.
	s.amsProtocol = b.full || set(b.flag3, flag3AMSProtocol)
	// Every extruder says by snow which slot feeds it now.
	extruders := list(extruder["info"])
	s.slotPerExtruder = len(extruders) > 0 && !slices.ContainsFunc(extruders, func(e any) bool {
		_, ok := number(obj(e)["snow"])

		return !ok
	})

	if s.slotPerExtruder {
		for i := range s.Nozzles {
			if s.Nozzles[i].Slot == nil {
				s.Nozzles[i].Slot = new(UnusedSlot)
			}
		}
	}

	// A filament change is under way as Bambu Studio tells it.
	s.changingFilament = (integer(p["ams_status"])>>amsStatusState)&0xFF == 1 ||
		b.full && set(uint64(integer(extruder["state"])), extruderChanging)

	s.upgrading = upgrading(p)
	s.obstacle = startObstacle(p, b)
	mode, ok := number(duct["modeCur"])
	s.coolingDuct = b.full && ok && int(mode) == airDuctCooling

	if b.full {
		s.unlistedFans = unlistedFans(duct)
	}

	if b.full && ok && mode >= 0 {
		s.heldFans = heldFans(duct, int(mode))
		s.ductMode = pick(airDuctModes, uint64(mode))
	}

	if stage, ok := number(p["stg_cur"]); ok && stage >= 0 && stage != 255 {
		s.Stage = &Stage{ID: int(stage)}
		// Compared before converting: a huge number has no int value.
		if stage < float64(len(stageNames)) {
			s.Stage.Name = stageNames[int(stage)]
		}
	}

	if bed, ok := unpack(device["bed_temp"]); ok {
		s.Bed = bed
	}

	if m.ChamberSensor || !m.Known() {
		s.Chamber = parseChamber(p)
	}

	if code := errorNumber(p["print_error"]); code != 0 {
		s.PrintError = &PrintError{Code: code, ID: fmt.Sprintf("%04X_%04X", code>>16, code&0xFFFF)}
	}

	for _, l := range list(p["lights_report"]) {
		node, mode := str(obj(l)["node"]), str(obj(l)["mode"])
		if node != chamberLight && node != secondChamberLight {
			continue
		}

		s.secondLight = s.secondLight || node == secondChamberLight

		if mode != "" {
			s.Light = new(mode != valueOff || s.Light != nil && *s.Light)
		}
	}

	if url := str(obj(p["ipcam"])["rtsp_url"]); url != "" {
		s.LiveView = new(url != "disable")
	}

	for _, id := range list(p["s_obj"]) {
		s.SkippedObjects = append(s.SkippedObjects, integer(id))
	}

	parseFeatures(s, p, b, m)

	// Both go by the units as parseFeatures leaves them.
	s.Active = s.active()

	for i := range s.AMS {
		for j := range s.AMS[i].Trays {
			t := &s.AMS[i].Trays[j]
			t.InUse = s.inUse(t.Slot)
		}
	}

	for i := range s.ExternalSpools {
		t := &s.ExternalSpools[i]
		t.InUse = s.inUse(t.Slot)
	}

	return s
}

// parseJobSlots reads mapping, one number per filament of the job: the unit id
// in the high byte and the slot in the low one, 0xFFFF for none.
func parseJobSlots(p object) []Slot {
	var out []Slot

	for _, v := range list(p["mapping"]) {
		slot := UnusedSlot
		if n, ok := number(v); ok && n >= 0 && n < 0xFFFF {
			slot = NewSlot(int(n)>>8, int(n)&0xFF)
		}

		out = append(out, slot)
	}

	return out
}

// errorNumber reads a 32-bit error number, which the printer may print as a
// signed one. Anything else gives zero.
func errorNumber(v any) uint32 {
	f, ok := number(v)
	if !ok || f < math.MinInt32 || f > math.MaxUint32 {
		return 0
	}

	return uint32(int64(f))
}

func parseHMS(p object) []HMS {
	var out []HMS

	severity := map[uint32]string{1: "fatal", 2: "serious", 3: "common", 4: "info"}

	for _, v := range list(p["hms"]) {
		h := HMS{Attr: errorNumber(obj(v)["attr"]), Code: errorNumber(obj(v)["code"])}
		h.ID = fmt.Sprintf("%04X_%04X_%04X_%04X", h.Attr>>16, h.Attr&0xFFFF, h.Code>>16, h.Code&0xFFFF)
		h.Module = int(h.Attr >> 24)

		var ok bool
		if h.Severity, ok = severity[h.Code>>16]; !ok {
			h.Severity = "unknown"
		}

		out = append(out, h)
	}

	return out
}

// parseFeatures adds what depends on the model or on several parts of a report.
func parseFeatures(s *snapshot, p object, b packed, m Model) {
	parseMode(s, p, m)

	newer := b.trusted()

	if b.full {
		s.CanSkipObjects = new(set(newer.fun, funSkipObjects))

		if p["ipcam"] != nil {
			s.Recording = new(set(newer.stat, statRecording))
		}
	}

	// The door of an X1 was reported in home_flag, which it sends without the
	// packed fields too, while its stat did not change with the door
	// (https://github.com/greghesp/ha-bambulab/issues/1548).
	switch {
	case modelTraits(m).doorInHomeFlag:
		if b.homeOK {
			s.DoorOpen = new(set(b.home, homeDoorOpen))
		}
	case b.full && (modelTraits(m).doorSensor || set(newer.fun, funDoor)):
		s.DoorOpen = new(set(newer.stat, statDoorOpen))
	}

	_, s.StoresFlowProfiles = number(p["cali_version"])

	if modelTraits(m).amsLite {
		for i := range s.AMS {
			if s.AMS[i].Type == AMSUnknown {
				s.AMS[i].Type = AMSLite
			}
		}
	}

	s.TimelapseSpace = timelapseSpace(obj(obj(p["device"])["cam"]))
	s.JobID, s.SubtaskID = str(p["job_id"]), str(p["subtask_id"])

	if attr, ok := number(p["job_attr"]); ok {
		s.ResumeOnPrinter = (int64(attr)>>jobAttrResume)&0xF > 1
	}

	parseDrying(s, p, m, set(newer.fun2, fun2RemoteDrying))
	s.Settings = parseSettings(p, b, m)
	s.Calibrations = calibrations(b, m)
	// Manual editing of a slot during a print.
	s.SlotsEditableWhilePrinting = set(b.flag3, flag3EditWhilePrinting)
	s.multiColorSlots = set(newer.fun2, fun2MultiColorSlots)
}
