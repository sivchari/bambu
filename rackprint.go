package bambu

// Starting a print on a printer with a nozzle rack. A print that names a wrong
// hotend was reported to start in the air
// (https://github.com/maziggy/bambuddy/issues/2800, H2C), so whatever is not
// certain is refused. The checks and the get_auto_nozzle_mapping request follow
// Bambu Studio (SelectMachine.cpp and DevMappingNozzle.cpp of its GUI).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
)

// RackSlicing is what a sliced plate asks of the hotends of a printer with a
// nozzle rack. All of it comes from the sliced file, never from the printer.
type RackSlicing struct {
	// Filaments lists every filament the plate uses.
	Filaments []SlicedFilament
	// Changes is the order in which the plate loads filaments, as project
	// filament numbers.
	Changes []int
	// DynamicNozzleMap reports a plate that moves filaments between nozzles
	// while it prints, and MixedDiameters one for nozzles of several
	// diameters. Both are refused.
	DynamicNozzleMap bool
	MixedDiameters   bool
}

// SlicedFilament is one filament of a plate and the nozzle it was sliced for.
type SlicedFilament struct {
	// Number is the project filament, from 1: its source is
	// PrintJob.Filaments[Number-1].
	Number int
	// Extruder is numbered as [Nozzle.Extruder]: 0 the only or the right one,
	// 1 the left one.
	Extruder int
	// Nozzle is the sliced file's id of the nozzle (group_id).
	Nozzle   int
	Diameter float64
	Flow     Flow
}

// RackAssignment is the hotend that prints one filament.
type RackAssignment struct {
	Filament int
	Slot     Slot
	// Hotend is the nozzle id, as [Hotend.ID].
	Hotend       int
	RackPosition int
	Diameter     float64
	Flow         Flow
	Material     string
}

// RackPlan is a print on a printer with a nozzle rack that passed every check.
// Only [Client.PlanRackPrint] makes one, so that the nozzle ids of a print
// cannot be made up by a caller. It starts one print.
//
// Nobody has tried it on a printer, and its form may change.
type RackPlan struct {
	client  *Client
	job     PrintJob
	slicing RackSlicing
	// mapping is the printer's own answer, nil where none is sent.
	mapping     []int
	assignments []RackAssignment
	// basis is what of the printer the checks were made against.
	basis string
	used  atomic.Bool
}

// Assignments returns the hotend of every filament, in filament order.
func (p *RackPlan) Assignments() []RackAssignment { return slices.Clone(p.assignments) }

// Start prints what was planned, once, on the client that made the plan: one of
// [Client.DryRun] starts nothing.
//
// It fails as [Client.StartPrint] does, and with [ErrRackCheck] when the printer
// changed since the plan.
func (p *RackPlan) Start(ctx context.Context) error { return p.client.startPrint(ctx, p.job, p) }

// PlanRackPrint checks a print on a printer with a nozzle rack against the
// printer as it is now and, where the printer has to choose hotends, asks it
// which. Nothing is started: [RackPlan.Start] does that.
//
// On a P3C the filament of every slot the plate uses has to be in the hotend
// that the slot feeds already.
//
// It fails with [ErrRackCheck], naming the reason, when anything is uncertain,
// with [ErrUnsupported] on a printer without a rack, with a [CommandError] when
// the printer does not answer or refuses, and as [Client.StartPrint] does for a
// job that the printer is not set up to print.
//
// Nobody has tried it on a printer and its form may change, so it fails with
// [ErrUntried] unless job.AllowUntried is set.
func (c *Client) PlanRackPrint(ctx context.Context, job PrintJob, slicing RackSlicing) (*RackPlan, error) {
	if !c.model.Known() {
		return nil, errUnknownModel
	}

	kind, err := c.rackKind()
	if err != nil {
		return nil, err
	}

	if err := c.validate(c.latest(), job); err != nil {
		return nil, err
	}

	if !job.AllowUntried {
		return nil, errUntriedRack
	}

	job.Filaments = slices.Clone(job.Filaments)
	slicing.Filaments = slices.SortedFunc(slices.Values(slicing.Filaments), func(a, b SlicedFilament) int {
		return a.Number - b.Number
	})
	slicing.Changes = slices.Clone(slicing.Changes)

	if _, err := c.Refresh(ctx); err != nil {
		return nil, err
	}

	status := c.latest()

	choice, err := chooseHotends(c.model, kind, status, job.Filaments, slicing)
	if err != nil {
		return nil, err
	}

	plan := &RackPlan{client: c, job: job, slicing: slicing, assignments: choice.assignments, basis: choice.basis}

	if !choice.ask {
		return plan, nil
	}

	request, err := mappingRequest(status, job, slicing)
	if err != nil {
		return nil, err
	}

	reply, err := c.exchange(ctx, "print", request, &waiter{command: "get_auto_nozzle_mapping", asks: true}, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: the printer gave no nozzle mapping: %w", ErrRackCheck, err)
	}

	// The answer describes the printer it was asked about.
	if after, err := chooseHotends(c.model, kind, c.latest(), job.Filaments, slicing); err != nil || after.basis != choice.basis {
		return nil, errors.Join(rackErrorf("the printer changed while it was asked for the nozzle mapping; try again"), err)
	}

	if plan.mapping, plan.assignments, err = readMapping(reply, status.rack, job.Filaments, slicing); err != nil {
		return nil, err
	}

	return plan, nil
}

// startRackPrint sends the job of a plan after checking that nothing the plan
// rests on has changed.
func (c *Client) startRackPrint(ctx context.Context, plan *RackPlan) error {
	if plan == nil {
		return fmt.Errorf("%w: a print on a printer with a nozzle rack needs a plan from PlanRackPrint; "+
			"without one, start it from Bambu Studio", ErrUnsupported)
	}

	kind, err := c.rackKind()
	if err != nil {
		return err
	}

	if !plan.used.CompareAndSwap(false, true) {
		return fmt.Errorf("%w: a rack plan starts one print; make a new one", ErrInvalidArgument)
	}

	if _, err := c.Refresh(ctx); err != nil {
		return err
	}

	job, status := plan.job, c.latest()

	choice, err := chooseHotends(c.model, kind, status, job.Filaments, plan.slicing)
	if err != nil {
		return err
	}

	if choice.basis != plan.basis {
		return rackErrorf("the printer changed since the print was planned; plan it again")
	}

	mapping, useAMS := rackAMSMapping(status, job.Filaments)
	fields := c.projectFile(status, job, mapping, job.Filaments, useAMS)

	if plan.mapping != nil {
		fields["nozzle_mapping"] = plan.mapping
	}

	return c.send(ctx, "print", "project_file", fields)
}

// rackKind returns the kind of rack the configured model has.
func (c *Client) rackKind() (RackKind, error) {
	bySerial, known := ModelBySerial(c.serial)

	switch {
	case !c.model.NozzleRack || (known && bySerial.ID != c.model.ID):
		return RackUnknown, fmt.Errorf("%w: model %s with this serial number is not known to have a nozzle rack",
			ErrUnsupported, c.model.Name)
	case c.model.Extruders > 1:
		return RackSwapping, nil
	default:
		return RackDirect, nil
	}
}

// rackErrorf returns an [ErrRackCheck] with the reason that format and args give.
func rackErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRackCheck, fmt.Sprintf(format, args...))
}

// hotendChoice is which hotends a status settles for a plate.
type hotendChoice struct {
	// assignments are set when no hotend is left for the printer to choose.
	assignments []RackAssignment
	// ask is set when the printer has to choose.
	ask bool
	// basis is what of the status the choice rests on.
	basis string
}

// chooseHotends returns the hotends a plate prints with as far as the status
// settles them, and refuses a print that the status does not allow.
func chooseHotends(m Model, kind RackKind, s *snapshot, sources []Slot, slicing RackSlicing) (hotendChoice, error) {
	var choice hotendChoice

	if err := s.validateRack(kind); err != nil {
		return choice, err
	}

	if err := slicing.validate(kind, sources); err != nil {
		return choice, err
	}

	type source struct {
		Slot     Slot
		Tray     Tray
		Extruder *int
	}

	var read []source

	for _, f := range slicing.Filaments {
		slot := sources[f.Number-1]

		tray, extruder, err := reportedSlot(s, slot)
		if err != nil {
			return choice, err
		}

		// Whether the tray is in use bears on no choice, so it is not of the basis.
		tray.InUse = false
		read = append(read, source{slot, tray, extruder})

		var chosen hotend

		switch {
		case kind == RackDirect:
			chosen, err = boundHotend(s.rack, slot, f)

			// Only the built-in unit is known to need this, but it is asked of
			// every slot: the reporter's P3C could not use its other AMS units
			// (https://github.com/maziggy/bambuddy/issues/3737#issuecomment-7218898824).
			if err == nil && modelTraits(m).printsLoadedOnly {
				switch {
				case chosen.snow < 0:
					err = rackErrorf("the printer does not say which filament the hotend of filament %d's slot holds; "+
						"a P3C prints only what is loaded already", f.Number)
				case chosen.snow != slot.Unit()<<8|slot.Tray():
					err = rackErrorf("the filament of filament %d's slot is not in its hotend; "+
						"load it on the printer, then plan the print again", f.Number)
				}
			}
		case extruder == nil || *extruder != f.Extruder:
			side := "right"
			if f.Extruder == 1 {
				side = "left"
			}

			err = rackErrorf("filament %d was sliced for the %s nozzle, but it is not known that its slot feeds that one",
				f.Number, side)
		case f.Extruder == 1:
			chosen, err = fixedHotend(s.rack, f)
		default:
			// The printer chooses among the hotends, so one of them has to fit.
			if !slices.ContainsFunc(s.rack.hotends, func(h hotend) bool { return h.ID != HotendIDFixed && misfit(h, f) == "" }) {
				return choice, rackErrorf("no hotend on the print head or in the rack is a %g mm %s one that "+
					"the printer has confirmed, for filament %d", f.Diameter, f.Flow, f.Number)
			}

			choice.ask = true

			continue
		}

		if err != nil {
			return choice, err
		}

		choice.assignments = append(choice.assignments, RackAssignment{
			Filament: f.Number, Slot: slot, Hotend: chosen.ID, RackPosition: chosen.RackPosition,
			Diameter: chosen.Diameter, Flow: chosen.Flow, Material: chosen.Material,
		})
	}

	// The printer names the hotends of the whole plate, the left one included.
	if choice.ask {
		choice.assignments = nil
	}

	rack := s.rack

	basis, err := json.Marshal([]any{
		s.State, s.Rack, rack.supported, rack.positions, rack.calibrated, rack.target, s.obstacle, rack.feeders, read,
	})
	if err != nil {
		return choice, fmt.Errorf("bambu: encode the printer's state: %w", err)
	}

	choice.basis = string(basis)

	return choice, nil
}

// validateRack refuses a printer that cannot print from its rack now, whatever
// the plate.
func (s *snapshot) validateRack(kind RackKind) error {
	rack := s.rack

	switch {
	case !s.Complete:
		return rackErrorf("the printer sent only part of its status")
	case rack == nil || !rack.supported:
		return rackErrorf("the printer does not report its nozzle rack")
	case rack.Kind != kind:
		return rackErrorf("the printer reports a %s nozzle rack, but its model has a %s one", rack.Kind, kind)
	case s.State != StateIdle && s.State != StateFinish && s.State != StateFailed:
		return rackErrorf("the printer is %q; a print is started only when it is idle, finished or failed", s.State)
	case s.obstacle != "":
		return rackErrorf("the printer cannot start now: %s", s.obstacle)
	case rack.State == nil || *rack.State != 0:
		return rackErrorf("the printer does not report that its nozzle rack is at rest")
	case rack.Reading:
		return rackErrorf("the printer is reading its hotends; try again when it has finished")
	}

	if kind == RackSwapping {
		// Every place and the print head taken leaves no room to change.
		occupied, head := 0, false
		for _, h := range rack.hotends {
			switch {
			case h.Installed && h.ID == HotendIDHead:
				head = true
			case h.Installed && h.ID >= hotendRackBase:
				occupied++
			}
		}

		if head && occupied >= rack.positions {
			return rackErrorf("the print head and the whole nozzle rack hold hotends; remove at least one hotend")
		}

		return nil
	}

	switch {
	case !slices.ContainsFunc(rack.hotends, func(h hotend) bool { return h.Installed }):
		return rackErrorf("no hotend is installed")
	case slices.ContainsFunc(rack.hotends, func(h hotend) bool { return h.lost }):
		return rackErrorf("a place of the nozzle rack has lost its tool; check the rack")
	case rack.calibrated&(1<<min(rack.positions, 63)-1) == 0:
		return rackErrorf("no place of the nozzle rack is calibrated for docking")
	}

	return nil
}

// Numbers of filaments are limited by the mapping arrays.
const maxFilaments = 32

// validate refuses a plate that cannot be printed from these sources.
func (slicing RackSlicing) validate(kind RackKind, sources []Slot) error {
	switch {
	case slicing.DynamicNozzleMap:
		return rackErrorf("the plate was sliced with a dynamic nozzle map; print it from Bambu Studio")
	case slicing.MixedDiameters:
		return rackErrorf("the plate was sliced for nozzles of different diameters")
	case len(slicing.Filaments) == 0:
		return rackErrorf("the file does not say which filaments the plate uses")
	case len(sources) > maxFilaments:
		return rackErrorf("the file has more than %d filaments", maxFilaments)
	}

	used := map[int]bool{}

	for _, f := range slicing.Filaments {
		switch {
		case f.Number < 1 || f.Number > len(sources) || used[f.Number]:
			return rackErrorf("the filament numbers of the file and of the job do not agree")
		case sources[f.Number-1].Kind() == SlotUnused:
			return rackErrorf("filament %d has no source", f.Number)
		case f.Extruder != 0 && (f.Extruder != 1 || kind != RackSwapping):
			return rackErrorf("filament %d was sliced for an extruder this printer does not have", f.Number)
		case f.Nozzle < 0:
			return rackErrorf("the file does not say which nozzle prints filament %d", f.Number)
		case f.Diameter <= 0 || !f.Flow.known():
			return rackErrorf("the file does not say the diameter and flow of the nozzle of filament %d", f.Number)
		// Negated, so that a diameter that is not a number is refused too.
		case !(math.Abs(f.Diameter-slicing.Filaments[0].Diameter) < 0.001):
			return rackErrorf("the plate was sliced for nozzles of different diameters")
		}

		used[f.Number] = true
	}

	for i, source := range sources {
		if source.Kind() != SlotUnused && !used[i+1] {
			return rackErrorf("a source is given for filament %d, which the plate does not use", i+1)
		}
	}

	changed := map[int]bool{}

	for _, number := range slicing.Changes {
		if !used[number] {
			return rackErrorf("the file's order of filament changes does not agree with its filaments")
		}

		changed[number] = true
	}

	if len(changed) != len(used) {
		return rackErrorf("the file does not record the order of filament changes")
	}

	return nil
}

// reportedSlot returns what the printer reports for a source and, when known,
// the extruder it feeds.
func reportedSlot(s *snapshot, slot Slot) (Tray, *int, error) {
	// A direct rack has an external holder for every place, others two.
	kind := slot.Kind()
	if kind == SlotExternal || kind == SlotHolder && s.Rack.Kind == RackDirect {
		for _, t := range s.ExternalSpools {
			if t.Slot == slot {
				extruder := externalMain - slot.Unit()

				return t, &extruder, nil
			}
		}
	}

	for _, unit := range s.AMS {
		if unit.ID != slot.Unit() {
			continue
		}

		// Only the units that project_file can address are used.
		if !(kind == SlotAMS || kind == SlotAMSHT || s.rack.feederTray(slot) >= 0) {
			break
		}

		for _, t := range unit.Trays {
			if t.Slot != slot {
				continue
			}

			if !t.Present && !t.Loaded {
				return Tray{}, nil, rackErrorf("slot %d of AMS %d is empty", slot.Tray()+1, slot.Unit())
			}

			return t, unit.Extruder, nil
		}
	}

	return Tray{}, nil, rackErrorf("the printer reports no usable slot with ams_id %d and slot_id %d", slot.Unit(), slot.Tray())
}

// misfit says why a hotend cannot print a filament, nothing when it can.
func misfit(h hotend, f SlicedFilament) string {
	switch {
	case !h.Installed:
		return "it is empty"
	case len(h.Problems) > 0:
		words := make([]string, len(h.Problems))
		for i, p := range h.Problems {
			words[i] = p.String()
		}

		return strings.Join(words, "; ")
	case !h.toolhead:
		return HotendNotNozzle.String()
	case !(math.Abs(h.Diameter-f.Diameter) < 0.001):
		return fmt.Sprintf("it has a %g mm nozzle, the plate was sliced for %g mm", h.Diameter, f.Diameter)
	case !h.Flow.known() || h.Flow != f.Flow:
		return fmt.Sprintf("its flow type is %q, the plate was sliced for %q", h.Flow, f.Flow)
	default:
		return ""
	}
}

// boundHotend returns the hotend that a slot of a direct rack feeds.
func boundHotend(rack *rackState, slot Slot, f SlicedFilament) (hotend, error) {
	var found []hotend

	for _, h := range rack.hotends {
		if slices.Contains(h.FedBy, slot) {
			found = append(found, h)
		}
	}

	if len(found) != 1 {
		return hotend{}, rackErrorf("it is not known which single hotend the slot of filament %d feeds", f.Number)
	}

	h := found[0]
	if reason := misfit(h, f); reason != "" {
		return hotend{}, rackErrorf("the hotend of filament %d's slot does not fit: %s", f.Number, reason)
	}

	if h.RackPosition < 1 || h.RackPosition > rack.positions || rack.calibrated&(1<<(h.RackPosition-1)) == 0 {
		return hotend{}, rackErrorf("the hotend of filament %d's slot has no place in the rack that is calibrated for docking", f.Number)
	}

	return h, nil
}

// fixedHotend returns the left hotend of a swapping rack.
func fixedHotend(rack *rackState, f SlicedFilament) (hotend, error) {
	i := slices.IndexFunc(rack.hotends, func(h hotend) bool { return h.ID == HotendIDFixed })
	if i < 0 {
		return hotend{}, rackErrorf("the printer does not report its left hotend")
	}

	h := rack.hotends[i]
	if reason := misfit(h, f); reason != "" {
		return hotend{}, rackErrorf("the left hotend cannot print filament %d: %s", f.Number, reason)
	}

	if !h.knownMaterial {
		return hotend{}, rackErrorf("the printer does not report the material of its left nozzle")
	}

	return h, nil
}

// The values of the mapping request that are not about filaments or hotends.
const (
	// Entries of ams_mapping without a filament.
	noSource = 0xFFFF
	// Automatic pressure advance, the default of Bambu Studio's switch.
	automaticPressureAdvance = 0
)

// mappingRequest builds get_auto_nozzle_mapping as Bambu Studio does for a
// static nozzle map. It names the material and colour of each tray, not those
// of the file.
func mappingRequest(s *snapshot, job PrintJob, slicing RackSlicing) (object, error) {
	rack := s.rack
	highest := slicing.Filaments[len(slicing.Filaments)-1].Number

	// filament_seq holds the first use of each filament in the order of changes.
	sequence := slices.Repeat([]int{-1}, highest+1)
	for i, number := range slicing.Changes {
		if sequence[number] == -1 {
			sequence[number] = i
		}
	}

	ams := slices.Repeat([]int{noSource}, maxFilaments+1)

	var filaments []object

	for _, f := range slicing.Filaments {
		slot := job.Filaments[f.Number-1]
		ams[f.Number] = slot.Unit()<<8 | slot.Tray()

		tray, _, err := reportedSlot(s, slot)
		if err != nil {
			return nil, err
		}

		direction := 2
		if f.Extruder == 1 {
			direction = 1
		}

		filaments = append(filaments, object{
			"id": f.Number, "direction": direction, "group": f.Nozzle,
			"nozzle_d": fmt.Sprintf("%.2f", f.Diameter), "nozzle_v": f.Flow,
			"cate": tray.FilamentID, "color": tray.Color,
		})
	}

	var hotends []object

	for _, h := range rack.hotends {
		if !h.Installed || h.abnormal || !listed(h.ID) {
			continue
		}

		position := h.ID
		if h.ID == HotendIDHead && rack.target != nil {
			position = *rack.target
		}

		hotends = append(hotends, object{
			"pos": position, "nozzle_d": fmt.Sprintf("%.2f", h.Diameter), "nozzle_v": h.requestFlow,
			"wear": h.Wear, "cate": h.FilamentID, "color": h.Color,
		})
	}

	return object{
		"calibration":              int(job.FlowCalibration),
		"extrude_cali_manual_mode": automaticPressureAdvance,
		"filament_seq":             sequence,
		"ams_mapping":              ams,
		"fila_info":                filaments,
		"nozzle_info":              hotends,
	}, nil
}

// listed reports whether a nozzle id is one a request can name.
func listed(id int) bool {
	return id == HotendIDHead || id == HotendIDFixed || (id >= hotendRackBase && id < 2*hotendRackBase)
}

// readMapping checks the printer's answer and returns it unchanged, together
// with the hotend it names for every filament. It never computes or corrects an
// id.
func readMapping(reply object, rack *rackState, sources []Slot, slicing RackSlicing) ([]int, []RackAssignment, error) {
	if errno, ok := reply["errno"]; ok && num(errno) != 0 {
		return nil, nil, rackErrorf("the printer reports error %q for the nozzle mapping", str(errno))
	}

	if version, ok := reply["version"]; ok && num(version) != 0 {
		return nil, nil, rackErrorf("the nozzle mapping has version %q, which is not the one asked for", str(version))
	}

	mapping, err := mappingArray(reply["mapping"])
	if err != nil {
		return nil, nil, err
	}

	named := namedHotends(rack)
	used := map[int]bool{}
	chosen := map[int]int{} // sliced nozzle to hotend id

	var assignments []RackAssignment

	for _, f := range slicing.Filaments {
		used[f.Number-1] = true

		if f.Number > len(mapping) {
			return nil, nil, rackErrorf("the nozzle mapping %v has no entry for filament %d", mapping, f.Number)
		}

		id := mapping[f.Number-1]

		switch {
		case id == -1:
			return nil, nil, rackErrorf("the printer found no hotend for filament %d (mapping %v)", f.Number, mapping)
		case f.Extruder == 1 && id != HotendIDFixed:
			return nil, nil, rackErrorf("filament %d was sliced for the left hotend, but the printer's answer names %d (mapping %v)",
				f.Number, id, mapping)
		case f.Extruder == 0 && id != HotendIDHead && (id < hotendRackBase || id >= hotendRackBase+rack.positions):
			return nil, nil, rackErrorf("filament %d was sliced for the right nozzle, but the printer's answer names %d (mapping %v)",
				f.Number, id, mapping)
		}

		found := named[id]
		if len(found) != 1 {
			return nil, nil, rackErrorf("the printer's status does not show which single hotend %d is (mapping %v)", id, mapping)
		}

		h := found[0]
		if reason := misfit(h, f); reason != "" {
			return nil, nil, rackErrorf("the printer chose hotend %d for filament %d, but %s", id, f.Number, reason)
		}

		if previous, ok := chosen[f.Nozzle]; ok && previous != id {
			return nil, nil, rackErrorf("the printer's answer gives one nozzle of the slice two hotends (mapping %v)", mapping)
		}

		chosen[f.Nozzle] = id

		position := h.RackPosition
		if id >= hotendRackBase {
			position = id - hotendRackBase + 1
		}

		assignments = append(assignments, RackAssignment{
			Filament: f.Number, Slot: sources[f.Number-1], Hotend: id, RackPosition: position,
			Diameter: h.Diameter, Flow: h.Flow, Material: h.Material,
		})
	}

	for i, id := range mapping {
		if !used[i] && id != -1 {
			return nil, nil, rackErrorf("the printer's answer names a hotend for filament %d, which the plate does not use (mapping %v)",
				i+1, mapping)
		}
	}

	return mapping, assignments, nil
}

// mappingArray reads the mapping of a reply: at most one whole number for each
// filament a printer can have.
func mappingArray(v any) ([]int, error) {
	values := list(v)
	if len(values) == 0 {
		return nil, rackErrorf("the printer's answer has no nozzle mapping")
	}

	out := make([]int, len(values))

	for i, value := range values {
		f, ok := value.(float64)
		if !ok || f != math.Trunc(f) || f < -1 || f > 0xFF {
			return nil, rackErrorf("the printer's answer is not a list of nozzle ids")
		}

		out[i] = int(f)
	}

	// Like Bambu Studio, no more than one entry per possible filament is sent.
	if len(out) > maxFilaments {
		if slices.ContainsFunc(out[maxFilaments:], func(id int) bool { return id != -1 }) {
			return nil, rackErrorf("the printer's answer has more entries than there can be filaments")
		}

		out = out[:maxFilaments]
	}

	return out, nil
}

// namedHotends maps the nozzle ids a reply may use to the hotends of the
// request.
func namedHotends(rack *rackState) map[int][]hotend {
	out := map[int][]hotend{}

	for _, h := range rack.hotends {
		if !h.Installed || h.abnormal || !listed(h.ID) {
			continue
		}

		out[h.ID] = append(out[h.ID], h)

		// The hotend on the head is also named by the place it belongs to.
		if h.ID == HotendIDHead && rack.target != nil && *rack.target >= hotendRackBase {
			out[*rack.target] = append(out[*rack.target], h)
		}
	}

	return out
}

// rackAMSMapping returns the ams_mapping of project_file and use_ams, as Bambu
// Studio computes them for a printer with a nozzle rack. The sources have been
// checked before.
func rackAMSMapping(s *snapshot, sources []Slot) (mapping []int, useAMS bool) {
	for _, source := range sources {
		switch {
		case source.Kind() == SlotUnused || source.Kind() == SlotExternal:
			mapping = append(mapping, -1)

			continue
		case source.Kind() == SlotAMS || source.Kind() == SlotAMSHT:
			mapping = append(mapping, source.globalTray())
		case s.rack.feederTray(source) >= 0:
			mapping = append(mapping, s.rack.feederTray(source))
		default: // another external holder of a direct rack
			mapping = append(mapping, source.Unit())
		}

		useAMS = len(s.AMS) > 0
	}

	return mapping, useAMS
}
