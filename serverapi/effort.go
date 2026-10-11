package serverapi

import (
	"slices"
	"strings"
)

// effortVocabulary runs faster to smarter and must match the gateway's in cmd/ingress/internal/aiclient/effort.go.
var effortVocabulary = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortLevels offers every level for a model the platform doesn't know, which the gateway passes through.
func EffortLevels(supported []string) []string {
	return slices.DeleteFunc(slices.Clone(effortVocabulary), func(v string) bool {
		return len(supported) > 0 && !slices.Contains(supported, v)
	})
}

// EffortChoices is the labels /effort accepts for a model, for usage and error text.
func EffortChoices(supported []string) []string {
	return append([]string{"default"}, EffortLevels(supported)...)
}

// ParseEffort checks against the full vocabulary; callers check what the model supports.
func ParseEffort(s string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "default" {
		return "", true
	}
	if slices.Contains(effortVocabulary, v) {
		return v, true
	}
	return "", false
}

func EffortDisplay(value string) string {
	if value == "" {
		return "default"
	}
	return value
}
