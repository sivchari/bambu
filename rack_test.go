package bambu_test

import (
	"reflect"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// The type code of a hotend names the flow class that a print is checked
// against.
func TestStatus_HotendType(t *testing.T) {
	t.Parallel()

	status := bambutest.H2CStatus()
	want := map[int]bambu.Flow{0: bambu.FlowE3DHigh, 16: bambu.FlowHigh, 18: bambu.FlowTPUHigh, 19: bambu.FlowTPU285}

	for id, code := range map[int]string{0: "HB01", 16: "HH01", 18: "HU01", 19: "HT01"} {
		hotend(status, id)["type"] = code
	}

	c, _ := connected(t, status, withSerial(bambutest.H2CSerial))

	for _, h := range c.Status().Rack.Hotends {
		if flow, ok := want[h.ID]; ok && h.Flow != flow {
			t.Errorf("hotend %d: flow %q, want %q", h.ID, h.Flow, flow)
		}
	}
}

// A slot of a unit built into a rack whose bit of tray_exist_bits is clear is
// empty, whatever the tray still says of the spool that was there.
func TestStatus_EmptyRackSlot(t *testing.T) {
	t.Parallel()

	h3c, p3c := bambutest.H3CStatus(), p3cStatus()
	// AMS A's tray and, of the built-in units, every slot but the second.
	h3c["ams"].(map[string]any)["tray_exist_bits"] = "d0000001"
	p3c["ams"].(map[string]any)["tray_exist_bits"] = "2000000000"

	for _, tt := range []struct {
		serial string
		status map[string]any
		unit   int
	}{
		{bambutest.H3CSerial, h3c, 32},
		{p3cSerial, p3c, 33},
	} {
		c, _ := connected(t, tt.status, withSerial(tt.serial))
		s := c.Status()

		empty := bambu.Tray{Slot: bambu.NewSlot(tt.unit, 1)}
		if tray, ok := s.Tray(empty.Slot); !ok || !reflect.DeepEqual(tray, empty) {
			t.Errorf("unit %d, cleared bit: %+v", tt.unit, tray)
		}

		if tray, ok := s.Tray(bambu.NewSlot(tt.unit, 0)); !ok || !tray.Present || !tray.Loaded {
			t.Errorf("unit %d, set bit: %+v", tt.unit, tray)
		}
	}
}

// The diameter of a slot of a direct rack is that of the hotend it feeds, and
// unknown for one whose hotend is not listed.
func TestStatus_NozzleDiameter(t *testing.T) {
	t.Parallel()

	status := h3cFed(nothingFed, nil)
	// The hotend of rack position 3, which slot 3 of the unit feeds.
	info := status["device"].(map[string]any)["nozzle"].(map[string]any)["info"].([]any)
	info[2].(map[string]any)["diameter"] = 0.2

	c, _ := connected(t, status, withSerial(bambutest.H3CSerial))
	s := c.Status()

	if _, ok := s.Tray(0); ok {
		t.Error("the zero slot has a tray")
	}

	for slot, want := range map[bambu.Slot]float64{feederSlot: 0.2, bambu.NewSlot(32, 1): 0.4, bambu.NewSlot(250, 0): 0, 0: 0} {
		if got := s.NozzleDiameter(slot); got != want {
			t.Errorf("%+v: %g, want %g", slot, got, want)
		}
	}
}
