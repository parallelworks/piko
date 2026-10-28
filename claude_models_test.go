package code

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v7"
)

func TestClaudeModelsFromDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	countFile := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", countFile)
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	ls.agent.SetModelCatalog([]parallelworks.ModelEntry{{ID: "owner:provider/model", ReasoningEfforts: []string{"medium"}}})
	runner := rig.runner(t, ls.id)
	models, err := runner.LocalModels(t.Context(), false)
	if err != nil || len(models) != 2 || models[1].ID != "claude-code/claude-sonnet-test" || *models[1].Name != "Sonnet test" || !slices.Equal(models[1].ReasoningEfforts, []string{"low", "high"}) {
		t.Fatalf("models=%+v error=%v", models, err)
	}
	if err := ls.applySettings(t.Context(), serverapi.SessionSettingsPatch{Model: new(models[1].ID)}, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ls.agent.SupportedEfforts(), []string{"low", "high"}) {
		t.Fatalf("model efforts=%v", ls.agent.SupportedEfforts())
	}
	if got := ls.agent.effortsFor("owner:provider/model"); !slices.Equal(got, []string{"medium"}) {
		t.Fatalf("Claude catalog replaced platform metadata: %v", got)
	}
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"new-model","displayName":"New model"}]`)
	models, err = runner.LocalModels(t.Context(), false)
	if err != nil || len(models) != 2 {
		t.Fatalf("cache missed: %+v %v", models, err)
	}
	models, err = runner.LocalModels(t.Context(), true)
	if err != nil || len(models) != 1 || models[0].ID != "claude-code/new-model" {
		t.Fatalf("refresh=%+v %v", models, err)
	}
	count, err := os.ReadFile(countFile)
	if err != nil || strings.Count(string(count), "fetch") != 2 {
		t.Fatalf("discoveries=%q %v", count, err)
	}
	ls.agent.claudeModels.mu.Lock()
	ls.agent.claudeModels.expires = time.Now().Add(-time.Second)
	ls.agent.claudeModels.mu.Unlock()
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"after-expiry","displayName":"After expiry"}]`)
	models, err = runner.LocalModels(t.Context(), false)
	if err != nil || len(models) != 1 || models[0].ID != "claude-code/after-expiry" {
		t.Fatalf("expired cache=%+v %v", models, err)
	}
	t.Setenv("PW_CLAUDE_MODELS_ERROR", "1")
	if _, err := runner.LocalModels(t.Context(), true); err == nil {
		t.Fatal("discovery failed without surfacing an error")
	}
}

func TestClaudeModelCacheConcurrentLoads(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	countFile := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", countFile)
	var cache claudeModelCache
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			models, err := cache.load(t.Context(), false)
			if err == nil && len(models) != 2 {
				err = fmt.Errorf("received %d models", len(models))
			}
			results <- err
		}()
	}
	close(start)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	count, err := os.ReadFile(countFile)
	if err != nil || strings.Count(string(count), "fetch") != 1 {
		t.Fatalf("concurrent discoveries=%q %v", count, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cache.load(ctx, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fetch=%v", err)
	}
}
