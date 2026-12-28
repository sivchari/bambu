package bambu_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sivchari/bambu"
)

// A print numbers the trays of the AMS lite of an A2L from 24, as Bambu Studio
// does. Another spool may feed, so it has to be asked for.
func TestStartPrint_AMSLiteMixed(t *testing.T) {
	t.Parallel()

	c, f := connected(t, a2lLite(0xFFFF, nil), withSerial(a2lSerial))
	job := bambu.PrintJob{
		File: bambu.ExternalPrintFile("/a.gcode.3mf"), Plate: 1,
		Filaments: []bambu.Slot{liteSlot, bambu.UnusedSlot}, ExtrudersUsed: 1,
	}

	if err := c.StartPrint(t.Context(), job); !errors.Is(err, bambu.ErrUntried) || len(controls(f)) != 0 {
		t.Fatalf("StartPrint = %v, sent %+v", err, controls(f))
	}

	job.AllowUntried = true
	if err := c.StartPrint(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	if body := lastBody(t, f); !reflect.DeepEqual(body["ams_mapping"], []any{25.0, -1.0}) || body["use_ams"] != true {
		t.Errorf("mapping %v, use_ams %v", body["ams_mapping"], body["use_ams"])
	}
}

// The presence bit of a tray of the AMS lite is that of its number, 24 on.
func TestStatus_AMSLiteMixed(t *testing.T) {
	t.Parallel()

	mapping := []any{16<<8 | 1, 65535}
	c, _ := connected(t, a2lLite(0xFFFF, map[string]any{"mapping": mapping}), withSerial(a2lSerial))
	s := c.Status()

	unit, ok := s.Unit(16)
	if !ok || len(unit.Trays) != 2 || unit.Trays[0].Present || !unit.Trays[1].Present {
		t.Fatalf("unit = %+v, %v", unit, ok)
	}

	if want := []bambu.Slot{liteSlot, bambu.UnusedSlot}; !reflect.DeepEqual(s.JobSlots, want) {
		t.Errorf("job slots = %+v, want %+v", s.JobSlots, want)
	}
}
