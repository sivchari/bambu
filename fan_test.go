package bambu_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// A printer may carry set_fan out without a reply: it succeeded only when a
// report made after it shows the speed.
func TestSetFan_Unanswered(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name            string
		before, percent int
		// report answers the request for a full status that follows the command.
		report bambutest.Report
		// waited is nothing when the report counts, else the reply timeout.
		waited time.Duration
		want   error
	}{
		{"spun down on the way", 40, 0, bambutest.Full(ductStatus(30)), 0, nil},
		{"only on the way up", 0, 80, bambutest.Full(ductStatus(40)), 10 * time.Second, bambu.ErrNoReply},
		// The status kept from before the command shows the speed asked for.
		{"no report of the fan after sending", 40, 40, bambutest.Push(map[string]any{"nozzle_temper": 30.0}), 10 * time.Second, bambu.ErrNoReply},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				c, f := connected(t, ductStatus(tt.before))

				sent := false

				f.Script(func(cmd bambutest.Command) ([]bambutest.Report, bool) {
					sent = sent || cmd.Name() == "set_fan"

					if cmd.Name() == "pushall" && sent {
						return []bambutest.Report{tt.report}, true
					}

					return nil, cmd.Name() == "set_fan"
				})

				began := time.Now()

				if err := c.SetFan(t.Context(), bambu.FanAux, tt.percent); !errors.Is(err, tt.want) || time.Since(began) != tt.waited {
					t.Fatalf("err = %v after %v, want %v after %v", err, time.Since(began), tt.want, tt.waited)
				}
			})
		})
	}
}
