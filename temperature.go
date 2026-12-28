package bambu

import (
	"context"
	"errors"
	"fmt"
)

// Temperature is a measured and a target temperature in degrees Celsius.
type Temperature struct {
	Current float64
	Target  float64
}

// SetNozzleTemperature sets the target temperature of an extruder, 0 being the
// only or the right one. Zero degrees turns the heater off. Heating fails with
// [ErrState] while the printer does not report its state.
func (c *Client) SetNozzleTemperature(ctx context.Context, extruder, celsius int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	if extruder < 0 || extruder >= c.model.Extruders {
		return fmt.Errorf("%w: extruder %d is not between 0 and %d", ErrInvalidArgument, extruder, c.model.Extruders-1)
	}

	if celsius < 0 || celsius > c.model.MaxNozzleTemperature {
		return fmt.Errorf("%w: nozzle temperature %d is not between 0 and %d",
			ErrInvalidArgument, celsius, c.model.MaxNozzleTemperature)
	}

	// Turning a heater off is always possible.
	switch s := c.latest(); {
	case celsius > 0 && !s.Complete:
		return errIncomplete
	case celsius > 0 && !s.State.known():
		return errStateUnknown
	case celsius > 0 && errMode[s.Mode] != nil:
		return errMode[s.Mode]
	}

	if c.model.Extruders > 1 {
		return c.send(ctx, "print", "set_nozzle_temp", object{"extruder_index": extruder, "target_temp": celsius})
	}

	return c.send(ctx, "print", "gcode_line", object{"param": fmt.Sprintf("M104 S%d\n", celsius)})
}

// SetBedTemperature sets the target temperature of the bed. Heating fails with
// [ErrState] while the printer does not report its state.
func (c *Client) SetBedTemperature(ctx context.Context, celsius int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	if celsius < 0 || celsius > c.model.MaxBedTemperature {
		return fmt.Errorf("%w: bed temperature %d is not between 0 and %d", ErrInvalidArgument, celsius, c.model.MaxBedTemperature)
	}

	// Turning a heater off is always possible.
	s := c.latest()

	switch {
	case celsius > 0 && !s.Complete:
		return errIncomplete
	case celsius > 0 && !s.State.known():
		return errStateUnknown
	case celsius > 0 && errMode[s.Mode] != nil:
		return errMode[s.Mode]
	}

	if s.bedTempCommand {
		return c.send(ctx, "print", "set_bed_temp", object{"temp": celsius})
	}

	return c.send(ctx, "print", "gcode_line", object{"param": fmt.Sprintf("M140 S%d\n", celsius)})
}

// SetChamberTemperature sets the target temperature of a heated chamber.
// Printers do not heat below about 40 degrees. Heating fails with [ErrState]
// while the printer does not report its state, and while a job prints with the
// air duct cooling.
func (c *Client) SetChamberTemperature(ctx context.Context, celsius int) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	heater := c.model.ChamberHeater
	if heater.Max == 0 {
		return fmt.Errorf("%w: %s has no chamber heater", ErrUnsupported, c.model.Name)
	}

	if celsius < heater.Min || celsius > heater.Max {
		return fmt.Errorf("%w: chamber temperature %d is not between %d and %d",
			ErrInvalidArgument, celsius, heater.Min, heater.Max)
	}

	// Turning a heater off is always possible.
	switch s := c.latest(); {
	case celsius > 0 && !s.Complete:
		return errIncomplete
	case celsius > 0 && !s.State.known():
		return errStateUnknown
	case celsius > 0 && errMode[s.Mode] != nil:
		return errMode[s.Mode]
	case celsius > 0 && s.State.Busy() && s.coolingDuct:
		return fmt.Errorf("%w: the chamber temperature cannot be changed while a job prints with the air duct cooling", ErrState)
	}

	err := c.send(ctx, "print", "set_ctt", object{"ctt_val": celsius})

	// That the chamber is not heated is what zero asks for.
	var refused *CommandError
	if celsius == 0 && errors.As(err, &refused) && refused.Errno == errnoNoChamberHeat {
		return nil
	}

	return err
}

func parseChamber(p object) *Temperature {
	if t, ok := unpack(obj(obj(obj(p["device"])["ctc"])["info"])["temp"]); ok {
		return &t
	}

	if current, ok := number(p["chamber_temper"]); ok {
		return &Temperature{Current: current, Target: num(p["ctt"])}
	}

	return nil
}
