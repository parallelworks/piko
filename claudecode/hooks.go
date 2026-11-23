package claudecode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/core/cmd/cli/cmd/code/procgroup"
)

// minHTTPHookVersion is the first Claude Code that honors onFailure, without which an HTTP hook that can't reach PW lets the tool run.
var minHTTPHookVersion = []int{2, 1, 295}

// ErrHookURLRefused is Claude Code's allowedHttpHookUrls setting refusing PW's permission hook.
var ErrHookURLRefused = errors.New("Claude Code's allowedHttpHookUrls setting refused pw code's permission hook")

const versionCheckTimeout = 10 * time.Second

type hookCheck struct {
	version string
	refused bool
}

// hookChecks holds each Claude Code executable's version; an update replaces the file, which checks again.
var hookChecks = struct {
	sync.Mutex
	byExecutable map[string]hookCheck
}{byExecutable: map[string]hookCheck{}}

func supportsHTTPHooks(version string) bool {
	number, _, _ := strings.Cut(strings.TrimSpace(version), " ")
	number, _, _ = strings.Cut(number, "-")
	parts := strings.Split(number, ".")
	if len(parts) != len(minHTTPHookVersion) {
		return false
	}
	parsed := make([]int, len(parts))
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return false
		}
		parsed[i] = n
	}
	return slices.Compare(parsed, minHTTPHookVersion) >= 0
}

func executableIdentity(binary string) (string, error) {
	path, err := exec.LookPath(executable(binary))
	if err != nil {
		return "", err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s\x00%d\x00%d", path, info.Size(), info.ModTime().UnixNano()), nil
}

// httpHooks reports whether the Claude Code cfg starts takes PW's per-tool hooks over HTTP, and the executable it checked.
func httpHooks(ctx context.Context, cfg Config) (string, bool) {
	identity, err := executableIdentity(cfg.Binary)
	if err != nil {
		return "", false
	}
	hookChecks.Lock()
	check, found := hookChecks.byExecutable[identity]
	hookChecks.Unlock()
	if !found {
		check.version = claudeVersion(ctx, cfg)
		if ctx.Err() != nil {
			return identity, false
		}
		hookChecks.Lock()
		if existing, raced := hookChecks.byExecutable[identity]; raced {
			check = existing
		} else {
			hookChecks.byExecutable[identity] = check
		}
		hookChecks.Unlock()
	}
	return identity, !check.refused && supportsHTTPHooks(check.version)
}

func forgetHookCheck(identity string) {
	hookChecks.Lock()
	defer hookChecks.Unlock()
	delete(hookChecks.byExecutable, identity)
}

func refuseHTTPHooks(identity string) {
	hookChecks.Lock()
	defer hookChecks.Unlock()
	check := hookChecks.byExecutable[identity]
	check.refused = true
	hookChecks.byExecutable[identity] = check
}

func claudeVersion(parent context.Context, cfg Config) string {
	ctx, cancel := context.WithTimeout(parent, versionCheckTimeout)
	defer cancel()
	cmd, err := command(ctx, cfg, "--version")
	if err != nil {
		return ""
	}
	cmd.Cancel = func() error { return procgroup.Kill(cmd) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// hookSettings registers PW's hooks. SessionStart and Stop stay commands: SessionStart takes no HTTP hook, and a failed HTTP Stop hook would let Claude stop past PW's boundary.
func hookSettings(cfg Config, endpoint, token string, overHTTP bool) map[string]any {
	command := map[string]any{"type": "command", "command": cfg.HookCommand, "timeout": 86400}
	perTool := command
	if overHTTP {
		perTool = map[string]any{"type": "http", "url": endpoint, "timeout": 86400, "onFailure": "block", "headers": map[string]string{"Authorization": "Bearer " + token}}
	}
	group := func(hook map[string]any) []any { return []any{map[string]any{"hooks": []any{hook}}} }
	hooks := map[string]any{"SessionStart": group(command), "PreToolUse": group(perTool), "PostToolUse": group(perTool), "PostToolUseFailure": group(perTool)}
	if cfg.Boundary != nil {
		hooks["PostToolBatch"], hooks["Stop"] = group(perTool), group(command)
	}
	settings := map[string]any{"hooks": hooks}
	if overHTTP {
		settings["allowedHttpHookUrls"] = []string{endpoint}
	}
	return settings
}

func refusesHookURL(event Event, endpoint string) bool {
	if event.Type != "user" {
		return false
	}
	refusal := []byte("HTTP hook blocked: " + endpoint + " does not match any pattern in allowedHttpHookUrls")
	for _, block := range event.Message.Content {
		if block.Type == "tool_result" && block.IsError && bytes.Contains(block.Content, refusal) {
			return true
		}
	}
	return false
}

// bypassProxy keeps Claude Code's requests to PW's loopback host off any proxy, which can't reach it.
func bypassProxy(environment []string, host string) []string {
	exclusions := []string{}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		value := ""
		for _, entry := range environment {
			if existing, found := strings.CutPrefix(entry, name+"="); found {
				value = existing
			}
		}
		if value != "" && !slices.Contains(exclusions, value) {
			exclusions = append(exclusions, value)
		}
	}
	merged := strings.Join(append(exclusions, host), ",")
	return append(environment, "NO_PROXY="+merged, "no_proxy="+merged)
}
