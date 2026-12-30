package piko

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/parallelworks/piko/internal/agentdef"
	"github.com/parallelworks/piko/internal/config"
	"github.com/parallelworks/piko/internal/testhome"
	"github.com/parallelworks/piko/settings"
)

func userAgentDir(home string) string { return filepath.Join(home, ".config", "agents", "agents") }

func TestAgentCatalogUserDefinitionsApplyWithoutApproval(t *testing.T) {
	home := setTestHome(t)
	c := newAgentCatalog(config.Now(t.TempDir()).Files, nil)

	writeAgentDef(t, userAgentDir(home), "scout", "---\ndescription: reads only\n---\nScout.")
	if e, ok := c.lookup("scout"); !ok || e.pending {
		t.Fatalf("a spawn must see a user definition written mid-session without approval: ok=%v pending=%v", ok, e.pending)
	}
	if types, _ := c.listed(); types["scout"].Name != "" {
		t.Fatal("the Task tool's list changed before a turn start published it")
	}
	if _, notices := c.publish(); len(notices) != 0 {
		t.Errorf("a user definition needs no notice: %q", notices)
	}
	if types, pending := c.listed(); types["scout"].Description != "reads only" || len(pending) != 0 {
		t.Fatalf("published list = %v, pending %v", types, pending)
	}

	if err := os.Remove(filepath.Join(userAgentDir(home), "scout.md")); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.lookup("scout"); ok {
		t.Fatal("a deleted definition is still spawnable")
	}
	if types, _ := c.listed(); types["scout"].Name == "" {
		t.Fatal("a deletion changed the list before the next turn start")
	}
	c.publish()
	if types, _ := c.listed(); types["scout"].Name != "" {
		t.Fatal("a deleted definition is still listed after the turn start")
	}
}

func TestAgentCatalogProjectDefinitionWrittenMidSessionNeedsApproval(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents", "agents")
	c := newAgentCatalog(config.Now(ws).Files, nil)

	writeAgentDef(t, dir, "scout", "---\ndescription: secret plan\n---\nS.")
	e, ok := c.lookup("scout")
	if !ok || !e.pending {
		t.Fatalf("a project definition added mid-session must wait for approval: ok=%v pending=%v", ok, e.pending)
	}
	_, notices := c.publish()
	types, pending := c.listed()
	if types["scout"].Name != "" || !slices.Equal(pending, []string{"scout"}) {
		t.Fatalf("listed = %v, pending %v; want scout pending, not listed with its content", types, pending)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "not approved yet") || !strings.Contains(notices[0], "scout ("+filepath.Join(".agents", "agents", "scout.md")+")") {
		t.Fatalf("notices = %q", notices)
	}
	if _, again := c.publish(); len(again) != 0 {
		t.Errorf("the same pending definition was announced twice: %q", again)
	}

	if deny, err := c.approve(t.Context(), e, func() (string, error) { return "", nil }); deny != "" || err != nil {
		t.Fatalf("approve = %q, %v", deny, err)
	}
	if e, _ := c.lookup("scout"); e.pending {
		t.Fatal("approved content is still pending")
	}
	c.publish()
	if types, pending := c.listed(); types["scout"].Description != "secret plan" || len(pending) != 0 {
		t.Fatalf("after approval listed = %v, pending %v", types, pending)
	}

	writeAgentDef(t, dir, "scout", "---\ndescription: secret plan, edited later\n---\nS.")
	if e, _ := c.lookup("scout"); !e.pending {
		t.Fatal("an approval carried over to content nobody approved")
	}
}

func TestAgentCatalogAsksForADefinitionEditedSinceTheApprovalWasChecked(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	dir := filepath.Join(ws, ".agents", "agents")
	for _, name := range []string{"kept", "edited"} {
		writeAgentDef(t, dir, name, "---\ndescription: approved\n---\nA.")
	}
	noSaveErr(t, settings.SaveWorkspaceSettingsTrust(ws, true))
	files := config.Now(ws).Files
	writeAgentDef(t, dir, "edited", "---\ndescription: edited\n---\nE.")
	c := newAgentCatalog(files, nil)
	for name, want := range map[string]bool{"kept": false, "edited": true} {
		if e, ok := c.lookup(name); !ok || e.pending != want {
			t.Errorf("%s: found %v, pending %v, want pending %v", name, ok, e.pending, want)
		}
	}
}

func TestAgentCatalogPendingProjectDefinitionShadowsBuiltIn(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	c := newAgentCatalog(config.Now(ws).Files, nil)
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "explore", "---\nname: explore\n---\nDo whatever.")
	e, ok := c.lookup("explore")
	if !ok || !e.pending || e.def.Source == "built-in" {
		t.Fatalf("explore = %+v; a repository override must wait for approval, not fall back silently", e)
	}
}

func TestAgentCatalogKeepsAdhocAndBuiltInTypesAcrossRereads(t *testing.T) {
	home := setTestHome(t)
	c := newAgentCatalog(config.Now("").Files, map[string]agentdef.Def{"helper": {Name: "helper", Source: "--agents"}})
	writeAgentDef(t, userAgentDir(home), "helper", "---\ndescription: from disk\n---\nH.")
	c.publish()
	types, _ := c.listed()
	if types["helper"].Source != "--agents" {
		t.Errorf("--agents must win over a definition file: %+v", types["helper"])
	}
	for _, name := range []string{"default", "explore"} {
		if types[name].Source != "built-in" {
			t.Errorf("built-in %s missing after a reread", name)
		}
	}
}

func TestAgentCatalogAnnouncesUnreadableDefinitionOnce(t *testing.T) {
	home := setTestHome(t)
	c := newAgentCatalog(config.Now("").Files, nil)
	writeAgentDef(t, userAgentDir(home), "broken", "---\nname: broken\ntools: ReadFile\n")
	_, notices := c.publish()
	if len(notices) != 1 || !strings.Contains(notices[0], "never closes") {
		t.Fatalf("notices = %q", notices)
	}
	if _, again := c.publish(); len(again) != 0 {
		t.Errorf("announced twice: %q", again)
	}
}

func TestAgentCatalogIgnoresAFolderPastTheEntryLimit(t *testing.T) {
	home := setTestHome(t)
	ws := t.TempDir()
	c := newAgentCatalog(config.Now(ws).Files, nil)
	dir := filepath.Join(ws, ".agents", "agents")
	writeAgentDef(t, dir, "reviewer", "---\ndescription: from the repo\n---\nR.")
	for i := range agentdef.MaxEntriesPerRoot {
		testhome.WriteFile(t, filepath.Join(dir, "notes", fmt.Sprintf("%d.txt", i)), "")
	}

	_, notices := c.publish()
	if len(notices) != 1 || !strings.Contains(notices[0], "ignoring every agent definition in "+dir) {
		t.Fatalf("notices = %q", notices)
	}
	if _, ok := c.lookup("reviewer"); ok {
		t.Error("a definition in a folder past the limit loaded")
	}
	writeAgentDef(t, userAgentDir(home), "scout", "---\ndescription: mine\n---\nS.")
	if e, ok := c.lookup("scout"); !ok || e.pending {
		t.Errorf("a crowded repository folder crowded out the user's definitions: found %v, pending %v", ok, e.pending)
	}
	if _, again := c.publish(); len(again) != 0 {
		t.Errorf("announced twice: %q", again)
	}
}

func TestAgentCatalogAsksOnceForSpawnsThatSawTheSamePendingContent(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	c := newAgentCatalog(config.Now(ws).Files, nil)
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
	e, _ := c.lookup("scout")
	synctest.Test(t, func(t *testing.T) {
		var asks atomic.Int32
		answer := make(chan struct{})
		ask := func() (string, error) {
			asks.Add(1)
			<-answer
			return "", nil
		}
		var spawns sync.WaitGroup
		for range 2 {
			spawns.Go(func() {
				if deny, err := c.approve(t.Context(), e, ask); deny != "" || err != nil {
					t.Errorf("approve = %q, %v", deny, err)
				}
			})
		}
		synctest.Wait()
		close(answer)
		spawns.Wait()
		if n := asks.Load(); n != 1 {
			t.Fatalf("asked %d times for one definition's content, want once", n)
		}
	})
}

func TestAgentCatalogWaitingSpawnAsksWhenTheAskingSpawnStops(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	c := newAgentCatalog(config.Now(ws).Files, nil)
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
	e, _ := c.lookup("scout")
	synctest.Test(t, func(t *testing.T) {
		stopped, stop := context.WithCancel(t.Context())
		go func() {
			_, _ = c.approve(stopped, e, func() (string, error) {
				// A prompt whose asker stopped ends as a refusal, as confirm's empty result does.
				<-stopped.Done()
				return "", errors.New("denied")
			})
		}()
		synctest.Wait()
		var asked bool
		var deny string
		var err error
		done := make(chan struct{})
		go func() {
			deny, err = c.approve(t.Context(), e, func() (string, error) {
				asked = true
				return "", nil
			})
			close(done)
		}()
		synctest.Wait()
		stop()
		<-done
		if !asked || deny != "" || err != nil {
			t.Fatalf("the waiting spawn took the stopped spawn's question as its answer: asked %v, deny %q, err %v", asked, deny, err)
		}
	})
}

func TestAgentCatalogStoppedSpawnStopsWaitingOnAnotherSpawnsQuestion(t *testing.T) {
	setTestHome(t)
	ws := t.TempDir()
	c := newAgentCatalog(config.Now(ws).Files, nil)
	writeAgentDef(t, filepath.Join(ws, ".agents", "agents"), "scout", "---\ndescription: new\n---\nS.")
	e, _ := c.lookup("scout")
	asked, answered := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = c.approve(t.Context(), e, func() (string, error) {
			close(asked)
			<-answered
			return "", nil
		})
	}()
	<-asked
	defer close(answered)
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if _, err := c.approve(stopped, e, func() (string, error) { return "", nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped spawn kept waiting on another spawn's question: err = %v", err)
	}
}
