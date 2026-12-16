package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHTTPHooksNeedAClaudeCodeThatBlocksWhenTheyFail(t *testing.T) {
	for version, want := range map[string]bool{
		"2.1.295 (Claude Code)": true,
		"2.1.325 (Claude Code)": true,
		"2.2.0 (Claude Code)":   true,
		"3.0.0":                 true,
		"10.0.0":                true,
		"2.1.296-beta.1":        true,
		"2.1.294 (Claude Code)": false,
		"2.0.999":               false,
		"1.9.400":               false,
		"":                      false,
		"2.1":                   false,
		"2.1.x":                 false,
		"Claude Code":           false,
		"v2.1.300":              false,
	} {
		require.Equal(t, want, supportsHTTPHooks(version), version)
	}
}

type recordedRun struct {
	Settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type      string            `json:"type"`
				Command   string            `json:"command"`
				URL       string            `json:"url"`
				Timeout   int               `json:"timeout"`
				OnFailure string            `json:"onFailure"`
				Headers   map[string]string `json:"headers"`
			} `json:"hooks"`
		} `json:"hooks"`
		AllowedHTTPHookURLs []string `json:"allowedHttpHookUrls"`
	} `json:"settings"`
	NoProxy      string `json:"NO_PROXY"`
	LowerNoProxy string `json:"no_proxy"`
}

func hookTypes(t *testing.T, run recordedRun) map[string]string {
	t.Helper()
	types := map[string]string{}
	for event, groups := range run.Settings.Hooks {
		require.Len(t, groups, 1, event)
		require.Len(t, groups[0].Hooks, 1, event)
		types[event] = groups[0].Hooks[0].Type
	}
	return types
}

func recordRun(t *testing.T, cfg Config) (recordedRun, error) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "settings.json")
	cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_SETTINGS_LOG="+log)
	err := Run(t.Context(), cfg, "hello", func(Event) error { return nil })
	var run recordedRun
	data, readErr := os.ReadFile(log)
	require.NoError(t, readErr)
	require.NoError(t, json.Unmarshal(data, &run))
	return run, err
}

func TestRunRegistersEachHookForTheClaudeCodeItStarts(t *testing.T) {
	for _, tt := range []struct {
		version  string
		overHTTP bool
	}{
		{"2.1.325", true},
		{"2.1.295", true},
		{"2.1.294", false},
		{"", false},
		{"unreleased", false},
	} {
		t.Run(tt.version, func(t *testing.T) {
			cfg := fakeConfig(t, "success")
			cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_VERSION="+tt.version, "PW_CLAUDE_TEST_INIT_VERSION=2.1.325", "NO_PROXY=corp.example.com", "no_proxy=")
			cfg.Boundary = func(context.Context, BoundaryRequest) (Decision, error) { return Decision{}, nil }
			run, err := recordRun(t, cfg)
			require.NoError(t, err)
			perTool := "command"
			if tt.overHTTP {
				perTool = "http"
			}
			require.Equal(t, map[string]string{"SessionStart": "command", "Stop": "command", "PreToolUse": perTool, "PostToolUse": perTool, "PostToolUseFailure": perTool, "PostToolBatch": perTool}, hookTypes(t, run))
			require.Equal(t, "corp.example.com,127.0.0.1", run.NoProxy)
			require.Equal(t, run.NoProxy, run.LowerNoProxy)
			pre := run.Settings.Hooks["PreToolUse"][0].Hooks[0]
			require.Equal(t, 86400, pre.Timeout)
			if !tt.overHTTP {
				require.Equal(t, cfg.HookCommand, pre.Command)
				require.Nil(t, run.Settings.AllowedHTTPHookURLs)
				return
			}
			require.Equal(t, "block", pre.OnFailure)
			require.True(t, strings.HasPrefix(pre.URL, "http://127.0.0.1:") && strings.HasSuffix(pre.URL, "/hook"), pre.URL)
			require.Regexp(t, `^Bearer [0-9a-f]{64}$`, pre.Headers["Authorization"])
			require.Equal(t, []string{pre.URL}, run.Settings.AllowedHTTPHookURLs)
		})
	}
}

func TestRunRefusesAClaudeCodeThatIsNotTheVersionItChecked(t *testing.T) {
	for _, reported := range []string{"2.1.200", ""} {
		t.Run(reported, func(t *testing.T) {
			cfg := fakeConfig(t, "success")
			dir := t.TempDir()
			versionFile, versionLog := filepath.Join(dir, "version"), filepath.Join(dir, "checks")
			require.NoError(t, os.WriteFile(versionFile, []byte("2.1.325"), 0600))
			cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_VERSION_FILE="+versionFile, "PW_CLAUDE_TEST_VERSION_LOG="+versionLog, "PW_CLAUDE_TEST_INIT_VERSION="+reported)
			var events []Event
			err := Run(t.Context(), cfg, "hello", func(e Event) error { events = append(events, e); return nil })
			require.ErrorContains(t, err, "Claude Code reports version")
			require.Empty(t, events, "a Claude Code that can let a failed hook through reached the conversation")

			require.NoError(t, os.WriteFile(versionFile, []byte(reported), 0600))
			run, err := recordRun(t, cfg)
			require.NoError(t, err)
			require.Equal(t, "command", hookTypes(t, run)["PreToolUse"])
			checks, err := os.ReadFile(versionLog)
			require.NoError(t, err)
			require.Equal(t, 2, strings.Count(string(checks), "version\n"), "the refused run kept the version it checked")
		})
	}
}

func TestRunEndsWhenClaudeCodeRefusesTheHookURL(t *testing.T) {
	cfg := fakeConfig(t, "hook-url-refused")
	cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_VERSION=2.1.325")
	err := Run(t.Context(), cfg, "hello", func(Event) error { return nil })
	require.ErrorIs(t, err, ErrHookURLRefused)
	cfg.Env = append(cfg.Env, "PW_CLAUDE_TEST_SCENARIO=success")
	run, err := recordRun(t, cfg)
	require.NoError(t, err)
	require.Equal(t, "command", hookTypes(t, run)["PreToolUse"], "a refused hook URL kept the HTTP hooks")
}

func TestHookVersionIsCheckedAgainWhenTheExecutableChanges(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "checks")
	script := func(name, version string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\necho version >> '"+log+"'\necho '"+version+" (Claude Code)'\n"), 0700))
		return path
	}
	checks := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "version\n")
	}
	link := filepath.Join(dir, "claude")
	require.NoError(t, os.Symlink(script("old", "2.1.200"), link))
	cfg := Config{Policy: allowClaude, Binary: link, Workspace: dir}
	for range 2 {
		_, overHTTP := httpHooks(t.Context(), cfg)
		require.False(t, overHTTP)
	}
	require.Equal(t, 1, checks())

	require.NoError(t, os.Remove(link))
	newer := script("new", "2.1.325")
	old, err := os.Stat(filepath.Join(dir, "old"))
	require.NoError(t, err)
	// An installer that keeps the archive's timestamps can leave both versions the same size and age.
	require.NoError(t, os.Chtimes(newer, old.ModTime(), old.ModTime()))
	require.NoError(t, os.Symlink(newer, link))
	_, overHTTP := httpHooks(t.Context(), cfg)
	require.True(t, overHTTP, "an update that moved the link kept the old version")
	require.Equal(t, 2, checks())

	script("new", "2.1.201")
	_, overHTTP = httpHooks(t.Context(), cfg)
	require.False(t, overHTTP, "an update that rewrote the file kept the old version")
	require.Equal(t, 3, checks())

	script("new", "2.1.325")
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "new"), later, later))
	_, overHTTP = httpHooks(t.Context(), cfg)
	require.True(t, overHTTP, "a same-size update kept the old version")
	require.Equal(t, 4, checks())

	refused := errors.New("refused")
	_, overHTTP = httpHooks(t.Context(), Config{Policy: func(context.Context) error { return refused }, Binary: script("blocked", "2.1.325"), Workspace: dir})
	require.False(t, overHTTP)
	require.Equal(t, 4, checks(), "checked the version of a Claude Code its policy refuses")
}
