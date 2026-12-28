package bambu_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

func TestStatus_InUse(t *testing.T) {
	t.Parallel()

	var (
		right   = bambu.ExternalSpool
		left    = bambu.ExternalSpoolLeft
		second  = bambu.NewSlot(0, 1)
		builtIn = bambu.NewSlot(32, 2)
		lite    = bambu.NewSlot(16, 1)
	)

	one, two, rack := bambutest.P2SStatus, bambutest.H2CStatus, bambutest.H3CStatus

	// snow is the AMS id times 256 plus the slot; slot 255 is nothing.
	const (
		empty    = 0xFFFF
		fromLeft = 254 << 8
		absent   = -1
	)

	for _, tt := range []struct {
		name   string
		status map[string]any
		want   []bambu.Slot
	}{
		{"one nozzle, AMS tray", trayNow(one(), "1"), []bambu.Slot{second}},
		{"rack with one extruder, tray_now 254", trayNow(rack(), "254", empty), []bambu.Slot{right, left}},
		// The printer numbers the slots of a unit built into a rack apart.
		{"rack with one extruder, its own unit", trayNow(rack(), "30", absent), []bambu.Slot{builtIn}},
		// The trays of the mixed AMS lite count from 24.
		{"mixed AMS lite", mixedLite("25"), []bambu.Slot{lite}},
		{"two nozzles, left spool", trayNow(two(), "255", empty, fromLeft), []bambu.Slot{left}},
		{"two nozzles, one not said", trayNow(two(), "255", empty, absent), []bambu.Slot{right}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, _ := connected(t, tt.status)
			s := c.Status()

			trays := s.ExternalSpools
			for _, unit := range s.AMS {
				trays = append(trays, unit.Trays...)
			}

			for _, tray := range trays {
				if want := slices.Contains(tt.want, tray.Slot); tray.InUse != want {
					t.Errorf("InUse of %v = %v, want %v", tray.Slot, tray.InUse, want)
				}
			}

			for _, slot := range tt.want {
				if !slices.ContainsFunc(trays, func(t bambu.Tray) bool { return t.Slot == slot }) {
					t.Errorf("no tray of %v", slot)
				}
			}
		})
	}
}

// Where the printer does not say which slot is active, none is named.
func TestStatus_ActiveSlot(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		status map[string]any
		want   *bambu.Slot
	}{
		{"what the extruder says wins", trayNow(bambutest.H3CStatus(), "255", 250<<8), new(bambu.NewSlot(250, 0))},
		{"254 beside a holder 254", trayNow(bambutest.H3CStatus(), "254", -1), nil},
		{"two nozzles, tray_now alone", trayNow(bambutest.H2CStatus(), "4", -1, -1), nil},
	} {
		c, _ := connected(t, tt.status)

		if got := c.Status().Active; !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: Active = %v, want %v", tt.name, got, tt.want)
		}
	}
}
