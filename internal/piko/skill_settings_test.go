package piko

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gofrs/flock"
	"github.com/parallelworks/piko/settings"
)

func TestApplySavedDisabledSkillsMatchesExactWinnerIdentity(t *testing.T) {
	setTestHome(t)
	project := Skill{Name: "deploy", Source: SkillSourceProject, Dir: "/repo/.agents/skills/deploy"}
	noSaveErr(t, setSavedSkillDisabled(project, true))
	skills := map[string]Skill{
		"deploy": project,
		"other":  {Name: "other", Source: SkillSourceProject, Dir: "/repo/.agents/skills/other"},
	}
	applySavedDisabledSkills(skills)
	if !skills["deploy"].Disabled || skills["other"].Disabled {
		t.Fatalf("disabled states = %+v", skills)
	}
	replacement := map[string]Skill{
		"deploy": {Name: "deploy", Source: SkillSourceUser, Dir: "/home/.agents/skills/deploy"},
	}
	applySavedDisabledSkills(replacement)
	if replacement["deploy"].Disabled {
		t.Error("a different source/path winner inherited another skill's opt-out")
	}
}

// Skill trust and opt-out decisions that land together keep each other's entry in the file.
func TestConcurrentSkillDecisionsKeepEveryEntry(t *testing.T) {
	setTestHome(t)
	var wg sync.WaitGroup
	for i := range 16 {
		dir := filepath.Join(string(filepath.Separator), "skills", fmt.Sprintf("s%d", i))
		wg.Go(func() { noSaveErr(t, AddSavedTrustedSkill(dir, "hash")) })
		wg.Go(func() {
			noSaveErr(t, setSavedSkillDisabled(Skill{Name: fmt.Sprintf("s%d", i), Source: "user", ResourceDir: dir}, true))
		})
	}
	wg.Wait()

	saved := settings.LoadCode()
	if n := len(saved.TrustedSkills); n != 16 {
		t.Errorf("trusted skills = %d, want 16", n)
	}
	if n := len(saved.DisabledSkills); n != 16 {
		t.Errorf("disabled skills = %d, want 16", n)
	}
	var wgRemove sync.WaitGroup
	for i := range 8 {
		dir := filepath.Join(string(filepath.Separator), "skills", fmt.Sprintf("s%d", i))
		wgRemove.Go(func() { noSaveErr(t, RemoveSavedTrustedSkillDir(dir)) })
	}
	wgRemove.Wait()
	if n := len(settings.LoadCode().TrustedSkills); n != 8 {
		t.Errorf("trusted skills after removing half = %d, want 8", n)
	}
}

// Trusting a skill or opting out of one canonicalizes every directory before the settings lock, so a hung mount holds up no other save.
func TestSkillDirsAreCanonicalizedOutsideTheSettingsLock(t *testing.T) {
	setTestHome(t)
	stored := t.TempDir()
	skill := Skill{Name: "s", Source: SkillSourceUser, Dir: stored}
	noSaveErr(t, AddSavedTrustedSkill(stored, "old"))
	noSaveErr(t, setSavedSkillDisabled(skill, true))

	codePath, err := settings.ReadPath()
	if err != nil {
		t.Fatal(err)
	}
	var underLock []string
	prev := evalSymlinks
	evalSymlinks = func(path string) (string, error) {
		lock := flock.New(codePath + ".lock")
		if locked, err := lock.TryLock(); err != nil || !locked {
			underLock = append(underLock, path)
		} else {
			_ = lock.Unlock()
		}
		return prev(path)
	}
	t.Cleanup(func() { evalSymlinks = prev })

	noSaveErr(t, AddSavedTrustedSkill(stored, "new"))
	noSaveErr(t, setSavedSkillDisabled(skill, false))
	noSaveErr(t, RemoveSavedTrustedSkillDir(stored))
	evalSymlinks = prev
	if len(underLock) != 0 {
		t.Errorf("canonicalized %v while holding the settings lock", underLock)
	}
	if got := settings.LoadCode(); len(got.TrustedSkills) != 0 || len(got.DisabledSkills) != 0 {
		t.Errorf("skills after removing them = %+v, %+v; want none", got.TrustedSkills, got.DisabledSkills)
	}
}
