package bambu

import (
	"context"
	"fmt"
	"slices"
	"strconv"
)

// The lights of the chamber, as reports and commands name them.
const (
	chamberLight       = "chamber_light"
	secondChamberLight = "chamber_light2"
)

// Refusals that several control methods share.
var (
	// errUnknownModel leaves a printer of an unknown model read-only. What sends
	// a command returns it; a method with checks of its own returns it before
	// them, since they would refuse for what follows from the model.
	errUnknownModel = fmt.Errorf("%w, only reading is possible", ErrUnknownModel)
	// errStateUnknown refuses what moves or heats while nothing says that the
	// printer is idle.
	errStateUnknown = fmt.Errorf("%w: the printer does not say what it is doing", ErrState)
	// errIncomplete refuses what is decided by fields that are zero, too, while
	// the printer has not reported them. What only halts or switches off is sent
	// all the same.
	errIncomplete = fmt.Errorf("%w: the printer sent only part of its status", ErrState)
)

// Pause pauses the running job.
func (c *Client) Pause(ctx context.Context) error {
	return c.send(ctx, "print", "pause", object{"param": ""})
}

// Resume continues a paused job. It fails with [ErrState] when the job can only
// be continued on the printer itself, which [Status.ResumeOnPrinter] tells.
func (c *Client) Resume(ctx context.Context) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	switch s := c.latest(); {
	case !s.Complete:
		return errIncomplete
	case s.ResumeOnPrinter:
		return errResumeOnPrinter
	}

	return c.send(ctx, "print", "resume", object{"param": ""})
}

// Stop cancels the running job.
func (c *Client) Stop(ctx context.Context) error {
	return c.send(ctx, "print", "stop", object{"param": ""})
}

// SetSpeed selects a speed profile.
func (c *Client) SetSpeed(ctx context.Context, level SpeedLevel) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	if level < SpeedSilent || level > SpeedLudicrous {
		return fmt.Errorf("%w: speed level %d is not between %d and %d",
			ErrInvalidArgument, int(level), int(SpeedSilent), int(SpeedLudicrous))
	}

	return c.send(ctx, "print", "print_speed", object{"param": strconv.Itoa(int(level))})
}

// SetLight switches the chamber light, including a second one if reported.
func (c *Client) SetLight(ctx context.Context, on bool) error {
	mode := "off"
	if on {
		mode = "on"
	}

	nodes := []string{chamberLight}
	if c.latest().secondLight {
		nodes = append(nodes, secondChamberLight)
	}

	for _, node := range nodes {
		fields := object{
			"led_node": node, "led_mode": mode,
			"led_on_time": 500, "led_off_time": 500, "loop_times": 1, "interval_time": 1000,
		}
		if err := c.send(ctx, "system", "ledctrl", fields); err != nil {
			return err
		}
	}

	return nil
}

// SkipObjects stops printing the objects with these ids, as listed in the sliced
// file. It fails with [ErrUnsupported] on a printer that reports it cannot; one
// whose report does not say is sent the command.
func (c *Client) SkipObjects(ctx context.Context, ids []int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	switch s := c.latest(); {
	case !s.Complete:
		return errIncomplete
	case s.CanSkipObjects != nil && !*s.CanSkipObjects:
		return fmt.Errorf("%w: the printer reports that it cannot skip objects", ErrUnsupported)
	}

	if len(ids) == 0 || slices.ContainsFunc(ids, func(id int) bool { return id < 0 }) {
		return fmt.Errorf("%w: object ids %v", ErrInvalidArgument, ids)
	}

	return c.send(ctx, "print", "skip_objects", object{"obj_list": ids})
}
