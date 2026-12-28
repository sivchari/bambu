package bambu

import (
	"context"
	"fmt"
	"math"
	"slices"
)

// FanKind selects a fan. The values are the printer's fan numbers.
type FanKind int

// Controllable fans.
const (
	FanPart FanKind = iota + 1
	FanAux
	FanChamber
)

// String returns "part", "aux", "chamber" or "unknown".
func (f FanKind) String() string {
	switch f {
	case FanPart:
		return "part"
	case FanAux:
		return "aux"
	case FanChamber:
		return "chamber"
	default:
		return "unknown"
	}
}

// FanSpeeds holds fan speeds in percent; nil means not reported.
type FanSpeeds struct {
	Part      *int
	Aux       *int
	Chamber   *int
	Heatbreak *int
}

// speed returns the speed of a controllable fan, nil when not reported.
func (f FanSpeeds) speed(fan FanKind) *int {
	switch fan {
	case FanPart:
		return f.Part
	case FanAux:
		return f.Aux
	case FanChamber:
		return f.Chamber
	default:
		return nil
	}
}

// SetFan sets a fan's speed in percent. It fails with [ErrState] for a fan that
// the air duct does not list or that its mode leaves to the printer, unless the
// fan is turned off; the mode is not changed.
//
// Where an air duct takes the set_fan command, a status report received after
// sending also means success when it shows the fan at that speed or, asked to
// slow down, between the speed it had and that one: a P2S does not reply.
func (c *Client) SetFan(ctx context.Context, fan FanKind, percent int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	fans := c.model.Fans
	if !(fan == FanPart && fans.Part || fan == FanAux && fans.Aux || fan == FanChamber && fans.Chamber) {
		return fmt.Errorf("%w: %s has no fan %d", ErrUnsupported, c.model.Name, fan)
	}

	if percent < 0 || percent > 100 {
		return fmt.Errorf("%w: fan percent %d is not between 0 and 100", ErrInvalidArgument, percent)
	}

	s := c.latest()

	// The parts of the air duct may leave the fan out, or its current mode may
	// leave the fan to the printer. Turning a fan off is never refused.
	if percent != 0 {
		if !s.Complete {
			return errIncomplete
		}

		name := fan.String()
		if fan == FanPart {
			name = "part cooling"
		}

		if slices.Contains(s.unlistedFans, fan) {
			return fmt.Errorf("%w: the printer does not let the %s fan be set, as its air duct does not list it", ErrState, name)
		}

		if slices.Contains(s.heldFans, fan) {
			mode := "in the current air duct mode"
			if s.ductMode != "" {
				mode = "while the air duct mode is " + s.ductMode
			}

			return fmt.Errorf("%w: the %s fan cannot be set %s", ErrState, name, mode)
		}
	}

	// The newer fan command is chosen by the same test as in Bambu Studio: a
	// new-style report that describes an air duct.
	if s.airDuct {
		fields := object{"fan_index": int(fan), "speed": percent}
		// A printer may carry this out without a reply.
		_, err := c.exchange(ctx, "print", fields, &waiter{command: "set_fan"}, fanShows(fan, percent, s.Fans.speed(fan)))

		return err
	}

	line := fmt.Sprintf("M106 P%d S%d\n", fan, int(math.Round(float64(percent)*255/100)))

	return c.send(ctx, "print", "gcode_line", object{"param": line})
}

// fanShows returns whether a report shows that a fan was set to percent from the
// speed before, nil when that is unknown.
//
// A P2S takes some ten seconds to spin a fan down and reports the steps, so a
// lower speed on the way counts. Speeding up took it about two, and a fan also
// speeds up on its own, so only the requested speed counts then.
func fanShows(fan FanKind, percent int, before *int) func(object) bool {
	return func(report object) bool {
		// The part of the air duct is in percent, the older field in 15 steps.
		now, want := parseFans(object{"device": report["device"]}).speed(fan), percent
		if now == nil {
			now, want = parseFans(report).speed(fan), fanStepPercent(math.Round(float64(percent)*fanSteps/100))
		}

		if now == nil {
			return false
		}

		slowing := before != nil && percent < *before && *now < *before && *now > want

		return *now == want || slowing
	}
}

// The older fan fields count in steps of 0 to fanSteps.
const fanSteps = 15

func fanStepPercent(step float64) int { return int(math.Round(step * 100 / fanSteps)) }

func parseFans(p object) FanSpeeds {
	steps := func(v any) *int {
		f, ok := number(v)
		if !ok {
			return nil
		}

		return new(fanStepPercent(f))
	}

	fans := FanSpeeds{
		Part:      steps(p["cooling_fan_speed"]),
		Aux:       steps(p["big_fan1_speed"]),
		Chamber:   steps(p["big_fan2_speed"]),
		Heatbreak: steps(p["heatbreak_fan_speed"]),
	}

	for _, v := range list(obj(obj(p["device"])["airduct"])["parts"]) {
		part := obj(v)
		id := integer(part["id"])
		percent := new(integer(part["state"]) & 0xFF)

		// The low four bits are the part type; zero is a fan, not a flap.
		if id&0xF != 0 {
			continue
		}

		switch FanKind((id >> airDuctPartFan) & 0xFF) {
		case FanPart:
			fans.Part = percent
		case FanAux:
			fans.Aux = percent
		case FanChamber:
			fans.Chamber = percent
		}
	}

	return fans
}

// unlistedFans returns the fans that the parts of an air duct leave out, none
// when it lists no part. Bambu Studio makes its fan controls from the parts
// alone (FanControl.cpp).
func unlistedFans(duct object) []FanKind {
	if len(list(duct["parts"])) == 0 {
		return nil
	}

	listed := parseFans(object{"device": object{"airduct": duct}})

	var out []FanKind

	for _, fan := range []FanKind{FanPart, FanAux, FanChamber} {
		if listed.speed(fan) == nil {
			out = append(out, fan)
		}
	}

	return out
}

// heldFans returns the fans that the air duct mode current lets nobody set, as
// Bambu Studio tells it (FanControl.cpp): those off in the mode and those not
// among the ones it controls. A mode that duct does not list with what it
// controls holds none.
func heldFans(duct object, current int) []FanKind {
	// A part id is the fan number above four bits of part type.
	names := func(ids any, fan FanKind) bool {
		return slices.ContainsFunc(list(ids), func(id any) bool { return FanKind(integer(id)>>airDuctPartFan) == fan })
	}

	for _, v := range list(duct["modeList"]) {
		mode := obj(v)
		if id, ok := number(mode["modeId"]); !ok || int(id) != current {
			continue
		}

		if _, ok := mode["ctrl"].([]any); !ok {
			break
		}

		var held []FanKind

		for _, fan := range []FanKind{FanPart, FanAux, FanChamber} {
			if names(mode["off"], fan) || !names(mode["ctrl"], fan) {
				held = append(held, fan)
			}
		}

		return held
	}

	return nil
}
