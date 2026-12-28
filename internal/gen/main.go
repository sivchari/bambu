// Command gen writes what Bambu Studio's published printer files say about each
// model into model_gen.go. It is run by go generate in the module's root and
// needs git and the network.
//
// To move to a new version of Bambu Studio, set tag and run go generate. A new
// model needs an entry in printers and a row in hand (model.go); gen logs the
// ids that have no entry. Bambu Studio is AGPL-3.0 and this module is not, so
// take names and numbers from it only, never its code, comments or files.
//
// It stops at a missing file and at a value it does not expect, so that a new
// version of Bambu Studio cannot turn a fact of model_gen.go into a zero
// unnoticed. Change what it expects only after reading what Bambu Studio now
// does with that value.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// tag is the version of Bambu Studio the files are taken from.
	tag = "v02.09.02.65"

	repoURL    = "https://github.com/bambulab/BambuStudio"
	printerDir = "resources/printers"
	// baseVersion is the key of a printer file under which everything is; the
	// other keys are firmware versions that change some of it.
	baseVersion = "00.00.00.00"
)

// printers are the model ids this module supports. Further ids in an entry name
// the same printer, and their files must say the same as the first's.
var printers = [][]string{
	{"N1"}, {"N2S"}, {"N9"}, {"C11"}, {"C12"}, {"N7"}, {"N11"}, {"BL-P001"}, {"BL-P002"}, {"C13"}, {"N6"},
	{"O1S"}, {"O1D"}, {"O1E"}, {"O1C", "O1C2"}, {"N10"},
}

// noBedRange are the models whose files give no bed temperature.
var noBedRange = []string{"BL-P001", "BL-P002"}

// optionalKeys are read where a file has them. Each has to be in some file:
// else Bambu Studio has renamed it.
var optionalKeys = []string{
	"auto_cali_not_support_filaments", "printer_modes", "tool_head_display_names", "default_extruder_count",
	"support_chamber_temp_display", "support_chamber_temp_edit_range", "support_nozzle_offset_calibration",
	"support_high_tempbed_calibration", "support_clump_position_calibration", "support_fdm_cut_mode_compat",
}

// printerFile is what is read of a printer file after its versions are merged.
type printerFile struct {
	DisplayName          string   `json:"display_name"`
	SerialPrefix         string   `json:"sn_prefix"`
	UseAMSType           string   `json:"use_ams_type"`
	PrinterSeries        string   `json:"printer_series"`
	PrinterModes         []string `json:"printer_modes"`
	NoFlowCalibration    []string `json:"auto_cali_not_support_filaments"`
	ToolHeadDisplayNames map[string]struct {
		Extruder []string `json:"extruder"`
	} `json:"tool_head_display_names"`
	Print struct {
		Ipcam struct {
			Resolutions []string `json:"resolution_supported"`
		} `json:"ipcam"`
		NozzleTempRange  []int `json:"nozzle_temp_range"`
		BedTempRange     []int `json:"bed_temp_range"`
		BedTempLimit     *int  `json:"bed_temperature_limit"`
		ExtruderCount    *int  `json:"default_extruder_count"`
		BedLeveling      *int  `json:"support_bed_leveling"`
		Chamber          *bool `json:"support_chamber"`
		ChamberDisplay   *bool `json:"support_chamber_temp_display"`
		ChamberEdit      *bool `json:"support_chamber_temp_edit"`
		ChamberEditRange []int `json:"support_chamber_temp_edit_range"`
		AuxFan           *bool `json:"support_aux_fan"`
		ChamberFan       *bool `json:"support_chamber_fan"`
		AIMonitoring     *bool `json:"support_ai_monitoring"`
		FirstLayer       *bool `json:"support_first_layer_inspect"`
		PromptSound      *bool `json:"support_prompt_sound"`
		Lidar            *bool `json:"support_lidar_calibration"`
		AutoFlow         *bool `json:"support_auto_flow_calibration"`
		NozzleOffset     bool  `json:"support_nozzle_offset_calibration"`
		HighTempBed      bool  `json:"support_high_tempbed_calibration"`
		ClumpPosition    bool  `json:"support_clump_position_calibration"`
		PrintsInCutMode  bool  `json:"support_fdm_cut_mode_compat"`
	} `json:"print"`
}

// merge puts the fields of src over those of dst, object by object, as Bambu
// Studio does with the versions of a printer file.
func merge(dst, src map[string]any) {
	for k, v := range src {
		from, fromObject := v.(map[string]any)
		to, toObject := dst[k].(map[string]any)

		if fromObject && toObject {
			merge(to, from)

			continue
		}

		dst[k] = v
	}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("gen: ")

	// A shallow clone of the directory needs no login and has no limit on how
	// many files are read.
	repo, err := os.MkdirTemp("", "bambu-studio-")
	if err != nil {
		log.Fatal(err)
	}

	// git warns here that the tag "is not a commit"; it checks out the tag's commit.
	for _, args := range [][]string{
		{"clone", "--quiet", "--depth=1", "--filter=blob:none", "--sparse", "--branch=" + tag, repoURL, "."},
		{"sparse-checkout", "set", printerDir},
	} {
		cmd := exec.Command("git", append([]string{"-c", "advice.detachedHead=false"}, args...)...)
		cmd.Dir, cmd.Stderr = repo, os.Stderr

		if err := cmd.Run(); err != nil {
			log.Fatalf("git %s: %v", strings.Join(args, " "), err)
		}
	}

	clone := os.DirFS(repo)

	// Glob returns the names in order.
	names, err := fs.Glob(clone, printerDir+"/*.json")
	if err != nil {
		log.Fatal(err)
	}

	files := map[string][]byte{}

	for _, name := range names {
		if files[name], err = fs.ReadFile(clone, name); err != nil {
			log.Fatal(err)
		}
	}

	if err := os.RemoveAll(repo); err != nil {
		log.Fatal(err)
	}

	// model_gen.go.
	versionKey := regexp.MustCompile(`^\d\d\.\d\d\.\d\d\.\d\d$`)
	// The keys beside "print" that are read, which Bambu Studio's other readers
	// take from the base version only.
	topKeys := []string{
		"display_name", "sn_prefix", "use_ams_type", "printer_series", "printer_modes",
		"auto_cali_not_support_filaments", "tool_head_display_names",
	}
	merged := map[string]printerFile{}
	seen := map[string]bool{}

	var unsupported []string

	for _, name := range names {
		var versions map[string]any
		if err := json.Unmarshal(files[name], &versions); err != nil {
			log.Fatalf("%s: %v", name, err)
		}

		// What is not a printer file, such as the list of refused filaments, has
		// no base version.
		if _, ok := versions[baseVersion]; !ok {
			continue
		}

		id := strings.TrimSuffix(path.Base(name), ".json")
		if !slices.ContainsFunc(printers, func(ids []string) bool { return slices.Contains(ids, id) }) {
			unsupported = append(unsupported, id)

			continue
		}

		all := map[string]any{}

		for _, version := range slices.Sorted(maps.Keys(versions)) {
			fields, ok := versions[version].(map[string]any)
			if !ok || !versionKey.MatchString(version) {
				log.Fatalf("%s: %q is not a version with fields", name, version)
			}

			if version == baseVersion {
				merge(all, fields)

				continue
			}

			for _, key := range topKeys {
				if _, ok := fields[key]; ok {
					log.Fatalf("%s: version %s changes %s, which is read from %s only", name, version, key, baseVersion)
				}
			}

			if change, ok := fields["print"]; ok {
				merge(all, map[string]any{"print": change})
			}
		}

		for k := range all {
			seen[k] = true
		}

		if fields, ok := all["print"].(map[string]any); ok {
			for k := range fields {
				seen[k] = true
			}
		}

		whole, err := json.Marshal(all)
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}

		var f printerFile
		if err := json.Unmarshal(whole, &f); err != nil {
			log.Fatalf("%s: %v", name, err)
		}

		merged[id] = f
	}

	for _, key := range optionalKeys {
		if !seen[key] {
			log.Fatalf("no printer file has %s", key)
		}
	}

	var b bytes.Buffer

	fmt.Fprintf(&b, `// Code generated by go run ./internal/gen; DO NOT EDIT.

// What resources/printers/<id>.json of Bambu Studio %s says about the
// models, the versions of a file applied over each other
// (https://github.com/bambulab/BambuStudio, AGPL-3.0). Only names and numbers
// are taken, no code, comment or file of Bambu Studio.

package bambu

// studio is what Bambu Studio's file of each model says, by model id.
var studio = map[string]studioModel{
`, tag)

	for _, ids := range printers {
		// The fields of the entry, one to a line, those with a zero value left out.
		var entry string

		for i, id := range ids {
			f, found := merged[id]
			if !found {
				log.Fatalf("%s has no printer file of %s in %s", tag, id, printerDir)
			}

			p := f.Print
			name, named := strings.CutPrefix(f.DisplayName, "Bambu Lab ")

			required := map[string]bool{
				"support_bed_leveling": p.BedLeveling != nil, "support_chamber": p.Chamber != nil,
				"support_chamber_temp_edit": p.ChamberEdit != nil, "support_aux_fan": p.AuxFan != nil,
				"support_chamber_fan": p.ChamberFan != nil, "support_ai_monitoring": p.AIMonitoring != nil,
				"support_first_layer_inspect": p.FirstLayer != nil, "support_prompt_sound": p.PromptSound != nil,
				"support_lidar_calibration": p.Lidar != nil, "support_auto_flow_calibration": p.AutoFlow != nil,
			}
			for _, key := range slices.Sorted(maps.Keys(required)) {
				if !required[key] {
					log.Fatalf("%s: no %s", id, key)
				}
			}

			switch {
			case !named || name == "":
				log.Fatalf("%s: display_name %q", id, f.DisplayName)
			case len(f.SerialPrefix) != 3:
				log.Fatalf("%s: sn_prefix %q", id, f.SerialPrefix)
			case f.UseAMSType != "f1" && f.UseAMSType != "generic":
				log.Fatalf("%s: use_ams_type %q", id, f.UseAMSType)
			case !slices.Contains([]string{"series_n", "series_p1p", "series_x1", "series_o"}, f.PrinterSeries):
				log.Fatalf("%s: printer_series %q", id, f.PrinterSeries)
			case len(p.NozzleTempRange) != 2 || p.NozzleTempRange[0] != 0 || p.NozzleTempRange[1] <= 0:
				log.Fatalf("%s: nozzle_temp_range %v", id, p.NozzleTempRange)
			case len(p.Ipcam.Resolutions) == 0:
				log.Fatalf("%s: no ipcam.resolution_supported", id)
			case *p.BedLeveling < 0 || *p.BedLeveling > 2:
				log.Fatalf("%s: support_bed_leveling %d", id, *p.BedLeveling)
			// One trait stands for both, so they have to agree.
			case (*p.BedLeveling == 2) != *p.AutoFlow:
				log.Fatalf("%s: support_bed_leveling %d and support_auto_flow_calibration %v", id, *p.BedLeveling, *p.AutoFlow)
			}

			for _, v := range p.Ipcam.Resolutions {
				if v != "720p" && v != "1080p" {
					log.Fatalf("%s: resolution %q", id, v)
				}
			}

			for _, v := range f.PrinterModes {
				if v != "fdm" && v != "laser" && v != "cut" {
					log.Fatalf("%s: printer_modes %q", id, v)
				}
			}

			bed := 0

			switch {
			case p.BedTempRange != nil:
				if len(p.BedTempRange) != 2 || p.BedTempRange[0] != 0 || p.BedTempRange[1] <= 0 ||
					p.BedTempLimit != nil && *p.BedTempLimit != p.BedTempRange[1] {
					log.Fatalf("%s: bed_temp_range %v", id, p.BedTempRange)
				}

				bed = p.BedTempRange[1]
			case p.BedTempLimit != nil:
				bed = *p.BedTempLimit
			}

			if (bed <= 0) != slices.Contains(noBedRange, id) {
				log.Fatalf("%s: a highest bed temperature of %d is not expected", id, bed)
			}

			extruders := 1
			if p.ExtruderCount != nil {
				extruders = *p.ExtruderCount
			}

			if extruders < 1 || extruders > 2 || (extruders == 2) != (f.ToolHeadDisplayNames != nil) {
				log.Fatalf("%s: %d extruders with %d tool head names", id, extruders, len(f.ToolHeadDisplayNames))
			}

			var names [2]string

			if extruders == 2 {
				for i := range names {
					for _, v := range f.ToolHeadDisplayNames[strconv.Itoa(i)].Extruder {
						if word, ok := strings.CutSuffix(v, " extruder"); ok && word == strings.ToLower(word) {
							names[i] = word
						}
					}

					if names[i] == "" {
						log.Fatalf("%s: no name of extruder %d", id, i)
					}
				}
			}

			var fields strings.Builder

			fmt.Fprintf(&fields, "name: %q,\nserialPrefix: %q,\n", name, f.SerialPrefix)
			fmt.Fprintf(&fields, "maxNozzleTemp: %d,\n", p.NozzleTempRange[1])

			if bed > 0 {
				fmt.Fprintf(&fields, "maxBedTemp: %d,\n", bed)
			}

			if *p.ChamberEdit {
				r := p.ChamberEditRange
				if len(r) != 2 || r[0] < 0 || r[1] <= r[0] {
					log.Fatalf("%s: support_chamber_temp_edit_range %v", id, r)
				}

				if r[0] > 0 {
					fmt.Fprintf(&fields, "chamberHeater: TemperatureRange{Min: %d, Max: %d},\n", r[0], r[1])
				} else {
					fmt.Fprintf(&fields, "chamberHeater: TemperatureRange{Max: %d},\n", r[1])
				}
			}

			fmt.Fprintf(&fields, "extruders: %d,\n", extruders)

			if extruders == 2 {
				fmt.Fprintf(&fields, "extruderNames: %#v,\n", names)
			}

			fmt.Fprintf(&fields, "resolutions: %#v,\n", p.Ipcam.Resolutions)

			if f.NoFlowCalibration != nil {
				fmt.Fprintf(&fields, "noFlowCalibration: %#v,\n", f.NoFlowCalibration)
			}

			for _, trait := range []struct {
				field string
				has   bool
			}{
				// A chamber whose temperature is not shown has no real sensor.
				{"chamberSensor", *p.Chamber && (p.ChamberDisplay == nil || *p.ChamberDisplay)},
				{"auxFan", *p.AuxFan},
				{"chamberFan", *p.ChamberFan},
				{"aiMonitor", *p.AIMonitoring},
				{"firstLayer", *p.FirstLayer},
				{"promptSound", *p.PromptSound},
				{"lidar", *p.Lidar},
				{"nozzleOffset", p.NozzleOffset},
				{"highTempBed", p.HighTempBed},
				{"clumpPosition", p.ClumpPosition},
				{"amsLite", f.UseAMSType == "f1"},
				{"autoCalibration", *p.AutoFlow},
				{"otherModes", slices.Contains(f.PrinterModes, "laser") || slices.Contains(f.PrinterModes, "cut")},
				{"printsInCutMode", p.PrintsInCutMode},
				{"seriesO", f.PrinterSeries == "series_o"},
			} {
				if trait.has {
					fmt.Fprintf(&fields, "%s: true,\n", trait.field)
				}
			}

			switch {
			case i == 0:
				entry = fields.String()
			case entry != fields.String():
				log.Fatalf("the files of %s and %s differ:\n%s\n%s", ids[0], id, entry, fields.String())
			}
		}

		fmt.Fprintf(&b, "%q: {\n%s},\n", ids[0], entry)
	}

	b.WriteString("}\n")

	table, err := format.Source(b.Bytes())
	if err != nil {
		log.Fatal(err)
	}

	if err := os.WriteFile("model_gen.go", table, 0o644); err != nil {
		log.Fatal(err)
	}

	log.Printf("model ids of Bambu Studio %s without an entry in printers: %v", tag, unsupported)
}
