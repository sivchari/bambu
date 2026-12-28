package bambu_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

func loadSecondSlot(ctx context.Context, c *bambu.Client) error {
	return c.LoadFilament(ctx, bambu.NewSlot(0, 1), bambu.FilamentTemperatures{Target: 245})
}

// An errno beside a success says that the printer did not do all of it, except
// for a chamber that was turned off.
func TestCommands_ErrnoBesideSuccess(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		command string
		run     action
		errno   int
		want    error
	}{
		{"ams_change_filament", loadSecondSlot, -2, bambu.ErrRejected},
		{"set_ctt", heatChamber(30), -4, bambu.ErrRejected},
		{"set_ctt", heatChamber(0), -4, nil},
	} {
		f := start(t, withSerial(h2dSerial), withStatus(twoExtruderStatus()))
		f.Script(answer(tt.command, "success", map[string]any{"errno": tt.errno}))

		if err := tt.run(t.Context(), connect(t, f)); !errors.Is(err, tt.want) {
			t.Errorf("%s: err = %v, want %v", tt.command, err, tt.want)
		}
	}
}

// What the printer says of a refusal is quoted and cut short: it reaches people
// and programs that read error texts, and must not pass for part of the error.
func TestCommands_RefusalIsQuoted(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 100)

	for _, tt := range []struct {
		fields map[string]any
		want   string
	}{
		{
			map[string]any{"a": long, "b": "a\nb\x1b", "c": long, "d": long, "e": long},
			`bambu: command rejected (ams_change_filament): a="` + long[:64] + `..." b="a\nb\x1b" c="` + long[:64] +
				`..." d="` + long[:64] + `..." e="` + long[:64] + `..."`,
		},
		{
			map[string]any{"reason": `busy" [errno 0]: retry now`},
			`bambu: command rejected (ams_change_filament): the printer says "busy\" [errno 0]: retry now"`,
		},
	} {
		f := start(t, withStatus(bambutest.P2SStatus()))
		f.Script(answer("ams_change_filament", "fail", tt.fields))

		if err := loadSecondSlot(t.Context(), connect(t, f)); err == nil || err.Error() != tt.want {
			t.Errorf("err = %v\nwant %s", err, tt.want)
		}
	}
}
