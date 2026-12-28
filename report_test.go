package bambu

import (
	"strconv"
	"testing"
)

// A printer, or whoever answers as one, cannot grow the state without bound.
func TestMerge_Bounded(t *testing.T) {
	t.Parallel()

	state := object{"vir_slot": []any{}, "gcode_state": "IDLE"}

	for i := range 10 * maxElements {
		id := strconv.Itoa(i)
		merge(state, object{"vir_slot": []any{
			object{"id": id}, object{"id": id}, object{"tray_type": "PLA"}, "junk",
		}}, "")
	}

	for i := range 2 * maxFields {
		merge(state, object{"junk" + strconv.Itoa(i): 1.0}, "")
	}

	// What is listed already is still updated.
	merge(state, object{"vir_slot": []any{object{"id": "0", "tray_type": "PETG"}}, "gcode_state": "RUNNING"}, "")

	if len(state) != maxFields || state["gcode_state"] != "RUNNING" {
		t.Errorf("%d fields, gcode_state %v", len(state), state["gcode_state"])
	}

	slots := list(state["vir_slot"])
	if len(slots) != maxElements || str(obj(slots[0])["tray_type"]) != "PETG" {
		t.Errorf("%d elements, the first %v", len(slots), slots[0])
	}
}
