package bambu

// The meaning of the report fields follows Bambu Studio (DevNozzleSystem.cpp,
// DevNozzleRack.cpp and DevFilaSystem.cpp of its GUI).

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// RackKind is how a printer with a nozzle rack brings a hotend to a filament.
type RackKind int

// Rack kinds.
const (
	RackUnknown RackKind = iota
	// RackSwapping puts a hotend of the rack on the right extruder, next to a
	// fixed left one (H2C). The printer chooses the hotend.
	RackSwapping
	// RackDirect gives every hotend its own filament path, so the slot a
	// filament comes from decides its hotend (H3C, P3C).
	RackDirect
)

// String returns "swapping", "direct" or "unknown".
func (k RackKind) String() string {
	switch k {
	case RackSwapping:
		return "swapping"
	case RackDirect:
		return "direct"
	case RackUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// Flow is the flow class of a hotend or of the nozzle a filament was
// sliced for, spelled as sliced files spell it.
type Flow string

// Flow classes. The empty value means unknown.
const (
	FlowStandard    Flow = "Standard"
	FlowHigh        Flow = "High Flow"
	FlowTPUHigh     Flow = "TPU High Flow"
	FlowTPU285      Flow = "TPU285"
	FlowE3DHigh     Flow = "E3D High Flow"
	flowUnspecified Flow = ""
)

func (f Flow) known() bool {
	switch f {
	case FlowStandard, FlowHigh, FlowTPUHigh, FlowTPU285, FlowE3DHigh:
		return true
	case flowUnspecified:
		return false
	default:
		return false
	}
}

// Nozzle ids of hotends, as reports and print requests number them. A hotend
// in the rack has 16 plus its position counted from 0.
const (
	// HotendIDHead is the hotend on the only or the right extruder.
	HotendIDHead = 0
	// HotendIDFixed is the fixed left hotend of a swapping rack.
	HotendIDFixed = 1

	hotendRackBase = 16
	// swappingPositions is the number of places in the rack of an H2C.
	swappingPositions = 6
)

// Rack is the state of a printer's nozzle rack and of its hotends.
type Rack struct {
	Kind RackKind
	// State is the rack's own state, 0 when it is at rest; nil when the printer
	// does not report it.
	State *int
	// Reading reports that the printer is reading the data of its hotends.
	Reading bool
	// Hotends are those the printer lists, ordered by nozzle id.
	Hotends []Hotend
}

// Hotend is one hotend of a printer with a nozzle rack.
type Hotend struct {
	// ID is the nozzle id: [HotendIDHead], [HotendIDFixed] or 16 and above for
	// one in the rack.
	ID int
	// RackPosition is the place in the rack that belongs to the hotend, counted
	// from 1; 0 when none is known.
	RackPosition int
	// Installed reports that a hotend is there.
	Installed bool
	// Diameter is in millimetres, zero when not reported.
	Diameter float64
	// Flow is empty when the report does not say it.
	Flow     Flow
	Material string
	Wear     float64
	// FilamentID and Color are of the filament last used in the hotend.
	FilamentID string
	Color      string
	// Problems say why nothing may rely on the hotend; none when it is fine.
	Problems []HotendProblem
	// FedBy lists the slots that feed the hotend, on a direct rack only.
	FedBy []Slot
}

// rackState is a [Rack] with what else the checks of a print read.
type rackState struct {
	Rack

	// hotends are Rack.Hotends with what else is known of each.
	hotends []hotend
	// supported is the printer's own statement that it has a rack.
	supported bool
	// positions is the number of places in the rack.
	positions int
	// calibrated has one bit for every docking-calibrated place of a direct
	// rack.
	calibrated uint64
	// feeders maps the AMS units built into a direct rack to the tray number
	// of their first slot.
	feeders map[int]int
	// target is the nozzle id the hotend on the head belongs to, if reported.
	target *int
}

// hotend is a [Hotend] with what else the checks of a print read.
type hotend struct {
	Hotend

	address       int // stable number within a direct rack, -1 unknown
	snow          int // whose filament it holds, ams_id<<8 | slot_id, -1 unknown
	toolhead      bool
	knownMaterial bool
	abnormal      bool
	lost          bool
	requestFlow   Flow // what a mapping request names, as Bambu Studio does
}

// HotendProblem is why nothing may rely on a hotend.
type HotendProblem string

// Problems of a hotend.
const (
	HotendNotNozzle HotendProblem = "not_a_nozzle"
	HotendAbnormal  HotendProblem = "abnormal"
	HotendUnknown   HotendProblem = "unknown"
	// HotendUnconfirmed is a hotend whose data the printer has not confirmed,
	// which reading the hotends again can settle.
	HotendUnconfirmed HotendProblem = "unconfirmed"
	HotendNoState     HotendProblem = "no_state"
)

// String says the problem in words.
func (p HotendProblem) String() string {
	switch p {
	case HotendNotNozzle:
		return "it is not a nozzle"
	case HotendAbnormal:
		return "the printer reports it as abnormal"
	case HotendUnknown:
		return "the printer reports it as unknown"
	case HotendUnconfirmed:
		return "the printer has not confirmed its data; let the printer read the hotends again"
	case HotendNoState:
		return "the printer does not report its state"
	default:
		return string(p)
	}
}

// Parts of a report about the rack.
const (
	// The tray numbers of the first slot of the mixed AMS lite and of the units
	// built into a direct rack.
	firstTrayOfLiteMixed = 24
	firstTrayOfA         = 28
	firstTrayOfB         = 37
	// feederMaximum bounds the slot numbers of a built-in unit.
	feederMaximum = 9
)

// parseRack reads the rack from a merged status, nil without one.
func parseRack(p object, b packed) *rackState {
	if !hasNozzleRack(p) {
		return nil
	}

	device := obj(p["device"])
	holder := obj(device["holder"])
	nozzle := obj(device["nozzle"])

	rack := &rackState{Rack: Rack{State: optional(holder["stat"])}, target: optional(nozzle["tar_id"])}

	if holder["info"] != nil {
		rack.Kind, rack.positions = RackSwapping, swappingPositions
	}

	if info, ok := number(holder["info2"]); ok && info >= 0 && info <= math.MaxUint32 {
		bits := uint64(info)
		rack.Kind, rack.positions = RackSwapping, swappingPositions

		if (bits>>holderDirect)&0xF > 0 {
			rack.Kind, rack.positions = RackDirect, len(list(p["vir_slot"]))
			rack.calibrated = bits >> holderCalibrated
		}
	}

	rack.supported = set(b.fun, funNozzleRack)

	if state, ok := number(nozzle["state"]); ok {
		rack.Reading = (integer(state)>>rackReading)&0xF > 0
	}

	rack.hotends = parseHotends(rack, nozzle)

	if rack.Kind == RackDirect {
		bindSlots(rack, p, nozzle)
	}

	for _, h := range rack.hotends {
		rack.Hotends = append(rack.Hotends, h.Hotend)
	}

	return rack
}

func parseHotends(rack *rackState, nozzle object) []hotend {
	exist, existOK := number(nozzle["exist"])
	connected, connectedOK := number(nozzle["hc"])

	var out []hotend

	for _, v := range list(nozzle["info"]) {
		n := obj(v)

		id, ok := number(n["id"])
		if !ok || id < 0 || id > 0xFF {
			continue
		}

		h := hotend{address: -1, snow: -1, Hotend: Hotend{
			ID: int(id), Installed: true,
			Wear: num(n["wear"]), FilamentID: str(n["fila_id"]), Color: str(n["color_m"]),
		}}

		if snow := optional(n["snow"]); snow != nil {
			h.snow = *snow
		}

		if address := optional(n["addr_id"]); address != nil && *address >= 0 && *address < 64 {
			h.address = *address
		}

		if existOK && h.ID < 64 {
			h.Installed = uint64(exist)&(1<<h.ID) != 0
		}

		// A position whose tool is wired up but not there has lost it.
		wired := !connectedOK || h.address < 0 || uint64(connected)&(1<<h.address) != 0
		h.lost = h.ID >= hotendRackBase && wired && !h.Installed

		describeNozzle(&h, str(n["type"]), num(n["diameter"]))

		switch status, reported := number(n["stat"]); {
		case !reported:
			h.Problems = append(h.Problems, HotendNoState)
		default:
			switch bits := integer(status); (bits >> hotendCondition) & 0x3 {
			case 0:
				if set(uint64(bits), hotendUncertain) {
					h.Problems = append(h.Problems, HotendUnconfirmed)
				}
			case 1:
				h.abnormal = true
				h.Problems = append(h.Problems, HotendAbnormal)
			default:
				h.abnormal = true
				h.Problems = append(h.Problems, HotendUnknown)
			}
		}

		h.RackPosition = rack.positionOf(h)
		out = append(out, h)
	}

	slices.SortStableFunc(out, func(a, b hotend) int { return cmp.Compare(a.ID, b.ID) })

	return out
}

// positionOf returns the place in the rack that belongs to a hotend, counted
// from 1.
func (r *rackState) positionOf(h hotend) int {
	switch {
	case r.Kind == RackDirect && h.address >= 0:
		return h.address + 1
	case h.ID >= hotendRackBase:
		return h.ID - hotendRackBase + 1
	case h.ID == HotendIDHead && r.Kind == RackSwapping && r.target != nil &&
		*r.target >= hotendRackBase && *r.target < hotendRackBase+swappingPositions:
		return *r.target - hotendRackBase + 1
	default:
		return 0
	}
}

// describeNozzle takes what a nozzle type says into h, see decodeNozzleType.
func describeNozzle(h *hotend, code string, diameter float64) {
	t := decodeNozzleType(code, diameter)
	h.Diameter, h.Material, h.Flow = t.diameter, t.material, t.flow
	// A code that stays as it is was not understood, unless it is a name.
	h.knownMaterial = h.Material != "" && (h.Material != t.base || strings.Contains(t.base, "_"))

	switch {
	case code == "N/A":
		h.toolhead = true
	case len(code) < 4:
		h.Problems = append(h.Problems, HotendNotNozzle)
	case strings.Contains(code, "_"):
		// A material name says nothing about the flow class.
		h.toolhead, h.requestFlow = true, FlowStandard
	case code[0] == 'H':
		h.toolhead, h.requestFlow = true, cmp.Or(h.Flow, FlowStandard)
	default:
		h.Problems = append(h.Problems, HotendNotNozzle)
	}
}

// bindSlots records which slots feed each hotend of a direct rack. The built-in
// units and the external holders are wired to a place by their numbers; other
// AMS units are bound to the hotend that lists them.
func bindSlots(rack *rackState, p, nozzle object) {
	bound := map[int][]int{} // AMS unit to the nozzle ids that list it
	for _, v := range list(nozzle["info"]) {
		for _, unit := range list(obj(v)["bind_ams"]) {
			bound[integer(unit)] = append(bound[integer(unit)], integer(obj(v)["id"]))
		}
	}

	feed := func(slot Slot, match func(hotend) bool) {
		for i := range rack.hotends {
			if h := &rack.hotends[i]; h.Installed && match(*h) {
				h.FedBy = append(h.FedBy, slot)
			}
		}
	}
	atAddress := func(address int) func(hotend) bool {
		return func(h hotend) bool { return h.address == address }
	}

	rack.feeders = map[int]int{}

	ams := obj(p["ams"])

	for _, v := range list(ams["ams"]) {
		unit := obj(v)
		id := integer(unit["id"])
		kind := unitType(unit)

		if unplugged(ams, id, kind) {
			continue
		}

		for _, t := range list(unit["tray"]) {
			slot := NewSlot(id, integer(obj(t)["id"]))
			if kind == AMSRackA || kind == AMSRackB {
				rack.feeders[id] = firstTrayOfA
				if kind == AMSRackB {
					rack.feeders[id] = firstTrayOfB
				}

				feed(slot, atAddress(slot.Tray()))

				continue
			}

			feed(slot, func(h hotend) bool { return slices.Contains(bound[id], h.ID) })
		}
	}

	for _, v := range list(p["vir_slot"]) {
		if id := integer(obj(v)["id"]); id >= lowestHolder && id <= externalMain {
			feed(NewSlot(id, 0), atAddress(externalMain-id))
		}
	}
}

// feederTray returns the printer's tray number of a slot of a unit built into a
// direct rack, -1 for any other slot.
func (r *rackState) feederTray(s Slot) int {
	first, ok := r.feeders[s.Unit()]
	if !ok || s.Tray() < 0 || s.Tray() >= feederMaximum {
		return -1
	}

	return first + s.Tray()
}

// directRack reports a printer whose every hotend has its own filament path.
func (s Status) directRack() bool { return s.Rack != nil && s.Rack.Kind == RackDirect }
