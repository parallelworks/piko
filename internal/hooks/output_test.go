package hooks

import (
	"errors"
	"strings"
	"testing"
)

func cmdDef(cmd string) HookDef { return HookDef{Command: cmd, source: "test.json"} }

func TestInterpretExitZeroPlainStdout(t *testing.T) {
	// Context-injecting events take plain stdout as additionalContext.
	res := interpret(UserPromptSubmit, cmdDef("x"), execResult{stdout: []byte("extra context\n")})
	if res.addedContext != "extra context" {
		t.Errorf("UserPromptSubmit plain stdout should become context, got %q", res.addedContext)
	}
	res = interpret(SessionStart, cmdDef("x"), execResult{stdout: []byte("ctx")})
	if res.addedContext != "ctx" {
		t.Errorf("SessionStart plain stdout should become context, got %q", res.addedContext)
	}
	// Other events treat plain stdout as informational only.
	res = interpret(PostToolUse, cmdDef("x"), execResult{stdout: []byte("noise")})
	if res.addedContext != "" || res.block {
		t.Errorf("PostToolUse plain stdout must not inject context: %+v", res)
	}
}

func TestWorktreeCreateNamesItsPath(t *testing.T) {
	banner := "\x1b]0;title\x07\x1b[1;32mwelcome\x1b[0m\n/tmp/wt/feature  \n\n"
	if got := merge([]hookResult{interpret(WorktreeCreate, cmdDef("x"), execResult{stdout: []byte(banner)})}).WorktreePath; got != "/tmp/wt/feature" {
		t.Errorf("command hook path = %q", got)
	}
	reply := `{"hookSpecificOutput":{"hookEventName":"WorktreeCreate","worktreePath":"/tmp/wt/http"}}`
	if got := merge([]hookResult{interpret(WorktreeCreate, HookDef{Type: "http", URL: "http://x"}, execResult{stdout: []byte(reply)})}).WorktreePath; got != "/tmp/wt/http" {
		t.Errorf("http hook path = %q", got)
	}
	if out := merge([]hookResult{interpret(WorktreeCreate, cmdDef("x"), execResult{exitCode: 1, stderr: []byte("no")})}); out.WorktreePath != "" || len(out.HookErrors) != 1 {
		t.Errorf("a failed hook = %+v", out)
	}
}

func TestInterpretExitTwo(t *testing.T) {
	res := interpret(PreToolUse, cmdDef("x"), execResult{exitCode: 2, stderr: []byte("dangerous\n")})
	if !res.block || res.permission != PermissionDeny || res.permReason != "dangerous" {
		t.Errorf("PreToolUse exit 2 must deny: %+v", res)
	}

	res = interpret(Stop, cmdDef("x"), execResult{exitCode: 2, stderr: []byte("keep going")})
	if !res.block || res.blockReason != "keep going" {
		t.Errorf("Stop exit 2 must block (continue working): %+v", res)
	}

	// Non-blockable event: exit 2 is a plain non-blocking error.
	res = interpret(Notification, cmdDef("x"), execResult{exitCode: 2, stderr: []byte("nope")})
	if res.block || res.hookErr == nil {
		t.Errorf("Notification exit 2 must be non-blocking: %+v", res)
	}
}

func TestInterpretOtherExitNonBlocking(t *testing.T) {
	res := interpret(PreToolUse, cmdDef("x"), execResult{exitCode: 1, stderr: []byte("line one\nline two")})
	if res.block || res.hookErr == nil {
		t.Fatalf("exit 1 must be non-blocking: %+v", res)
	}
	if got := res.hookErr.Summary; !strings.Contains(got, "line one") || strings.Contains(got, "line two") {
		t.Errorf("summary should carry only the first stderr line: %q", got)
	}
}

func TestInterpretSpawnError(t *testing.T) {
	res := interpret(PreToolUse, cmdDef("x"), execResult{err: errors.New("boom")})
	if res.block || res.hookErr == nil {
		t.Errorf("spawn errors are non-blocking: %+v", res)
	}
}

func TestInterpretJSONOutput(t *testing.T) {
	t.Run("legacy decision block", func(t *testing.T) {
		res := interpret(PostToolUse, cmdDef("x"), execResult{stdout: []byte(`{"decision":"block","reason":"fix it"}`)})
		if !res.block || res.blockReason != "fix it" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("permissionDecision allow", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","permissionDecisionReason":"pre-approved"}}`)})
		if res.permission != PermissionAllow || res.block {
			t.Errorf("%+v", res)
		}
	})
	t.Run("permissionDecision defer maps to ask with a notice", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"defer","permissionDecisionReason":"hold"}}`)})
		if res.permission != PermissionAsk || res.permReason != "hold" {
			t.Errorf("%+v", res)
		}
		if !strings.Contains(res.systemMessage, `"defer"`) {
			t.Errorf("defer substitution must be surfaced: %+v", res)
		}
	})
	t.Run("unknown permissionDecision is surfaced, not dropped", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"permissionDecision":"pause"}}`)})
		if res.permission != "" || !strings.Contains(res.systemMessage, `"pause"`) {
			t.Errorf("%+v", res)
		}
	})
	t.Run("permissionDecision deny wins over legacy fields", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"decision":"","hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"no"}}`)})
		if res.permission != PermissionDeny || !res.block {
			t.Errorf("%+v", res)
		}
	})
	t.Run("updatedInput", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"updatedInput":{"command":"ls -la"}}}`)})
		if string(res.updatedInput) != `{"command":"ls -la"}` {
			t.Errorf("updatedInput = %s", res.updatedInput)
		}
	})
	t.Run("continue false", func(t *testing.T) {
		res := interpret(PostToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"continue":false,"stopReason":"done here","systemMessage":"warn"}`)})
		if !res.noContinue || res.stopReason != "done here" || res.systemMessage != "warn" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("additionalContext", func(t *testing.T) {
		res := interpret(UserPromptSubmit, cmdDef("x"), execResult{stdout: []byte(
			`{"suppressOutput":true,"hookSpecificOutput":{"additionalContext":"more"}}`)})
		if res.addedContext != "more" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("invalid json is a hook error, not silent fallback", func(t *testing.T) {
		res := interpret(UserPromptSubmit, cmdDef("x"), execResult{stdout: []byte(`{broken`)})
		if res.addedContext != "" || res.hookErr == nil || !strings.Contains(res.hookErr.Summary, "unparseable JSON") {
			t.Errorf("%+v", res)
		}
	})
	t.Run("truncated json names the cap", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(`{"decision":"blo`), truncated: true})
		if res.hookErr == nil || !strings.Contains(res.hookErr.Summary, "100KB cap") {
			t.Errorf("%+v", res)
		}
	})
}

func TestMergeRules(t *testing.T) {
	t.Run("deny beats ask beats allow", func(t *testing.T) {
		out := merge([]hookResult{
			{permission: PermissionAllow, permReason: "a"},
			{permission: PermissionDeny, permReason: "d"},
			{permission: PermissionAsk, permReason: "k"},
		})
		if out.Permission != PermissionDeny || out.PermissionReason != "d" {
			t.Errorf("%+v", out)
		}
	})
	t.Run("the first reason given for the decision is kept", func(t *testing.T) {
		for _, tc := range []struct {
			asks []string // each ask's reason, between two allows
			want string
		}{
			{[]string{"", "touches prod"}, "touches prod"},
			{[]string{" ", "touches prod"}, "touches prod"},
			{[]string{"costs money", "touches prod"}, "costs money"},
			{[]string{"", " "}, ""},
		} {
			results := []hookResult{{permission: PermissionAllow, permReason: "looks safe"}}
			for _, reason := range tc.asks {
				results = append(results, hookResult{permission: PermissionAsk, permReason: reason})
			}
			results = append(results, results[0])
			if out := merge(results); out.Permission != PermissionAsk || out.PermissionReason != tc.want {
				t.Errorf("asks %q: %s with reason %q, want %q", tc.asks, out.Permission, out.PermissionReason, tc.want)
			}
		}
	})
	t.Run("any noContinue wins, block reasons join", func(t *testing.T) {
		out := merge([]hookResult{
			{block: true, blockReason: "one"},
			{noContinue: true, stopReason: "halt"},
			{block: true, blockReason: "two"},
		})
		if out.Continue || out.StopReason != "halt" || out.BlockReason != "one\ntwo" {
			t.Errorf("%+v", out)
		}
	})
	t.Run("updatedInput last-finished wins", func(t *testing.T) {
		out := merge([]hookResult{
			{updatedInput: []byte(`b`), finished: 1},
			{updatedInput: []byte(`a`), finished: 0},
		})
		if string(out.UpdatedInput) != "b" {
			t.Errorf("want last-finished, got %s", out.UpdatedInput)
		}
	})
	t.Run("context concatenates in config order", func(t *testing.T) {
		out := merge([]hookResult{
			{addedContext: "first", finished: 5},
			{addedContext: "second", finished: 0},
		})
		if len(out.AdditionalContext) != 2 || out.AdditionalContext[0] != "first" {
			t.Errorf("%+v", out.AdditionalContext)
		}
	})
	t.Run("hook errors collected, never fatal", func(t *testing.T) {
		out := merge([]hookResult{
			{hookErr: &HookError{Summary: "oops"}},
			{},
		})
		if !out.Continue || out.Block || len(out.HookErrors) != 1 {
			t.Errorf("%+v", out)
		}
	})
	t.Run("empty results pass through", func(t *testing.T) {
		out := merge(nil)
		if !out.Continue || out.Block || out.Permission != "" {
			t.Errorf("%+v", out)
		}
	})
}

func TestPermissionRequestDecisionObject(t *testing.T) {
	t.Run("behavior allow with updatedInput", func(t *testing.T) {
		res := interpret(PermissionRequest, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow","updatedInput":{"command":"safe"}}}}`)})
		if res.permission != PermissionAllow || string(res.updatedInput) != `{"command":"safe"}` {
			t.Errorf("%+v", res)
		}
	})
	t.Run("behavior deny blocks", func(t *testing.T) {
		res := interpret(PermissionRequest, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"decision":{"behavior":"deny","message":"nope"}}}`)})
		if res.permission != PermissionDeny || !res.block || res.permReason != "nope" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("permissionDecision wins over decision object", func(t *testing.T) {
		res := interpret(PreToolUse, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"decision":{"behavior":"deny"},"permissionDecision":"allow"}}`)})
		if res.permission != PermissionAllow || res.block {
			t.Errorf("%+v", res)
		}
	})
	t.Run("ignored outside tool events", func(t *testing.T) {
		res := interpret(Stop, cmdDef("x"), execResult{stdout: []byte(
			`{"hookSpecificOutput":{"decision":{"behavior":"deny"}}}`)})
		if res.block || res.permission != "" {
			t.Errorf("%+v", res)
		}
	})
}

func TestPostToolBatchBlockable(t *testing.T) {
	res := interpret(PostToolBatch, cmdDef("x"), execResult{exitCode: 2, stderr: []byte("halt the loop")})
	if !res.block || res.blockReason != "halt the loop" {
		t.Errorf("exit 2 must block PostToolBatch: %+v", res)
	}
	res = interpret(PostToolBatch, cmdDef("x"), execResult{stdout: []byte(`{"decision":"block","reason":"enough"}`)})
	if !res.block || res.blockReason != "enough" {
		t.Errorf("decision block must block PostToolBatch: %+v", res)
	}
}

func TestUserPromptExpansionPlainStdoutIsContext(t *testing.T) {
	res := interpret(UserPromptExpansion, cmdDef("x"), execResult{stdout: []byte("remember the style guide")})
	if res.addedContext != "remember the style guide" {
		t.Errorf("%+v", res)
	}
}
