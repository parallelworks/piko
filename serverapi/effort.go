package serverapi

import (
	"slices"
	"strings"
)

// effortVocabulary is pw code's own scale, faster to smarter; each model runs a level at the nearest one it takes.
var effortVocabulary = []string{"low", "medium", "high", "xhigh", "max"}

// DefaultEffort is the level a session runs at until one is picked.
const DefaultEffort = "high"

// effortAliases are names pw code took before it had one scale of its own.
var effortAliases = map[string]string{"": DefaultEffort, "default": DefaultEffort, "none": "low", "minimal": "low"}

func EffortLevels() []string {
	return slices.Clone(effortVocabulary)
}

func ParseEffort(s string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	if level, ok := effortAliases[v]; ok {
		return level, true
	}
	if slices.Contains(effortVocabulary, v) {
		return v, true
	}
	return "", false
}

// ModelEffort is the level a model runs level at: the strongest it takes up to level, else its weakest.
// It is level itself for a model the platform doesn't know, and empty for one with no levels to pick.
func ModelEffort(level string, supported []string) string {
	if level == "" || len(supported) == 0 || slices.Contains(supported, level) {
		return level
	}
	want := slices.Index(effortVocabulary, level)
	best := ""
	for i, v := range effortVocabulary {
		if slices.Contains(supported, v) && (i <= want || best == "") {
			best = v
		}
	}
	return best
}

// EffortRunsAs is what to add to a notice naming level when the model runs it as something else.
func EffortRunsAs(level string, supported []string) string {
	switch runs := ModelEffort(level, supported); runs {
	case level:
		return ""
	case "":
		return ", though this model has no effort levels"
	default:
		return ", which this model runs as " + runs
	}
}
