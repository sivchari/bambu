package bambu

import (
	"context"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/tunnel"
)

const (
	// internalURL is the URL of a file in the internal storage, without its name.
	internalURL = "brtc://" + tunnel.UploadStorage + "/"
	// cfgInternalTimelapse is the bit of "cfg" that keeps the timelapse in the
	// internal storage.
	cfgInternalTimelapse = 1 << 2
	// md5Digits is the length of an MD5 in hexadecimal.
	md5Digits = 32
)

// Choice says whether a print does one of the things a printer can do before it
// begins. The zero value is [ChoiceOff].
type Choice int

// Choices, numbered as Bambu Studio sends them.
const (
	// ChoiceOff leaves the step out.
	ChoiceOff Choice = iota
	// ChoiceOn runs it.
	ChoiceOn
	// ChoiceAuto leaves it to the printer, on a model for which
	// [Model.AutoCalibrates] reports true.
	ChoiceAuto
)

// String returns "off", "on", "auto" or "unknown".
func (c Choice) String() string {
	switch c {
	case ChoiceOff:
		return "off"
	case ChoiceOn:
		return "on"
	case ChoiceAuto:
		return "auto"
	default:
		return "unknown"
	}
}

// Timelapse says whether a print is filmed and where the video is kept. The zero
// value is [TimelapseOff].
type Timelapse int

// Timelapse choices.
const (
	// TimelapseOff records no video.
	TimelapseOff Timelapse = iota
	// TimelapseExternal keeps the video on the USB stick or SD card.
	TimelapseExternal
	// TimelapseInternal keeps it in the internal storage, on a printer that
	// reports [InternalStorage.Timelapses].
	TimelapseInternal
)

// String returns "off", "external", "internal" or "unknown".
func (t Timelapse) String() string {
	switch t {
	case TimelapseOff:
		return "off"
	case TimelapseExternal:
		return "external"
	case TimelapseInternal:
		return "internal"
	default:
		return "unknown"
	}
}

// PrintFile names the sliced file of a print: one on the USB stick or SD card,
// made by [ExternalPrintFile], or one in the internal storage, made by
// [InternalPrintFile]. The zero value names no file.
type PrintFile struct {
	path     string
	md5      string
	internal bool
}

// ExternalPrintFile names a file on the USB stick or SD card by its absolute
// path, which ends in .3mf.
func ExternalPrintFile(path string) PrintFile { return PrintFile{path: path} }

// InternalPrintFile names a .3mf file in the internal storage, by the name it was
// uploaded under with files.InternalClient, with the MD5 of the whole file in
// hexadecimal. Printing it needs a printer that reports
// [InternalStorage.Printing].
func InternalPrintFile(name, md5 string) PrintFile {
	return PrintFile{path: name, md5: md5, internal: true}
}

// Path returns the path on the stick or card, or the name in the internal
// storage.
func (f PrintFile) Path() string { return f.path }

// Internal reports whether the file is in the internal storage.
func (f PrintFile) Internal() bool { return f.internal }

// PrintJob describes a sliced file on the printer's storage to be printed.
type PrintJob struct {
	// File is the file to print.
	File PrintFile
	// Plate is the number of the plate to print, starting at 1.
	Plate int
	// Filaments assigns a source to every filament of the project, in filament
	// order; UnusedSlot for those the plate does not use, and the zero Slot is
	// refused, so that an entry left out is not taken for an unused one. On
	// printers with two extruders each source must feed the extruder the
	// filament was sliced for.
	Filaments []Slot
	// ExtrudersUsed is how many extruders the plate prints with. A printer with
	// two goes by it for the nozzle offset calibration; with zero the choice is
	// left to the printer.
	ExtrudersUsed int

	// Timelapse is whether a timelapse video is made, and where it goes.
	Timelapse Timelapse
	// BedLeveling, FlowCalibration and VibrationCalibration are what the
	// printer does before it begins.
	BedLeveling          Choice
	FlowCalibration      Choice
	VibrationCalibration bool
	// FirstLayerInspection has the printer look at the first layer. Only a model
	// for which [Model.InspectsFirstLayer] reports true takes it.
	FirstLayerInspection bool

	// AllowUntried asks for a print that no real printer is known to have carried
	// out. Without it such a print is refused with [ErrUntried]:
	//
	//   - one on a printer with a nozzle rack, [Client.PlanRackPrint] included:
	//     should the printer take a nozzle id another way than Bambu Studio's
	//     source says, the print starts in the air;
	//   - one from the AMS lite of an A2L: sources disagree about the numbers of
	//     its trays, so another spool may feed than the one asked for.
	//
	// Watch such a print start, and stop it at once if it goes wrong. The field
	// does not mark everything that is untried: only a P2S has been tried at all.
	AllowUntried bool
}

// Name returns the name under which the printer reports the job, as
// [Job.Name].
func (j PrintJob) Name() string {
	name := path.Base(j.File.path)

	// The printer drops the extensions, in this order and whatever their case.
	for _, suffix := range []string{".3mf", ".gcode"} {
		if len(name) >= len(suffix) && strings.EqualFold(name[len(name)-len(suffix):], suffix) {
			name = name[:len(name)-len(suffix)]
		}
	}

	return name
}

// StartPrint prints a file that was uploaded before.
//
// It fails with [ErrState] while the printer does not say that it is idle or
// done with its last job, and while it is busy with something else Bambu Studio
// does not start a print over, such as a filament change or a firmware upgrade.
// It fails with [ErrUnsupported] for a use of the internal storage that the
// printer does not report and for a step the model does not have, and with
// [ErrUntried] for a print that needs job.AllowUntried.
//
// On a printer with a nozzle rack it refuses with ErrUnsupported: a print that
// names a wrong nozzle id starts in the air, so one is started only with a
// [RackPlan].
func (c *Client) StartPrint(ctx context.Context, job PrintJob) error {
	return c.startPrint(ctx, job, nil)
}

// startPrint is [Client.StartPrint], with plan on a printer with a nozzle rack.
func (c *Client) startPrint(ctx context.Context, job PrintJob, plan *RackPlan) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if !s.Complete {
		return errIncomplete
	}

	if err := c.validate(s, job); err != nil {
		return err
	}

	if !job.AllowUntried {
		switch {
		case s.Rack != nil:
			return errUntriedRack
		case slices.ContainsFunc(job.Filaments, func(s Slot) bool { return s.Kind() == SlotAMSLite }):
			return fmt.Errorf("%w: a print from the AMS lite of an A2L needs PrintJob.AllowUntried", ErrUntried)
		}
	}

	if s.Rack != nil {
		// Whether the printer is free, and the sources, are checked against the plan.
		return c.startRackPrint(ctx, plan)
	}

	mapping, mapping2, useAMS, err := amsMapping(job.Filaments)
	if err != nil {
		return err
	}

	switch {
	case !s.State.atRest():
		return fmt.Errorf("%w: a print needs an idle printer, it is %q", ErrState, s.State)
	case s.obstacle != "":
		return fmt.Errorf("%w: the printer cannot start a print because %s", ErrState, s.obstacle)
	// Bambu Studio does not support it (AmsMappingPopupUpdate.cpp).
	case s.FilamentSwitcher && slices.ContainsFunc(job.Filaments, Slot.fromOutside):
		return fmt.Errorf("%w: with a filament switcher an external spool is not printed from", ErrState)
	}

	return c.send(ctx, "print", "project_file", c.projectFile(s, job, mapping, mapping2, useAMS))
}

var errUntriedRack = fmt.Errorf("%w: a print on a printer with a nozzle rack needs PrintJob.AllowUntried", ErrUntried)

// validate refuses a job that the printer is not to be sent, as it is set up.
// Whether it is free to print now is not looked at.
func (c *Client) validate(s *snapshot, j PrintJob) error {
	switch {
	case j.File.internal && !s.InternalStorage.Printing:
		return fmt.Errorf("%w: the printer does not print from its internal storage", ErrUnsupported)
	case j.Timelapse == TimelapseInternal && !s.InternalStorage.Timelapses:
		return fmt.Errorf("%w: the printer does not keep timelapse videos in its internal storage", ErrUnsupported)
	case j.Plate < 1:
		return fmt.Errorf("%w: plate %d", ErrInvalidArgument, j.Plate)
	case j.BedLeveling < ChoiceOff || j.BedLeveling > ChoiceAuto:
		return fmt.Errorf("%w: no bed leveling choice %d", ErrInvalidArgument, int(j.BedLeveling))
	case j.FlowCalibration < ChoiceOff || j.FlowCalibration > ChoiceAuto:
		return fmt.Errorf("%w: no flow calibration choice %d", ErrInvalidArgument, int(j.FlowCalibration))
	case j.Timelapse < TimelapseOff || j.Timelapse > TimelapseInternal:
		return fmt.Errorf("%w: no timelapse choice %d", ErrInvalidArgument, int(j.Timelapse))
	case j.File == PrintFile{}:
		return fmt.Errorf("%w: no file to print", ErrInvalidArgument)
	}

	if i := slices.IndexFunc(j.Filaments, func(s Slot) bool { return s.Unit() < 0 }); i >= 0 {
		return fmt.Errorf("%w: filament %d of the job has no slot; UnusedSlot is for one that the plate does not use",
			ErrInvalidArgument, i+1)
	}

	file := j.File.path
	sliced := strings.HasSuffix(strings.ToLower(file), ".3mf")

	switch {
	case !j.File.internal:
		if !conn.ValidPath(file) || !sliced {
			return fmt.Errorf("%w: file %q must be an absolute .3mf path on the printer", ErrInvalidArgument, file)
		}
	case !tunnel.ValidName(file) || !sliced:
		return fmt.Errorf("%w: file %q must be the name of a .3mf file in the internal storage", ErrInvalidArgument, file)
	default:
		if _, err := hex.DecodeString(j.File.md5); err != nil || len(j.File.md5) != md5Digits {
			return fmt.Errorf("%w: a print from the internal storage needs the MD5 of the file, not %q",
				ErrInvalidArgument, j.File.md5)
		}
	}

	if (j.BedLeveling == ChoiceAuto || j.FlowCalibration == ChoiceAuto) && !c.model.AutoCalibrates {
		return fmt.Errorf("%w: a %s cannot decide itself whether to level or calibrate", ErrUnsupported, c.model.Name)
	}

	if j.FirstLayerInspection && !c.model.InspectsFirstLayer {
		return fmt.Errorf("%w: a %s has no first layer inspection", ErrUnsupported, c.model.Name)
	}

	// Some models print while set up for cutting.
	if err := errMode[s.Mode]; err != nil && (s.Mode != ModeCut || !s.printsInCutMode) {
		return err
	}

	return nil
}

// projectFile returns the fields of the project_file command that every printer
// gets.
func (c *Client) projectFile(s *snapshot, job PrintJob, mapping []int, mapping2 []Slot, useAMS bool) object {
	file := job.File.path

	// Where the file is. The X1 family, P1P, P1S, A1 and A1 mini are given the
	// card's mount point: a P1S was reported to acknowledge ftp:/// for a file in
	// a folder and then fail
	// (https://github.com/vena/bambino/issues/765#issuecomment-7565885713).
	// Every other model gets the path relative to the FTP root: a P2S here
	// printed that way and was reported to refuse the mount point
	// (https://github.com/greghesp/ha-bambulab/issues/2207). For an A2L nobody
	// has shown either form.
	url := "ftp://" + file

	if modelTraits(c.model).cardURL {
		url = "file:///sdcard" + file
	}

	// open-bamboo-networking says Bambu Lab's network plugin 02.05 to 02.08.02
	// sent this instead of a checksum. A P2S here printed with it.
	sum := "from_sd_card"

	// What names a file of the internal storage is built by that plugin, which is
	// not published: it follows open-bamboo-networking's notes and the frames
	// others captured, and a P2S here carried it out.
	if job.File.internal {
		url = internalURL + file
		// Bambu Studio 2.09.02 was reported to send the MD5 of the whole file
		// (https://github.com/maziggy/bambuddy/issues/3886), in upper case
		// (https://github.com/maziggy/bambuddy/issues/2937).
		sum = strings.ToUpper(job.File.md5)
	}

	sources := make([]object, len(mapping2))
	for i, slot := range mapping2 {
		sources[i] = object{"ams_id": slot.Unit(), "slot_id": slot.Tray()}
	}

	fields := object{
		"param":        fmt.Sprintf("Metadata/plate_%d.gcode", job.Plate),
		"project_id":   "0",
		"profile_id":   "0",
		"task_id":      "0",
		"subtask_id":   "0",
		"subtask_name": job.Name(),
		"file":         path.Base(file),
		"url":          url,
		"md5":          sum,
		"bed_type":     "auto",
		"timelapse":    job.Timelapse != TimelapseOff,
		// Firmware notes disagree on the spelling, so both are sent. The booleans
		// are true only for on, not for the automatic choice.
		"bed_levelling":  job.BedLeveling == ChoiceOn,
		"bed_leveling":   job.BedLeveling == ChoiceOn,
		"flow_cali":      job.FlowCalibration == ChoiceOn,
		"vibration_cali": job.VibrationCalibration,
		"layer_inspect":  job.FirstLayerInspection,
		"use_ams":        useAMS,
		"ams_mapping":    mapping,
		"ams_mapping2":   sources,
		// Bambu Studio also sends the choices as numbers, without which a P2S
		// calibrated flow despite flow_cali false.
		"auto_bed_leveling":        int(job.BedLeveling),
		"extrude_cali_flag":        int(job.FlowCalibration),
		"extrude_cali_manual_mode": automaticPressureAdvance,
	}

	// The nozzle offset calibration is chosen as Bambu Studio does
	// (SelectMachine.cpp). A printer with one extruder gets the automatic option,
	// one without this calibration included. With two it is off for a print with
	// one of them, unless a filament switcher is installed, and nothing is said
	// when the job does not tell how many it uses.
	switch used := job.ExtrudersUsed; {
	case c.model.Extruders == 1:
		fields["nozzle_offset_cali"] = int(ChoiceAuto)
	case used <= 0:
	case used == 1 && !s.FilamentSwitcher:
		fields["nozzle_offset_cali"] = int(ChoiceOff)
	default:
		fields["nozzle_offset_cali"] = int(ChoiceAuto)
	}

	// "cfg" goes with every print from the internal storage and, as Bambu Studio
	// was reported to send it, with every print on a printer with two extruders
	// (https://github.com/maziggy/bambuddy/issues/1192, X2D, and
	// https://github.com/maziggy/bambuddy/issues/1780, H2C). Otherwise it goes
	// only where there is a choice to make, so that other prints stay as they
	// were.
	if job.File.internal || c.model.Extruders > 1 ||
		job.Timelapse != TimelapseOff && s.InternalStorage.Timelapses {
		cfg := 0
		if job.Timelapse == TimelapseInternal {
			cfg |= cfgInternalTimelapse
		}

		fields["cfg"] = strconv.Itoa(cfg)
	}

	return fields
}

// amsMapping returns the sources of a print, one entry per project filament.
//
// That is what Bambu Studio builds (get_ams_mapping_result) and what captures
// from a P2S show, not the right-aligned five entries of OpenBambuAPI.
func amsMapping(filaments []Slot) (mapping []int, mapping2 []Slot, useAMS bool, err error) {
	if len(filaments) == 0 {
		return nil, nil, false, fmt.Errorf("%w: no filament source", ErrInvalidArgument)
	}

	for _, s := range filaments {
		switch s.Kind() {
		case SlotAMS, SlotAMSHT, SlotAMSLite:
			useAMS = true

			mapping = append(mapping, s.globalTray())
		case SlotExternal, SlotUnused:
			mapping = append(mapping, -1)
		case SlotRackUnit, SlotHolder, SlotInvalid:
			return nil, nil, false, fmt.Errorf("%w: no filament slot %v", ErrInvalidArgument, s)
		}
	}

	return mapping, filaments, useAMS, nil
}

// upgrading reports whether the firmware is being upgraded.
func upgrading(p object) bool {
	upgrade := obj(p["upgrade_state"])

	return integer(upgrade["dis_state"]) == 2 ||
		slices.Contains([]string{"DOWNLOADING", "FLASHING", "UPGRADE_REQUEST", "PRE_FLASH_START", "PRE_FLASH_SUCCESS"}, str(upgrade["status"]))
}

// startObstacle names what, apart from the job state and the rack, makes Bambu
// Studio refuse to start a print.
func startObstacle(p object, b packed) string {
	upgrade := obj(p["upgrade_state"])
	forced, _ := upgrade["force_upgrade"].(bool)
	inconsistent, _ := upgrade["consistency_request"].(bool)
	switch (integer(p["ams_status"]) >> amsStatusState) & 0xFF {
	case 1:
		return "it is changing filament"
	case 7:
		return "it is doing a cold pull"
	}

	switch {
	case upgrading(p):
		return "its firmware is being upgraded"
	case forced || set(b.cfg, cfgUpgradeRequired):
		return "it requires a firmware upgrade"
	case inconsistent:
		return "it asks for a firmware consistency update"
	default:
		return ""
	}
}
