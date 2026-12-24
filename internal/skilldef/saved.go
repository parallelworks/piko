package skilldef

import (
	"slices"
	"strings"

	"github.com/parallelworks/piko/settings"
)

// SavedTrust returns what the user trusted as canonical path → hash: a skill's directory and bundle hash, or a custom command's file and content hash.
func SavedTrust() map[string]string {
	saved := settings.LoadCode().TrustedSkills
	trusted := make(map[string]string, len(saved))
	for _, s := range saved {
		if dir := CanonicalDir(s.Directory); dir != "" && s.SHA256 != "" {
			trusted[dir] = s.SHA256
		}
	}
	return trusted
}

// SaveTrust records trust for a skill's directory at its complete-bundle hash,
// or for a custom command's file at its content hash; trusting an edited one
// again replaces the old hash.
func SaveTrust(dir, hash string) error {
	if hash == "" {
		return nil
	}
	dir = CanonicalDir(dir)
	canonical := canonicalTrustedSkillDirs()
	return settings.UpdateCodeTrustedSkills(func(saved []settings.TrustedSkill) []settings.TrustedSkill {
		return append(withoutTrustedSkillDir(saved, dir, canonical), settings.TrustedSkill{Directory: dir, SHA256: hash})
	})
}

// RemoveTrust forgets the trust saved for a skill's directory or a custom command's file.
func RemoveTrust(dir string) error {
	dir = CanonicalDir(dir)
	canonical := canonicalTrustedSkillDirs()
	return settings.UpdateCodeTrustedSkills(func(saved []settings.TrustedSkill) []settings.TrustedSkill {
		return withoutTrustedSkillDir(saved, dir, canonical)
	})
}

func canonicalTrustedSkillDirs() map[string]string {
	return canonicalSkillDirs(settings.LoadCode().TrustedSkills, func(s settings.TrustedSkill) string { return s.Directory })
}

func withoutTrustedSkillDir(saved []settings.TrustedSkill, dir string, canonical map[string]string) []settings.TrustedSkill {
	return slices.DeleteFunc(saved, func(s settings.TrustedSkill) bool {
		return sameSkillDir(canonical, s.Directory, dir)
	})
}

// canonicalSkillDirs runs before the settings lock, so a hung mount cannot hold every save.
func canonicalSkillDirs[T any](saved []T, dir func(T) string) map[string]string {
	canonical := make(map[string]string, len(saved))
	for _, s := range saved {
		canonical[dir(s)] = CanonicalDir(dir(s))
	}
	return canonical
}

// sameSkillDir reports whether saved is dir, comparing an entry newer than canonical as written.
func sameSkillDir(canonical map[string]string, saved, dir string) bool {
	c, ok := canonical[saved]
	return saved == dir || (ok && c == dir)
}

// ApplyDisabled marks the skills the user turned off.
func ApplyDisabled(skills map[string]Skill) {
	disabled := settings.LoadCode().DisabledSkills
	for name, skill := range skills {
		skill.Disabled = slices.ContainsFunc(disabled, func(saved settings.DisabledSkill) bool {
			return saved.Name == skill.Name &&
				saved.Source == string(skill.Source) &&
				CanonicalDir(saved.Directory) == skill.ResourceRoot()
		})
		skills[name] = skill
	}
}

// SetDisabled saves whether the user turned skill off. The entry holds the skill's name, source and directory, so another of the same name stays as it is.
func SetDisabled(skill Skill, disabled bool) error {
	dir := skill.ResourceRoot()
	canonical := canonicalSkillDirs(settings.LoadCode().DisabledSkills, func(s settings.DisabledSkill) string { return s.Directory })
	return settings.UpdateCodeDisabledSkills(func(saved []settings.DisabledSkill) []settings.DisabledSkill {
		saved = slices.DeleteFunc(saved, func(entry settings.DisabledSkill) bool {
			return entry.Name == skill.Name &&
				entry.Source == string(skill.Source) &&
				sameSkillDir(canonical, entry.Directory, dir)
		})
		if disabled {
			saved = append(saved, settings.DisabledSkill{
				Name: skill.Name, Source: string(skill.Source), Directory: dir,
			})
		}
		slices.SortFunc(saved, func(a, b settings.DisabledSkill) int {
			if n := strings.Compare(a.Source, b.Source); n != 0 {
				return n
			}
			if n := strings.Compare(a.Name, b.Name); n != 0 {
				return n
			}
			return strings.Compare(a.Directory, b.Directory)
		})
		return saved
	})
}
