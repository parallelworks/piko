package piko

import (
	"github.com/parallelworks/piko/internal/reviewargs"
	"github.com/parallelworks/piko/internal/skilldef"
	"github.com/parallelworks/piko/serverapi"
	"github.com/parallelworks/piko/settings"
)

const codeReviewSkillName = "code-review"

type codeReviewUpdate func(settings.CodeReviewSettings) settings.CodeReviewSettings

// withCodeReviewDefaults sets the built-in code-review skill's arguments and
// effort and returns what to change in the saved defaults, or nil when there
// is nothing to change. Any other skill passes through.
func withCodeReviewDefaults(skill skilldef.Skill, args, sessionEffort string) (skilldef.Skill, string, codeReviewUpdate) {
	if skill.Source != skilldef.SourceBuiltin || skill.Name != codeReviewSkillName {
		return skill, args, nil
	}
	saved := settings.CodeReviewSettings{}
	if c := settings.LoadCode().CodeReview; c != nil {
		saved = *c
	}
	args, typed, effort := reviewargs.Resolve(args, serverapi.PastePlaceholderRe, reviewargs.Defaults(saved), sessionEffort)
	if effort != "" {
		skill.Effort = effort
	}
	update := func(current settings.CodeReviewSettings) settings.CodeReviewSettings {
		return settings.CodeReviewSettings(typed.ApplyTo(reviewargs.Defaults(current)))
	}
	if update(saved) == saved {
		return skill, args, nil
	}
	return skill, args, update
}
