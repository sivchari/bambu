package bambu_test

import (
	"reflect"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// The model decides which commands a printer is sent, so what a configuration
// names must not be taken for a model that is close to it.
func TestLookupModel(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"Bambu Lab P2S": "N7",
		"A1-mini":       "N1",
		"A1":            "N2S",
		"h2d pro":       "O1E",
		"H2D":           "O1D",
	} {
		if got, ok := bambu.LookupModel(in); !ok || got.ID != want {
			t.Errorf("LookupModel(%q) = %q, %v; want %q", in, got.ID, ok, want)
		}
	}
}

func TestModelOf_UnknownModelPermitsReadingOnly(t *testing.T) {
	t.Parallel()

	// A code that is not known wins over the serial number of a known model.
	got := bambu.ModelOf(&bambu.Printer{Model: "Z9", Serial: "22E8AJ000000000"})
	if want := (bambu.Model{Name: "unknown"}); got.Known() || !reflect.DeepEqual(got, want) {
		t.Errorf("unknown model allows control: %+v", got)
	}
}

// The X1 family tells its door in home_flag, and its stat does not change with
// it. The two values are those of an X1C 01.10.
func TestStatus_X1Door(t *testing.T) {
	t.Parallel()

	const open, closed = -1058677313, -1067065921

	for name, tt := range map[string]struct {
		status map[string]any
		want   bool
	}{
		"open":   {with(bambutest.DefaultStatus(), map[string]any{"home_flag": open}), true},
		"closed": {with(bambutest.DefaultStatus(), map[string]any{"home_flag": closed}), false},
		// The newer packed fields do not say.
		"open beside stat": {with(bambutest.P2SStatus(), map[string]any{"home_flag": open, "stat": "0"}), true},
	} {
		c, _ := connected(t, tt.status, withSerial("00M00A000000001"))

		if got := c.Status().DoorOpen; got == nil || *got != tt.want {
			t.Errorf("%s: DoorOpen = %v, want %v", name, got, tt.want)
		}
	}
}
