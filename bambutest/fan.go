package bambutest

import (
	"maps"
	"slices"
)

// WithFan returns a copy of the device field of a status in which the air duct
// reports the fan of that number at percent.
func WithFan(device map[string]any, fan, percent int) map[string]any {
	out := maps.Clone(device)
	if out == nil {
		out = map[string]any{}
	}

	duct, _ := out["airduct"].(map[string]any)
	duct = maps.Clone(duct)

	if duct == nil {
		duct = map[string]any{}
	}

	part := map[string]any{"id": fan << 4, "state": percent}
	parts, _ := duct["parts"].([]any)
	parts = slices.Clone(parts)

	// The fan number is in the bits above the part type, which is 0 for a fan.
	i := slices.IndexFunc(parts, func(v any) bool {
		listed, _ := v.(map[string]any)

		return listed["id"] == fan<<4
	})
	if i < 0 {
		parts = append(parts, part)
	} else {
		parts[i] = part
	}

	duct["parts"] = parts
	out["airduct"] = duct

	return out
}
