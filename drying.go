package bambu

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// DryingState is what the dryer of an AMS unit is doing.
type DryingState string

// Drying states.
const (
	DryingOff        DryingState = "off"
	DryingChecking   DryingState = "checking"
	DryingActive     DryingState = "drying"
	DryingCooling    DryingState = "cooling"
	DryingStopping   DryingState = "stopping"
	DryingError      DryingState = "error"
	DryingCannotStop DryingState = "cannot_stop_heating"
	DryingTesting    DryingState = "testing"
)

var dryingStates = []DryingState{
	DryingOff, DryingChecking, DryingActive, DryingCooling, DryingStopping, DryingError, DryingCannotStop, DryingTesting,
}

// DryReason is why the printer says a unit cannot start drying, numbered as the
// printer reports it.
type DryReason int

var dryReasons = []string{
	"the printer is busy with another task",
	"not enough power: too many AMS units are drying; plug in their power adapters or stop one",
	"the AMS is busy calibrating, reading RFID tags or loading",
	"filament is at the AMS outlet; unload it first",
	"drying is being started",
	"drying is not supported in 2D mode",
	"the unit is already drying",
	"the printer is upgrading",
	"the AMS power adapter is not plugged in",
	"drying is being stopped",
	"filament is at the AMS outlet; unload it by hand",
}

// String says the reason in words.
func (r DryReason) String() string {
	if r < 0 || int(r) >= len(dryReasons) {
		return fmt.Sprintf("reason %d", int(r))
	}

	return dryReasons[r]
}

// Hours a unit can be set to dry.
const (
	MinDryingHours = 1
	MaxDryingHours = 72

	// defaultCooling is the temperature below which a spool counts as cooled
	// when the filament has none of its own.
	defaultCooling = 50
	// maxCooling bounds that temperature. Filaments state their softening point
	// for it, which for some lies well above what a dryer reaches.
	maxCooling = 200
)

// Drying is the dryer of an AMS unit.
type Drying struct {
	// State is empty when not reported.
	State DryingState
	// Phase is heating or dehumidifying while drying.
	Phase       string
	MinutesLeft *int
	// Filament, Temperature and Hours are the settings of the running or last
	// drying.
	Filament    string
	Temperature int
	Hours       int
	// CannotDry lists why the printer will not start now.
	CannotDry []DryReason
	// MinTemperature and MaxTemperature are the dryer's limits, zero for a unit
	// that only reports the time it has left.
	MinTemperature int
	MaxTemperature int
}

// dryerPart is what a drying command needs to name a dryer: zone is the part of
// a rack AMS that dries, module marks the separate dryer of a P3C.
type dryerPart struct {
	zone   int
	module bool
}

// Running reports whether the unit is heating or about to.
func (d Drying) Running() bool {
	return d.State == DryingChecking || d.State == DryingActive || d.State == DryingError || d.State == DryingCannotStop
}

// limits of the dryers, in degrees Celsius.
var dryerLimits = map[AMSType]TemperatureRange{
	AMS2Pro:  {Min: 45, Max: 65},
	AMSHT:    {Min: 45, Max: 85},
	AMSRackA: {Min: 45, Max: 85},
}

// moduleLimits are those of the separate dryer of a P3C.
var moduleLimits = TemperatureRange{Min: 45, Max: 75}

// parseDrying adds the dryer of each AMS unit. supported is whether the printer
// says it can dry on request.
func parseDrying(s *snapshot, p object, m Model, supported bool) {
	s.dryers = map[int]dryerPart{}

	for i := range s.AMS {
		unit := &s.AMS[i]

		var raw object

		for _, v := range list(obj(p["ams"])["ams"]) {
			if integer(obj(v)["id"]) == unit.ID {
				raw = obj(v)
			}
		}

		if supported {
			unit.Drying, s.dryers[unit.ID] = dryer(raw, unit.Type, obj(obj(p["device"])["ht"]), m)
		}

		// Without a dryer the time left is still worth knowing: a printer dries on
		// its own too.
		if unit.Drying == nil {
			if minutes := optional(raw["dry_time"]); minutes != nil && *minutes > 0 {
				unit.Drying = &Drying{MinutesLeft: minutes}
			}
		}
	}
}

// dryer returns the dryer of a unit that can be told to dry, or nil.
func dryer(raw object, kind AMSType, module object, m Model) (*Drying, dryerPart) {
	limits, ok := dryerLimits[kind]

	switch kind {
	case AMS2Pro, AMSHT:
		return dryingOf(raw, limits), dryerPart{}
	case AMSRackA, AMSRackB:
		// A zone of a rack AMS dries when it has two slots.
		for _, v := range list(raw["zone_info"]) {
			zone := obj(v)
			if len(list(zone["zone_slots"])) == 2 && ok {
				return dryingOf(zone, limits), dryerPart{zone: integer(zone["zone_id"])}
			}
		}

		if kind == AMSRackB && modelTraits(m).dryerModule && module != nil {
			return moduleDrying(module), dryerPart{module: true}
		}
	case AMSUnknown, AMSClassic, AMSLite, AMSLiteMixed:
	}

	return nil, dryerPart{}
}

// dryingOf reads a unit or a zone of one.
func dryingOf(raw object, limits TemperatureRange) *Drying {
	d := &Drying{MinutesLeft: optional(raw["dry_time"]), MinTemperature: limits.Min, MaxTemperature: limits.Max}

	if info, ok := hexBits(raw["info"]); ok {
		d.State = pick(dryingStates, info>>dryingInfoState&0xF)
		d.Phase = pick([]string{"", "heating", "dehumidifying"}, info>>dryingInfoPhase&3)
	}

	setting := obj(raw["dry_setting"])
	d.Filament = str(setting["dry_filament"])
	d.Temperature = max(integer(setting["dry_temperature"]), 0)
	d.Hours = max(integer(setting["dry_duration"]), 0)

	for _, v := range list(raw["dry_sf_reason"]) {
		d.CannotDry = append(d.CannotDry, DryReason(integer(v)))
	}

	return d
}

// moduleDrying reads the separate dryer of a P3C.
func moduleDrying(ht object) *Drying {
	d := &Drying{
		MinutesLeft: optional(ht["remain_time"]), Filament: str(ht["filament"]),
		Temperature:    max(integer(ht["temp_tar"]), 0),
		MinTemperature: moduleLimits.Min, MaxTemperature: moduleLimits.Max,
	}

	if state, ok := number(ht["state"]); ok && state >= 0 {
		d.State = pick(dryingStates, uint64(state)>>dryerModuleState&0xF)
		d.Phase = pick([]string{"", "heating", "dehumidifying"}, uint64(state)>>dryerModulePhase&3)
	}

	for _, v := range list(ht["forbid_reason"]) {
		d.CannotDry = append(d.CannotDry, DryReason(integer(v)))
	}

	return d
}

// DryingRequest is what [Client.StartDrying] asks an AMS unit to do.
type DryingRequest struct {
	// Filament is the material type, for example "PETG".
	Filament string
	// Temperature is within the dryer's limits. The limit of the filament itself
	// is for the caller to keep: a spool deforms above it.
	Temperature int
	Hours       int
	// CoolingTemperature is below which the spool counts as cooled; zero means
	// 50 degrees.
	CoolingTemperature int
	// RotateSpool turns the spool while drying, which the filament must be
	// unloaded for.
	RotateSpool bool
}

// CanDry reports whether [Client.StartDrying] can control the unit's dryer.
func (a AMS) CanDry() bool { return a.Drying != nil && a.Drying.MaxTemperature > 0 }

// StartDrying dries the spools in the AMS unit with the id [AMS.ID]. It fails
// with [ErrState] while the printer gives a reason not to, which
// [Drying.CannotDry] also reports, while the printer does not report its state,
// and, with RotateSpool, while the filament of one of the unit's slots is in a
// nozzle.
func (c *Client) StartDrying(ctx context.Context, unit int, r DryingRequest) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if !s.Complete {
		return errIncomplete
	}

	ams, ok := s.Unit(unit)

	switch {
	case !ok:
		return fmt.Errorf("%w: no AMS unit %d", ErrInvalidArgument, unit)
	case !ams.CanDry():
		return fmt.Errorf("%w: AMS unit %d (%s) cannot be told to dry", ErrUnsupported, unit, ams.Type)
	}

	// What the printer is set up for does not matter, since a dryer heats its own
	// unit and Bambu Studio dries in any mode (AMSDryControl.cpp).
	if !s.State.known() {
		return errStateUnknown
	}

	d, part := ams.Drying, s.dryers[unit]

	if len(d.CannotDry) > 0 {
		reasons := make([]string, len(d.CannotDry))
		for i, reason := range d.CannotDry {
			reasons[i] = reason.String()
		}

		return fmt.Errorf("%w: AMS unit %d cannot start drying: %s", ErrState, unit, strings.Join(reasons, "; "))
	}

	if d.Running() {
		return fmt.Errorf("%w: AMS unit %d is already drying", ErrState, unit)
	}

	if strings.TrimSpace(r.Filament) == "" {
		return fmt.Errorf("%w: no filament type", ErrInvalidArgument)
	}

	if r.Temperature < d.MinTemperature || r.Temperature > d.MaxTemperature {
		return fmt.Errorf("%w: drying temperature %d is not between %d and %d",
			ErrInvalidArgument, r.Temperature, d.MinTemperature, d.MaxTemperature)
	}

	if r.Hours < MinDryingHours || r.Hours > MaxDryingHours {
		return fmt.Errorf("%w: drying hours %d is not between %d and %d",
			ErrInvalidArgument, r.Hours, MinDryingHours, MaxDryingHours)
	}

	cooling := r.CoolingTemperature
	if cooling == 0 {
		cooling = defaultCooling
	}

	if cooling < 0 || cooling > maxCooling {
		return fmt.Errorf("%w: cooling temperature %d is not between 0 and %d", ErrInvalidArgument, cooling, maxCooling)
	}

	if r.RotateSpool && (ams.Type == AMSRackA || ams.Type == AMSRackB) {
		return fmt.Errorf("%w: a rack AMS cannot turn its spools", ErrUnsupported)
	}

	if r.RotateSpool && slices.ContainsFunc(ams.Trays, func(t Tray) bool { return t.InUse }) {
		return fmt.Errorf("%w: AMS unit %d cannot turn its spools while its filament is in a nozzle; unload it first", ErrState, unit)
	}

	fields := object{
		"ams_id": unit, "zone_id": part.zone, "mode": 1, "filament": r.Filament, "temp": r.Temperature,
		"duration": r.Hours, "humidity": 0, "rotate_tray": r.RotateSpool, "cooling_temp": cooling,
		"close_power_conflict": false,
	}
	if part.module {
		fields["is_ht"], fields["zone_id"] = 1, 0
	}

	return c.send(ctx, "print", "ams_filament_drying", fields)
}

// StopDrying ends the drying of the AMS unit with the id [AMS.ID]. It needs no
// full report, but it fails with [ErrInvalidArgument] while the unit has not
// been reported and with [ErrUnsupported] while [AMS.CanDry] is false of it.
func (c *Client) StopDrying(ctx context.Context, unit int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	ams, ok := s.Unit(unit)

	switch {
	case !ok:
		return fmt.Errorf("%w: no AMS unit %d", ErrInvalidArgument, unit)
	case !ams.CanDry():
		return fmt.Errorf("%w: AMS unit %d (%s) cannot be told to dry", ErrUnsupported, unit, ams.Type)
	}

	fields := object{
		"ams_id": unit, "mode": 0, "filament": "", "temp": 0, "duration": 0, "humidity": 0,
		"rotate_tray": false, "cooling_temp": 0, "close_power_conflict": false,
	}
	if s.dryers[unit].module {
		fields["is_ht"] = 1
	}

	return c.send(ctx, "print", "ams_filament_drying", fields)
}
