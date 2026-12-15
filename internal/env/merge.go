package env

import (
	"maps"
	"slices"
	"strings"
)

// Merge removes entries from base whose names match drop, then appends set in name order.
func Merge(base []string, drop func(name string) bool, set map[string]string) []string {
	out := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if !drop(name) {
			out = append(out, entry)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		out = append(out, name+"="+set[name])
	}
	return out
}
