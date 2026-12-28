package bambu

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sivchari/bambu/internal/conn"
)

// Errors of this package, which its subpackages return too. Test for them with
// errors.Is.
var (
	// ErrUnreachable reports that there is no connection to the printer: none
	// could be opened, or an open one was lost. By itself it says that what was
	// asked for was not done. Where that cannot be known, because the request for
	// a change left before the connection was lost, the error is also
	// ErrNoReply.
	ErrUnreachable = conn.ErrUnreachable
	// ErrAccessCode reports that the printer refused the access code, or that
	// the code cannot be sent.
	ErrAccessCode = errors.New("bambu: wrong access code")
	// ErrCertificate reports that the server did not prove to be the printer.
	ErrCertificate = conn.ErrCertificate
	// ErrDeveloperModeOff reports a command refused because it is not signed,
	// which happens while Developer Mode is off.
	ErrDeveloperModeOff = errors.New("bambu: refused because Developer Mode is off")
	// ErrRejected reports that the printer answered and refused.
	ErrRejected = errors.New("bambu: command rejected")
	// ErrNoReply reports that no usable answer came. A command, or a change of
	// the printer's files, may or may not have been carried out.
	ErrNoReply = errors.New("bambu: no reply, outcome unknown")
	// ErrUnsupported reports something this printer model cannot or must not do.
	ErrUnsupported = errors.New("bambu: not supported on this printer")
	// ErrUnknownModel reports a printer whose model this package does not know,
	// which it only reads. It is also ErrUnsupported.
	ErrUnknownModel = fmt.Errorf("%w: unknown printer model", ErrUnsupported)
	// ErrUntried reports a print that was not sent because no real printer is
	// known to have carried out one like it and [PrintJob.AllowUntried] is not
	// set.
	ErrUntried = errors.New("bambu: not tried on hardware")
	// ErrRackCheck reports that a print on a printer with a nozzle rack was
	// refused because it was not certain that every filament gets the hotend it
	// was sliced for. Nothing was sent that starts a print.
	ErrRackCheck = errors.New("bambu: nozzle rack check failed")
	// ErrState reports something the printer cannot do as it is now. Nothing was
	// sent.
	ErrState = errors.New("bambu: not possible in the printer's current state")
	// ErrInvalidArgument reports a malformed argument or [Printer], or a value
	// outside the printer's limits.
	ErrInvalidArgument = conn.ErrInvalidArgument
)

// CommandError is the failure of a command that was sent.
type CommandError struct {
	Command string
	// Reason, Code and Errno are what the printer said, if it said anything: the
	// reply's reason, err_code and errno.
	Reason string
	Code   int64
	Errno  int64
	// Err is ErrDeveloperModeOff, ErrRejected or ErrNoReply, the last possibly
	// wrapping what ended the wait, such as a context error. Where the
	// connection was lost, it wraps [Client.Err] after ErrNoReply, so that it is
	// also ErrUnreachable.
	Err error
	// detail is what this package knows beside Err, for the message only: what
	// Errno means, the HMS entry that told of a refusal, or why no reply came.
	detail string
	// other holds the fields of a reply that gives neither reason nor number.
	other string
}

// Error describes the failed command. What the printer said is quoted.
func (e *CommandError) Error() string {
	msg := fmt.Sprintf("%v (%s)", e.Err, e.Command)

	if e.Reason != "" {
		msg += ": the printer says " + conn.Quote(e.Reason)
	}

	if e.Code != 0 {
		msg += fmt.Sprintf(" [error %04X_%04X]", (e.Code>>16)&0xFFFF, e.Code&0xFFFF)
	}

	if e.Errno != 0 {
		msg += fmt.Sprintf(" [errno %d]", e.Errno)
	}

	if e.detail != "" {
		msg += ": " + e.detail
	}

	if e.other != "" {
		msg += ": " + e.other
	}

	return msg
}

// Unwrap returns the kind of failure.
func (e *CommandError) Unwrap() error { return e.Err }

// The errno values of a reply that Bambu Studio warns about; what they mean
// depends on the command.
const (
	errnoTooWarm = -2
	// errnoAMSTooWarm answers ams_change_filament.
	errnoAMSTooWarm = -4
	// errnoNoChamberHeat answers set_ctt: the target was too low to heat.
	errnoNoChamberHeat = -4
)

// Limits on what of a reply an error repeats.
const (
	maxReplyValue  = 64  // runes of one key or string
	maxReplyFields = 300 // bytes in all
)

var fieldName = regexp.MustCompile(`^\w+(\.\.\.)?$`)

// errnoMeaning says what the errno of a reply to command means, empty when this
// package does not know. The meanings are those of Bambu Studio's warnings
// (DeviceManager.cpp).
func errnoMeaning(command string, errno int64, reply object) string {
	switch command {
	case "ams_change_filament":
		limit, ok := number(reply["soft_temp"])

		switch {
		case ok && errno == errnoTooWarm:
			return fmt.Sprintf("the chamber is so warm that the filament may soften; wait until it is below %g °C "+
				"(an open door or the fans cool it)", limit)
		case ok && errno == errnoAMSTooWarm:
			return fmt.Sprintf("the AMS is so warm that the filament may soften; wait until it is below %g °C", limit)
		case errno == errnoTooWarm:
			return "the chamber or its target is above 45 °C, too warm for low-temperature filament such as PLA, PETG " +
				"or TPU in the AMS; wait until the chamber has cooled"
		}
	case "set_ctt":
		switch errno {
		case errnoTooWarm:
			return "low-temperature filament such as PLA, PETG or TPU is in the extruder, so the chamber temperature " +
				"cannot be set"
		case errnoNoChamberHeat:
			return "the chamber is not heated below 40 °C, so the printer set its target to 0 °C"
		}
	}

	return ""
}

// replyFields renders the scalar fields a reply adds to what was sent, bounded
// and with anything unprintable escaped.
func replyFields(reply, sent object) string {
	var (
		fields []string
		length int
	)

	shorten := func(s string) string {
		if r := []rune(s); len(r) > maxReplyValue {
			return string(r[:maxReplyValue]) + "..."
		}

		return s
	}

	for _, key := range slices.Sorted(maps.Keys(reply)) {
		if _, ours := sent[key]; ours {
			continue
		}

		var value string

		switch v := reply[key].(type) {
		case string:
			value = strconv.Quote(shorten(v))
		case float64:
			value = str(v)
		case bool:
			value = strconv.FormatBool(v)
		default:
			continue
		}

		// A name of another shape than a JSON field's stays quoted.
		name := shorten(key)
		if !fieldName.MatchString(name) {
			name = strconv.Quote(name)
		}

		field := name + "=" + value

		if length += len(field); length > maxReplyFields {
			break
		}

		fields = append(fields, field)
	}

	return strings.Join(fields, " ")
}
