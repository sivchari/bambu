package bambu

import (
	"math"
	"strconv"
	"strings"
)

// object, list and the number helpers read the loosely typed reports: the same
// field is a string or a number depending on model and firmware.
type object = map[string]any

func obj(v any) object {
	m, _ := v.(object)

	return m
}

func list(v any) []any {
	l, _ := v.([]any)

	return l
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

func number(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)

		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func num(v any) float64 {
	f, _ := number(v)

	return f
}

func integer(v any) int { return int(num(v)) }

func optional(v any) *int {
	f, ok := number(v)
	if !ok {
		return nil
	}

	return new(int(f))
}

// unpack splits a temperature field that holds the target in its high and the
// current value in its low 16 bits.
func unpack(v any) (Temperature, bool) {
	f, ok := number(v)
	if !ok || f < 0 {
		return Temperature{}, false
	}

	n := uint64(f)

	return Temperature{Current: float64(n & 0xFFFF), Target: float64((n >> 16) & 0xFFFF)}, true
}

// listsByID are the arrays whose partial reports carry only the changed
// elements, keyed by id. Every other array is sent whole.
var listsByID = map[string]bool{
	"ams.ams":              true,
	"ams.ams.tray":         true,
	"vir_slot":             true,
	"device.extruder.info": true,
}

const trayPath = "ams.ams.tray"

// Limits on what partial reports can add up to, far above what a printer
// reports, so that a broken one cannot grow the status without end.
const (
	maxElements = 64   // of a list in listsByID
	maxFields   = 1024 // of an object
)

// merge applies the fields of a partial report to the status. path is the
// position of dst, empty at the top.
func merge(dst, src object, path string) {
	for k, v := range src {
		if _, ok := dst[k]; !ok && len(dst) >= maxFields {
			continue
		}

		key := k
		if path != "" {
			key = path + "." + k
		}

		switch value := v.(type) {
		case object:
			if old, ok := dst[k].(object); ok {
				merge(old, value, key)

				continue
			}
		case []any:
			if old, ok := dst[k].([]any); ok && listsByID[key] {
				dst[k] = mergeByID(old, value, key)

				continue
			}
		}

		dst[k] = v
	}
}

func mergeByID(dst, src []any, path string) []any {
	index := make(map[string]int, len(dst))
	for i, v := range dst {
		if id := str(obj(v)["id"]); id != "" {
			index[id] = i
		}
	}

	for _, v := range src {
		element := obj(v)

		// An element without an id cannot be matched by a later report.
		id := str(element["id"])
		if id == "" {
			continue
		}

		// A tray entry that only identifies a tray is how the printer says that
		// nothing is in it.
		emptyTray := path == trayPath
		for k := range element {
			emptyTray = emptyTray && (k == "id" || k == "state")
		}

		i, ok := index[id]
		switch {
		case !ok:
			if len(dst) < maxElements {
				index[id] = len(dst)
				dst = append(dst, v)
			}
		case emptyTray:
			dst[i] = v
		default:
			if old := obj(dst[i]); old != nil {
				merge(old, element, path)
			}
		}
	}

	return dst
}
