package claudecode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Complete runs an isolated subscription request without tools or saved history.
func Complete(ctx context.Context, cfg Config, prompt string, emit func(Event) error) error {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	if err := CheckSubscription(ctx, cfg); err != nil {
		return err
	}
	return recheckAfterFailure(ctx, cfg, runCompletion(ctx, cfg, prompt, emit))
}

func runCompletion(ctx context.Context, cfg Config, prompt string, emit func(Event) error) error {
	settings, err := json.Marshal(runtimeSettings(cfg))
	if err != nil {
		return err
	}
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--setting-sources", "", "--disable-slash-commands", "--no-session-persistence", "--settings", string(settings)}
	if cfg.Model != "" && cfg.Model != "default" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.Effort != "" && cfg.Effort != "default" {
		args = append(args, "--effort", cfg.Effort)
	}
	if cfg.SystemPrompt != "" {
		dir, err := privateDir("completion-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "system-prompt.txt")
		if err := os.WriteFile(path, []byte(cfg.SystemPrompt), 0600); err != nil {
			return err
		}
		args = append(args, "--system-prompt-file", path)
	}
	// Claude Code adds the files an @path in the prompt names, and a helper's prompt quotes text nobody typed.
	cfg.Env = append(environment(cfg), "CLAUDE_CODE_DISABLE_ATTACHMENTS=1")
	return streamCLI(ctx, cfg, args, strings.NewReader(prompt), nil, emit)
}
