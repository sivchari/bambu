package bambu

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

// Action is an answer to the error that stopped or paused a job. Which
// actions suit an error is not in the printer's reports; Bambu Studio keeps a
// list per error.
type Action string

// Actions of [Client.RecoverError].
const (
	// ActionResume continues the job, the problem being solved.
	ActionResume Action = "resume"
	// ActionIgnore continues the job without solving the problem.
	ActionIgnore Action = "ignore"
	// ActionStop cancels the job.
	ActionStop Action = "stop"
	// ActionClear dismisses the error.
	ActionClear Action = "clear"
	// ActionDontRemind stops the error from being raised again while idle.
	ActionDontRemind Action = "dont_remind"
	// ActionRetry, ActionRetryWithoutReminder, ActionDone and ActionAbort answer
	// the AMS during a filament change.
	ActionRetry                Action = "retry"
	ActionRetryWithoutReminder Action = "retry_without_reminder"
	ActionDone                 Action = "done"
	ActionAbort                Action = "abort"
	// ActionRecheckNozzle reads the nozzle information again.
	ActionRecheckNozzle Action = "recheck_nozzle"
	// ActionStopBuzzer silences the alarm.
	ActionStopBuzzer Action = "stop_buzzer"
	// ActionStopDrying ends the drying the printer does on its own.
	ActionStopDrying Action = "stop_drying"
	// ActionDisablePurification closes the air filtration.
	ActionDisablePurification Action = "disable_purification"
)

// continues are the actions that carry on with the job, which some jobs only
// allow on the printer itself.
var continues = []Action{ActionResume, ActionIgnore, ActionDontRemind, ActionRetry, ActionRetryWithoutReminder}

var errResumeOnPrinter = fmt.Errorf("%w: this kind of job can only be continued on the printer itself", ErrState)

// RecoverError answers the print error with this code, which must still be the
// current one.
func (c *Client) RecoverError(ctx context.Context, code uint32, action Action) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if s.PrintError == nil || s.PrintError.Code != code {
		return fmt.Errorf("%w: %04X_%04X is not the current error", ErrState, code>>16, code&0xFFFF)
	}

	if slices.Contains(continues, action) {
		switch {
		case !s.Complete:
			return errIncomplete
		case s.ResumeOnPrinter:
			return errResumeOnPrinter
		}
	}

	decimal := strconv.FormatUint(uint64(code), 10)
	job := object{"err": decimal, "param": "reserve", "job_id": s.JobID}

	switch action {
	case ActionResume, ActionIgnore, ActionStop:
		return c.send(ctx, "print", string(action), job)
	case ActionDontRemind:
		return c.send(ctx, "print", "idle_ignore", object{"err": decimal, "type": 0})
	case ActionClear:
		// The error is dismissed, and then the dialog the printer shows for it.
		err := c.send(ctx, "print", "clean_print_error", object{"subtask_id": s.SubtaskID, "print_error": code})
		if err != nil {
			return err
		}

		// Bambu Studio does not wait for this one, and the error is cleared
		// without it, so a failure to send it changes nothing.
		_ = c.closeDialog(ctx, code)

		return nil
	case ActionRetry:
		return c.send(ctx, "print", "ams_control", object{"param": "resume"})
	case ActionRetryWithoutReminder:
		return c.send(ctx, "print", "ams_control", object{"param": "resume", "mc_remind_disable": true})
	case ActionDone, ActionAbort:
		return c.send(ctx, "print", "ams_control", object{"param": string(action)})
	case ActionRecheckNozzle:
		return c.send(ctx, "print", "refresh_nozzle", nil)
	case ActionStopBuzzer:
		return c.send(ctx, "print", "buzzer_ctrl", object{"mode": 0})
	case ActionStopDrying:
		return c.send(ctx, "print", "auto_stop_ams_dry", nil)
	case ActionDisablePurification:
		return c.send(ctx, "print", "close_air_filt", nil)
	default:
		return fmt.Errorf("%w: no error action %q", ErrInvalidArgument, action)
	}
}

// CloseErrorDialog closes the dialog the printer shows for the print error with
// this code, which must still be the current one. It answers nothing: it is all
// Bambu Studio sends when the user closes its own dialog.
//
// The printer does not reply, so nil means that the message was sent and not that
// the printer acted on it; [Client.Status] tells what became of the error. While
// a job runs or waits, its dialog may hold the answers to the error, and
// CloseErrorDialog fails with [ErrState]. A connection that ends while the
// message is sent makes it fail with [ErrNoReply] and [ErrUnreachable].
func (c *Client) CloseErrorDialog(ctx context.Context, code uint32) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	s := c.latest()
	if s.PrintError == nil || s.PrintError.Code != code {
		return fmt.Errorf("%w: %04X_%04X is not the current error", ErrState, code>>16, code&0xFFFF)
	}

	if s.State.MayBeBusy() {
		return fmt.Errorf("%w: the dialog of an error is closed only while no job runs or waits", ErrState)
	}

	return c.closeDialog(ctx, code)
}

// closeDialog tells the printer to close the dialog of an error.
func (c *Client) closeDialog(ctx context.Context, code uint32) error {
	if !c.model.Known() {
		return errUnknownModel
	}

	select {
	case <-c.session.Done():
		return fmt.Errorf("%w: connection lost", ErrUnreachable)
	default:
	}

	// Nothing is sent, but what keeps publish from sending refuses here too.
	if c.dry {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("bambu: publish: %w", err)
		}

		return nil
	}

	err := c.publish(ctx, "system", object{
		"sequence_id": c.nextSequence(), "command": "uiop", "name": "print_error", "action": "close",
		"source": 1, "type": "dialog", "err": fmt.Sprintf("%08X", code),
	}, 0)
	// The message may have left before the connection ended.
	if errors.Is(err, ErrUnreachable) {
		return fmt.Errorf("%w: %w", ErrNoReply, err)
	}

	return err
}
