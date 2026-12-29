package piko

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/parallelworks/piko/internal/claudecode"
	"github.com/parallelworks/piko/serverapi"
	parallelworks "github.com/parallelworks/sdk/go/v8"
)

func TestClaudeModelsFromDaemon(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	countFile := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", countFile)
	// A known window keeps the session's window lookup out of the discovery count.
	if err := claudecode.RecordContextWindow("", "opus", 200_000); err != nil {
		t.Fatal(err)
	}
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ls.agent.Model(); got != "claude-code/opus" {
		t.Fatalf("a new session asked for Claude Code's default runs on %q, want the model it recommends", got)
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

func TestClaudeModelNamesNameDefaultForTheModelItRuns(t *testing.T) {
	tests := map[string]struct {
		catalog []claudecode.ModelInfo
		want    map[string]string
	}{
		"default resolves to a listed model": {
			catalog: []claudecode.ModelInfo{
				{Value: "default", ResolvedModel: "claude-opus-5-5", DisplayName: "Default (recommended)"},
				{Value: "opus", ResolvedModel: "claude-opus-5-5", DisplayName: "Opus 5.5"},
				{Value: "claude-opus-5", ResolvedModel: "claude-opus-5", DisplayName: "Opus 5"},
				{Value: "haiku", ResolvedModel: "claude-haiku-5-5"},
			},
			want: map[string]string{"claude-code/default": "Opus 5.5", "claude-code/opus": "Opus 5.5", "claude-code/claude-opus-5": "Opus 5", "claude-code/haiku": "haiku"},
		},
		"default resolves to no listed model": {
			catalog: []claudecode.ModelInfo{
				{Value: "default", ResolvedModel: "claude-opus-test", DisplayName: "Default (recommended)"},
				{Value: "sonnet", DisplayName: "Sonnet 5.5"},
			},
			want: map[string]string{"claude-code/default": "Default (recommended)", "claude-code/sonnet": "Sonnet 5.5"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := claudeModelNames(tt.catalog); !maps.Equal(got, tt.want) {
				t.Fatalf("names = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestClaudeSessionNamesItsModelFromTheDaemonCatalog(t *testing.T) {
	rig := newClientTestRig(t)
	installClaudeTestBinary(t)
	countFile := filepath.Join(t.TempDir(), "discoveries")
	t.Setenv("PW_CLAUDE_MODELS_COUNT", countFile)
	t.Setenv("PW_CLAUDE_MODELS_JSON", `[{"value":"default","resolvedModel":"claude-opus-test","displayName":"Default (recommended)"},{"value":"opus","resolvedModel":"claude-opus-test","displayName":"Opus test"},{"value":"sonnet","resolvedModel":"claude-sonnet-test","displayName":"Sonnet test"}]`)
	// The launch picker loads the catalog before any session exists.
	launch := NewDeferredClientRunner(t.Context(), rig.dial, rig.sdk, serverapi.CreateSessionRequest{Workspace: rig.ws, Backend: "native"}, rig.ws, false)
	if _, err := launch.LocalModels(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if err := claudecode.RecordContextWindow("", "opus", 200_000); err != nil {
		t.Fatal(err)
	}
	ls, err := rig.server.createSession(NewSessionId(), serverapi.CreateSessionRequest{Workspace: rig.ws, Model: "claude-code/default"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.runner(t, ls.id).ModelName("claude-code/default"); got != "Opus test" {
		t.Fatalf("default is named %q, want the model it runs", got)
	}
	reply, err := ls.agent.HandleSlashCommand(t.Context(), "model", "sonnet")
	if got := announced(ls.agent); err != nil || reply != "" || !slices.Equal(got, []string{"Model changed to: Sonnet test"}) {
		t.Fatalf("reply=%q announced=%q err=%v", reply, got, err)
	}
	if count, err := os.ReadFile(countFile); err != nil || strings.Count(string(count), "fetch") != 1 {
		t.Fatalf("discoveries=%q %v; the session must reuse the daemon's catalog", count, err)
	}
}

func TestClaudeModelCacheRetriesAfterOwnerCancellation(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	synctest.Test(t, func(t *testing.T) {
		cfg := claudecode.Config{Policy: func(context.Context) error { return nil }}
		// Warm the shared subscription check so the inline request blocks in discovery itself.
		if err := claudecode.CheckSubscription(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		var cache claudeModelCache
		inline, cancel := context.WithCancel(t.Context())
		go func() {
			_, err := cache.loadConfig(inline, false, claudecode.Config{Policy: func(ctx context.Context) error {
				<-ctx.Done()
				return errors.New("discovery interrupted")
			}})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("inline discovery error = %v, want cancellation", err)
			}
		}()
		synctest.Wait()
		go func() {
			models, err := cache.loadConfig(t.Context(), false, cfg)
			if err != nil || len(models) != 2 {
				t.Errorf("picker models = %+v, error = %v", models, err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
	})
}

func TestClaudeModelCacheListsModelsAfterJoiningAFetchBegunWhileSignedOut(t *testing.T) {
	setTestHome(t)
	installClaudeTestBinary(t)
	synctest.Test(t, func(t *testing.T) {
		var cache claudeModelCache
		release := make(chan struct{})
		go func() {
			_, err := cache.loadConfig(t.Context(), false, claudecode.Config{Policy: func(context.Context) error {
				<-release
				return claudecode.ErrSignInRequired
			}})
			if !errors.Is(err, claudecode.ErrSignInRequired) {
				t.Errorf("fetch begun while signed out: error = %v, want sign-in required", err)
			}
		}()
		synctest.Wait()
		go func() {
			models, err := cache.loadConfig(t.Context(), false, claudecode.Config{Policy: func(context.Context) error { return nil }})
			if err != nil || len(models) != 2 {
				t.Errorf("models once signed in = %+v, error = %v", models, err)
			}
		}()
		synctest.Wait()
		close(release)
		synctest.Wait()
	})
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
			models, err := cache.loadConfig(t.Context(), false, claudecode.Config{Policy: func(context.Context) error { return nil }})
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
	if _, err := cache.loadConfig(ctx, true, claudecode.Config{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fetch=%v", err)
	}
}
