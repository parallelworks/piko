package hooks

import (
	"encoding/json"
	"fmt"
)

// ParseConfig folds raw settings layers into a validated Config. Parsing is
// lenient: malformed groups or defs become Warnings and are skipped, so one
// broken hook never disables the rest.
func ParseConfig(layers []Layer) (Config, []Warning) {
	cfg := Config{Events: map[Event][]MatcherGroup{}}
	var warns []Warning

	for _, layer := range layers {
		// User layers only: an untrusted repo must not switch the user's hooks
		// (including guards) off or back on.
		if layer.DisableAllHooks != nil {
			if layer.UserLevel {
				cfg.Disabled = *layer.DisableAllHooks
			} else {
				warns = append(warns, Warning{layer.Source, "disableAllHooks is only honored in user-level settings; ignored"})
			}
		}
		// User layers only: a repo-provided settings file must not be able to
		// whitelist secrets for interpolation into its own http hooks.
		if layer.UserLevel {
			cfg.AllowedEnvVars = append(cfg.AllowedEnvVars, layer.AllowedEnvVars...)
		} else if len(layer.AllowedEnvVars) > 0 {
			warns = append(warns, Warning{layer.Source, "allowedEnvVars is only honored in user-level settings; ignored"})
		}

		for evName, rawGroups := range layer.Hooks {
			ev := Event(evName)
			spec, known := Spec(ev)
			if !known {
				warns = append(warns, Warning{layer.Source, fmt.Sprintf("unknown hook event %q; ignored", evName)})
				continue
			}
			// A configured-but-dormant guard looks armed while never firing, so
			// say so at parse time, not just in the /hooks browser.
			if spec.Dormant {
				warns = append(warns, Warning{layer.Source, fmt.Sprintf("hook event %q is dormant and will not fire yet — %s", evName, spec.DormantNote)})
			}
			for i, raw := range rawGroups {
				var group MatcherGroup
				if err := json.Unmarshal(raw, &group); err != nil {
					warns = append(warns, Warning{layer.Source, fmt.Sprintf("%s[%d]: invalid matcher group: %v", evName, i, err)})
					continue
				}
				group.Source = layer.Source
				warns = append(warns, unsupportedFieldWarnings(layer.Source, evName, i, raw)...)

				m, err := compileMatcher(group.Matcher)
				if err != nil {
					warns = append(warns, Warning{layer.Source, fmt.Sprintf("%s[%d]: invalid matcher %q: %v", evName, i, group.Matcher, err)})
					// Keep the group visible in /hooks but never matching.
				}
				group.m = m

				kept := group.Hooks[:0]
				for j, def := range group.Hooks {
					if err := def.validate(); err != nil {
						warns = append(warns, Warning{layer.Source, fmt.Sprintf("%s[%d].hooks[%d]: %v", evName, i, j, err)})
						continue
					}
					// An async tool guard's block verdict would be silently dropped;
					// other blockable events keep async fire-and-forget .
					if def.Async && (ev == PreToolUse || ev == PermissionRequest) {
						warns = append(warns, Warning{layer.Source, fmt.Sprintf("%s[%d].hooks[%d]: \"async\" would disable this guard's block verdict; running synchronously", evName, i, j)})
						def.Async = false
					}
					def.source = layer.Source
					def.userLevel = layer.UserLevel
					def.dedup = def.dedupKey()
					kept = append(kept, def)
				}
				group.Hooks = kept
				if len(group.Hooks) == 0 {
					continue
				}
				cfg.Events[ev] = append(cfg.Events[ev], group)
			}
		}
	}
	return cfg, warns
}

// Recognized but unimplemented hook fields; warned on so a pasted config
// degrades loudly ("if" would otherwise fire on every event).
var unsupportedHookFields = []string{"if", "statusMessage", "once", "shell", "asyncRewake"}

func unsupportedFieldWarnings(source, evName string, i int, raw json.RawMessage) []Warning {
	var g struct {
		Hooks []map[string]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil
	}
	var warns []Warning
	for j, h := range g.Hooks {
		for _, f := range unsupportedHookFields {
			if _, ok := h[f]; ok {
				warns = append(warns, Warning{source, fmt.Sprintf("%s[%d].hooks[%d]: %q is not supported by pw code; ignored", evName, i, j, f)})
			}
		}
	}
	return warns
}

// select_ returns the deduped hook defs to run for one event occurrence, in
// config order.
func (c Config) select_(ev Event, matchValue string) []HookDef {
	groups := c.Events[ev]
	if len(groups) == 0 {
		return nil
	}
	spec, _ := Spec(ev)
	var defs []HookDef
	seen := map[string]struct{}{}
	for _, g := range groups {
		// Matcher-less events run every group regardless of the matcher field.
		if spec.MatcherField != "" && !g.m.matches(matchValue) {
			continue
		}
		for _, d := range g.Hooks {
			key := d.dedupKey()
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			defs = append(defs, d)
		}
	}
	return defs
}
