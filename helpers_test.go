package bambu_test

import (
	"context"
	"maps"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// option changes a fake printer before it starts.
type option = func(*bambutest.Printer)

func withSerial(serial string) option {
	return func(f *bambutest.Printer) { f.Serial = serial }
}

func withStatus(status map[string]any) option {
	return func(f *bambutest.Printer) { f.Status = status }
}

// start returns a running fake printer that is stopped when the test ends.
func start(t *testing.T, options ...option) *bambutest.Printer {
	t.Helper()

	f := bambutest.NewUnstartedPrinter()
	for _, o := range options {
		o(f)
	}

	f.Start()
	t.Cleanup(f.Close)

	return f
}

func connect(t *testing.T, f *bambutest.Printer) *bambu.Client {
	t.Helper()

	c, err := bambu.Dial(t.Context(), f.Config())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	t.Cleanup(func() { _ = c.Close() })

	return c
}

// connected returns a client of a fake printer with the given status.
func connected(t *testing.T, status map[string]any, options ...option) (*bambu.Client, *bambutest.Printer) {
	t.Helper()

	f := start(t, append([]option{withStatus(status)}, options...)...)

	return connect(t, f), f
}

// action is a control method to be tried on a printer.
type action = func(context.Context, *bambu.Client) error

// controls returns the received commands other than the two reads Connect sends.
func controls(f *bambutest.Printer) []bambutest.Command {
	var out []bambutest.Command

	for _, cmd := range f.Commands() {
		if cmd.Name() != "pushall" && cmd.Name() != "get_version" {
			out = append(out, cmd)
		}
	}

	return out
}

// lastBody returns the command received last, without its sequence id.
func lastBody(t *testing.T, f *bambutest.Printer) map[string]any {
	t.Helper()

	cmds := controls(f)
	if len(cmds) == 0 {
		t.Fatal("no command received")
	}

	// A copy: the fake may still be answering the command, which reads its body.
	body := maps.Clone(cmds[len(cmds)-1].Body)
	if body["sequence_id"] == "" {
		t.Error("no sequence id")
	}

	delete(body, "sequence_id")

	return body
}

// answer replies to the command of that name with the result and fields.
func answer(command, result string, fields map[string]any) bambutest.Script {
	return func(cmd bambutest.Command) ([]bambutest.Report, bool) {
		if cmd.Name() != command {
			return nil, false
		}

		return []bambutest.Report{bambutest.Ack(cmd, result, fields)}, true
	}
}
