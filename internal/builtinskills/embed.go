// Package builtinskills carries the first-party skills compiled into the pw
// binary, so product knowledge reaches every user without an install step.
package builtinskills

import _ "embed"

//go:embed activate/SKILL.md
var activate string

//go:embed code-review/SKILL.md
var codeReview string

//go:embed diagnose-run/SKILL.md
var diagnoseRun string

//go:embed security-review/SKILL.md
var securityReview string

// Skills returns each built-in skill's SKILL.md content keyed by skill name.
func Skills() map[string]string {
	return map[string]string{
		"activate":        activate,
		"code-review":     codeReview,
		"diagnose-run":    diagnoseRun,
		"security-review": securityReview,
	}
}
