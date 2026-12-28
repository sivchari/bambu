package bambu

import (
	"cmp"
	"slices"
	"strings"
)

//go:generate go run ./internal/gen

// CameraKind is how a printer serves its camera.
type CameraKind int

// Camera kinds.
const (
	CameraUnknown CameraKind = iota
	// CameraJPEG is the JPEG frame protocol on TLS port 6000.
	CameraJPEG
	// CameraRTSP is RTSP over TLS on port 322.
	CameraRTSP
)

// String returns "jpeg", "rtsp" or "unknown".
func (k CameraKind) String() string {
	switch k {
	case CameraJPEG:
		return "jpeg"
	case CameraRTSP:
		return "rtsp"
	case CameraUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// TemperatureRange is a temperature range in degrees Celsius. The zero value means the
// temperature cannot be set.
type TemperatureRange struct {
	Min int
	Max int
}

// FanSet lists the controllable fans of a printer.
type FanSet struct {
	Part    bool
	Aux     bool
	Chamber bool
}

// Model is what is known of one printer model from outside its reports.
type Model struct {
	// ID is the model id the printer announces, for example "N7".
	ID string
	// Name is the product name without the "Bambu Lab" prefix.
	Name string
	// SerialPrefix is the first three characters of serial numbers, as Bambu
	// Studio has it, by which Bambu also sorts its error texts. Some models have
	// others beside it, which [ModelBySerial] knows.
	SerialPrefix string
	Camera       CameraKind
	// MaxNozzleTemperature and MaxBedTemperature are zero when the temperature
	// must not be set.
	MaxNozzleTemperature int
	MaxBedTemperature    int
	// ChamberHeater is the settable chamber range, zero without a heater.
	ChamberHeater TemperatureRange
	// ChamberSensor reports whether the chamber temperature in reports is real.
	ChamberSensor bool
	Fans          FanSet
	Extruders     int
	// NozzleRack reports that the printer picks nozzles from a rack, so a print
	// is started with a plan from [Client.PlanRackPrint].
	NozzleRack bool
	// ListTimesUTC reports that the times of day in the listings of the USB stick
	// or SD card (package files) are UTC. It is set only where that was
	// observed: what clock other models list is unknown.
	ListTimesUTC bool
	// AutoCalibrates reports that a print can leave bed leveling and flow
	// calibration to the printer ([ChoiceAuto]).
	AutoCalibrates bool
	// InspectsFirstLayer reports that a print can have its first layer
	// inspected.
	InspectsFirstLayer bool
	// HasOtherModes reports that the model can also be set up for laser or blade
	// work, so that [Status.Mode] can be other than [ModeFDM].
	HasOtherModes bool
	// DeveloperModeSince is the first firmware that takes commands from a program
	// like this one only in Developer Mode, as Bambu's release notes give it,
	// and empty when no release note says.
	DeveloperModeSince string
}

// Known reports whether m is a model from the table. Printers of unknown models
// may only be read.
func (m Model) Known() bool { return m.ID != "" }

// ExtruderName names extruder 0 or 1 of a printer with two as Bambu Studio
// does (tool_head_display_names): "right" and "left", and on an X2D "auxiliary"
// and "main". Any other number is "unknown".
func (m Model) ExtruderName(extruder int) string {
	names := [...]string{"right", "left"}
	if named := modelTraits(m).extruderNames; named != [2]string{} {
		names = named
	}

	if extruder < 0 || extruder >= len(names) {
		return "unknown"
	}

	return names[extruder]
}

// studioModel is what Bambu Studio's file of a model says. The values are in
// model_gen.go, and the comments name the keys of the file.
type studioModel struct {
	name         string // display_name
	serialPrefix string // sn_prefix

	maxNozzleTemp int              // nozzle_temp_range
	maxBedTemp    int              // bed_temp_range or bed_temperature_limit, zero when neither is there
	chamberHeater TemperatureRange // support_chamber_temp_edit_range

	extruders     int       // default_extruder_count
	extruderNames [2]string // tool_head_display_names, empty with one extruder

	// resolutions is what the camera records in when a report does not say.
	resolutions []string
	// noFlowCalibration are the ids of the filaments whose flow is not
	// calibrated (auto_cali_not_support_filaments).
	noFlowCalibration []string

	// chamberSensor is support_chamber, without the models that do not show the
	// temperature (support_chamber_temp_display false).
	chamberSensor, auxFan, chamberFan  bool
	aiMonitor, firstLayer, promptSound bool
	// Calibrations only some models have.
	lidar, nozzleOffset, highTempBed, clumpPosition bool
	// amsLite is the kind of a unit that does not say its kind (use_ams_type
	// "f1", DevFilaSystem.cpp).
	amsLite bool
	// autoCalibration reports that the printer can decide itself whether to level
	// the bed and to calibrate the flow (support_bed_leveling 2,
	// support_auto_flow_calibration).
	autoCalibration bool
	// otherModes reports that the printer can also work with a laser or a blade
	// (printer_modes), and printsInCutMode that a print may start while it is set
	// to cut (support_fdm_cut_mode_compat).
	otherModes, printsInCutMode bool
	// seriesO reports printer_series series_o, the H2 printers, whose air duct
	// Bambu Studio offers only two modes of.
	seriesO bool
}

// handModel is what Bambu Studio's files do not say about a model.
type handModel struct {
	id      string
	altIDs  []string
	aliases []string
	// serialPrefixes are those beside the one of the file. A few are only listed
	// by the bambulan project.
	serialPrefixes []string
	camera         CameraKind
	// bedTemp is the highest bed temperature of a model whose file has none.
	bedTemp      int
	nozzleRack   bool
	listTimesUTC bool
	// developerMode is the first firmware that needs Developer Mode, as Bambu's
	// release notes give it.
	developerMode string
	// devModeInFlag3 reports a printer that sends no fun and tells by bit 4 of
	// flag3 that Developer Mode is on.
	devModeInFlag3 bool
	// printsLoadedOnly reports that a print does not load the filament, which has
	// to be in the hotend already.
	printsLoadedOnly bool
	// doorSensor reports a door the printer tells about, and doorInHomeFlag that
	// home_flag tells it, not stat.
	doorSensor, doorInHomeFlag bool
	// cardURL reports that a print of a file on the stick or card names it below
	// its mount point, file:///sdcard, and not below the FTP root.
	cardURL bool
	// dryerModule reports a separate dryer of a rack AMS, which the printer
	// reports apart from the unit.
	dryerModule bool
}

// hand is one row for each model, in the order of [Models]. Which models have a
// door sensor is this module's assumption: those with an enclosure that report
// one, and the P3C, whose release notes speak of its door response.
var hand = []handModel{
	{
		id: "N1", aliases: []string{"A1M"}, serialPrefixes: []string{"03N"}, camera: CameraJPEG,
		developerMode: "01.05.00.00", devModeInFlag3: true, cardURL: true,
	},
	{
		id: "N2S", serialPrefixes: []string{"01N"}, camera: CameraJPEG,
		developerMode: "01.05.00.00", devModeInFlag3: true, cardURL: true,
	},
	{id: "N9", camera: CameraJPEG},
	{id: "C11", camera: CameraJPEG, developerMode: "01.08.02.00", devModeInFlag3: true, cardURL: true},
	{
		id: "C12", serialPrefixes: []string{"01C"}, camera: CameraJPEG,
		developerMode: "01.08.02.00", devModeInFlag3: true, cardURL: true,
	},
	{id: "N7", camera: CameraRTSP, listTimesUTC: true, doorSensor: true},
	// Bambu Studio lists seven nozzles for P3C, so it is treated as a rack
	// printer. One was reported to start a print without loading the filament and
	// then to report that there is none
	// (https://github.com/maziggy/bambuddy/issues/4051).
	{id: "N11", camera: CameraRTSP, nozzleRack: true, printsLoadedOnly: true, doorSensor: true, dryerModule: true},
	{
		id: "BL-P001", aliases: []string{"X1C", "3DPrinter-X1-Carbon"}, camera: CameraRTSP, bedTemp: 110,
		developerMode: "01.08.05.00", doorSensor: true, doorInHomeFlag: true, cardURL: true,
	},
	{
		id: "BL-P002", aliases: []string{"3DPrinter-X1"}, serialPrefixes: []string{"001"}, camera: CameraRTSP, bedTemp: 110,
		developerMode: "01.08.05.00", doorSensor: true, doorInHomeFlag: true, cardURL: true,
	},
	{id: "C13", camera: CameraRTSP, doorSensor: true, doorInHomeFlag: true, cardURL: true},
	{id: "N6", camera: CameraRTSP, doorSensor: true},
	{id: "O1S", camera: CameraRTSP, doorSensor: true},
	{id: "O1D", camera: CameraRTSP, developerMode: "01.01.00.00", doorSensor: true},
	{id: "O1E", camera: CameraRTSP, doorSensor: true},
	{id: "O1C", altIDs: []string{"O1C2"}, camera: CameraRTSP, nozzleRack: true, doorSensor: true},
	{id: "N10", camera: CameraRTSP, nozzleRack: true, doorSensor: true},
}

// traits is everything known of a model from outside the printer's reports.
type traits struct {
	studioModel
	handModel
}

// modelTraits returns the traits of the model with exactly this id, and zero
// traits for any other.
func modelTraits(m Model) traits {
	t := traits{studioModel: studio[m.ID]}
	if i := slices.IndexFunc(hand, func(h handModel) bool { return h.id == m.ID }); i >= 0 {
		t.handModel = hand[i]
	}

	return t
}

// model puts the model of h together with what its file says.
func (h handModel) model() Model {
	f := studio[h.id]

	return Model{
		ID:                   h.id,
		Name:                 f.name,
		SerialPrefix:         f.serialPrefix,
		Camera:               h.camera,
		MaxNozzleTemperature: f.maxNozzleTemp,
		MaxBedTemperature:    cmp.Or(f.maxBedTemp, h.bedTemp),
		ChamberHeater:        f.chamberHeater,
		ChamberSensor:        f.chamberSensor,
		// Every printer has a part cooling fan, which no file says.
		Fans:               FanSet{Part: true, Aux: f.auxFan, Chamber: f.chamberFan},
		Extruders:          f.extruders,
		NozzleRack:         h.nozzleRack,
		ListTimesUTC:       h.listTimesUTC,
		AutoCalibrates:     f.autoCalibration,
		InspectsFirstLayer: f.firstLayer,
		HasOtherModes:      f.otherModes,
		DeveloperModeSince: h.developerMode,
	}
}

// Models returns every known model.
func Models() []Model {
	out := make([]Model, len(hand))
	for i, h := range hand {
		out[i] = h.model()
	}

	return out
}

// LookupModel returns the model with the given id, product name or alias. Case,
// spaces, hyphens and a "Bambu Lab" prefix are ignored.
func LookupModel(name string) (Model, bool) {
	i := slices.IndexFunc(hand, func(h handModel) bool {
		return slices.ContainsFunc(append([]string{h.id}, h.altIDs...), func(id string) bool {
			return strings.EqualFold(id, name)
		})
	})

	if key := normalize(name); i < 0 && key != "" {
		i = slices.IndexFunc(hand, func(h handModel) bool {
			return slices.ContainsFunc(append([]string{studio[h.id].name}, h.aliases...), func(a string) bool {
				return normalize(a) == key
			})
		})
	}

	if i < 0 {
		return Model{}, false
	}

	return hand[i].model(), true
}

// ModelBySerial returns the model that uses the serial number's prefix.
func ModelBySerial(serial string) (Model, bool) {
	if len(serial) < 3 {
		return Model{}, false
	}

	prefix := strings.ToUpper(serial[:3])

	i := slices.IndexFunc(hand, func(h handModel) bool {
		return studio[h.id].serialPrefix == prefix || slices.Contains(h.serialPrefixes, prefix)
	})
	if i < 0 {
		return Model{}, false
	}

	return hand[i].model(), true
}

// ModelOf returns the model that p.Model names or, when that is empty, the model
// of its serial number. When neither is recognized it returns a Model that is
// not Known, named "unknown"; a name that is set but unrecognized is never
// replaced by a guess from the serial number.
func ModelOf(p *Printer) Model {
	m, ok := LookupModel(p.Model)
	if p.Model == "" {
		m, ok = ModelBySerial(p.Serial)
	}

	if !ok {
		return Model{Name: "unknown"}
	}

	return m
}

func normalize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "bambu lab ")
	s = strings.TrimPrefix(s, "bambu ")

	return strings.NewReplacer(" ", "", "-", "", "_", "").Replace(s)
}

// CalibratesFlowOf reports whether Bambu Studio calibrates the flow of a
// filament on this model: not of a TPU or Aero material, and not of those the
// model's file excludes.
func (m Model) CalibratesFlowOf(filamentID, material string) bool {
	for _, excluded := range []string{"TPU", "Aero", "AERO"} {
		if strings.Contains(material, excluded) {
			return false
		}
	}

	return !slices.Contains(modelTraits(m).noFlowCalibration, filamentID)
}
