# Hooks in piko

piko runs user-configured **lifecycle hooks** — shell commands, HTTP endpoints, MCP
tools, or LLM prompts fired on agent events. A hook can observe what the agent is doing,
block an action, or rewrite it. The configuration schema is byte-compatible with Claude
Code's, so existing hook blocks paste in unchanged.

## Configuring hooks

Hooks live under a top-level `hooks` key, keyed by event name. Each event holds a list of
**matcher groups**, and each group holds a list of **hook definitions**:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "command": "~/.config/agents/hooks/bash-audit.sh", "timeout": 5 }
        ]
      }
    ],
    "Stop": [
      { "hooks": [{ "type": "prompt", "prompt": "Are the tests green? $ARGUMENTS" }] }
    ]
  }
}
```

`matcher` selects which occurrences a group runs for (see the event table's *Matcher* column);
omit it, or use `"*"`, to match every occurrence. Matchers are matched **exactly**, not as
substrings — `code-reviewer` does not match `my-code-reviewer-2`.

### Configuration paths and priority

Hooks are read from these files, from **lowest to highest priority**:

| Priority | File | Layer |
|---|---|---|
| 1 (lowest) | `~/.config/agents/settings.json` | user (vendor-neutral) |
| 2 | `~/.config/pw/code.json` | user |
| 3 | `<workspace>/.agents/settings.json` | project |
| 4 (highest) | `<repository>/.agents/settings.local.json` | local, git-ignored, shared by the repository's worktrees |

The pw-specific user file is `~/.config/pw/code.json`. On first access it is seeded from the
vendor-neutral `~/.config/agents/settings.json`. For most settings only `code.json` is read
after that seed, but hooks (plus `disableAllHooks` and `allowedEnvVars`) are always read live
from the vendor-neutral file too, so a hooks block kept there keeps working.

`<workspace>/.mcp.json` is not a hooks layer: piko reads only `mcpServers` from it, so a
`hooks` block there is ignored.

**Hooks are additive across all layers** — every layer's hooks for an event run; higher-priority
layers do not replace lower ones. Priority only decides the order hooks are listed in and which
value wins for the scalar keys below. (This differs from `mcpServers`, where the single
highest-priority file wins outright — see [`mcp.md`](mcp.md).) There is no
per-hook opt-out: a higher layer cannot disable one hook from a lower layer — the only levers are
user-level `disableAllHooks` and leaving a project's hooks untrusted.

Two scalar keys are honored from the **user layer only**; a project/local file that sets them is
warned about and ignored, so a cloned repo cannot weaken your guards or leak secrets:

- `disableAllHooks: true` — turns every hook off.
- `allowedEnvVars: ["MY_TOKEN", …]` — names the environment variables an HTTP hook may
  interpolate into its headers (`$VAR` / `${VAR}`). A reference to any other variable is a loud
  error, never a silent empty value.

Edits take effect on the next run, or immediately with `/hooks reload`.

### Trust: project hooks are gated

Project and local settings ship with a repo, so their hooks are arbitrary code from whoever
authored the clone. They stay **inert** until you trust the exact configuration:

1. Run `/hooks` and review the pending hooks (marked *untrusted*).
2. Run `/hooks trust` to enable them for this workspace.

Any later edit to the project hooks re-gates them — you must review and `/hooks trust` again.
Trust is bound to the exact bytes, so external changes count too: a teammate's commit or an
automated formatter touching a settings file silently re-gates the hooks until you re-trust.
User-level hooks are always active and never need trusting.

## Handler types

| `type` | Runs | Notes |
|---|---|---|
| `command` (default) | a shell command | Payload on stdin as JSON; exit code 2 blocks. Also gets `PW_PROJECT_DIR` / `CLAUDE_PROJECT_DIR` and runs with `cwd` = workspace. Terminal variables (`TERM_PROGRAM`, `ITERM_SESSION_ID`, `TMUX_PANE`, …) describe the terminal that last drove the session on this machine, not the daemon's. `"async": true` fires and forgets. |
| `http` | an HTTP POST | Payload as the body; `headers` may interpolate allowlisted env vars. Cross-origin redirects are refused. |
| `mcp_tool` | an MCP tool | `server` + `tool`, with `input` values interpolating `${payload.path}`. |
| `prompt` | one LLM completion | `$ARGUMENTS` expands to the payload JSON; reply `{"ok": bool, "reason": "…"}`. |
| `agent` | a bounded read-only mini-agent | Inspects the workspace, then returns the same `{"ok", "reason"}` verdict. A file its `prompt` names as `@file` is attached; one named in the event's input is not. |

Every payload carries a common envelope — `session_id`, `transcript_path`, `cwd`,
`hook_event_name`, `permission_mode` — plus the event-specific fields (Claude Code's exact
snake_case names). `permission_mode` is one of `readOnly`, `acceptEdits`, `auto`,
`bypassPermissions`, or `plan`. A `PermissionDenied` payload's `denial_source` says who denied
the call: `hook`, `mode`, `user`, `auto` (the auto-mode reviewer), or `unattended` (nobody could
answer the prompt, as in a `-p` run).

### Blocking and rewriting

Events marked *Blockable* in the table below can stop the action: a `command` hook exits 2, or
any hook returns `{"decision": "block", "reason": "…"}`. Hooks can also inject
`additionalContext` or replace the tool input / prompt via `updatedInput` (a rewritten tool call
is re-checked by the permission engine). For `PreToolUse` and `PermissionRequest`, a `prompt` /
`agent` guard that times out or returns garbage fails **closed** (deny) — a guard you can bypass
by breaking it is not a guard; every other event fails **open**.

In `auto` mode the reviewer answers a confirmation before `PermissionRequest` would fire, so the
event doesn't fire for a call the reviewer settles. Put a guard that must hold in every mode in
`PreToolUse`.

### Timeouts

Default timeout is **600s**, with shorter defaults for `SessionEnd` (30s), `UserPromptSubmit`
(30s), `MessageDisplay` (10s), `prompt` hooks (30s), and `agent` hooks (60s). Set `"timeout"`
(seconds) on any hook to override. On timeout the hook's process group is killed.

Stopping the turn also cuts off the hooks it waits on. A tool call whose `PreToolUse` or
`PermissionRequest` hook is cut off doesn't run, and a prompt whose `UserPromptSubmit` or
`UserPromptExpansion` hook is cut off doesn't reach a model.

## Supported events

All events below are valid in configuration and appear in the `/hooks` browser. **Dormant**
events parse and list but never fire yet — the feature they depend on does not exist in
piko — and light up automatically when it lands. Every other event fires today.

| Event | When it fires | Matcher | Blockable | Status |
|---|---|---|---|---|
| `SessionStart` | A new session is started (see [Blank sessions](#blank-sessions)) | `source` | | active |
| `SessionEnd` | The session ends | `reason` | | active |
| `Setup` | piko runs an init/maintenance mode | `trigger` | | **dormant** — needs an init/maintenance mode |
| `UserPromptSubmit` | The user submits a prompt | | ✅ | active |
| `UserPromptExpansion` | A custom command expands into a prompt | `command_name` | ✅ | active |
| `Stop` | Right before the agent concludes its response | | ✅ | active |
| `StopFailure` | A turn ends in an error | `error` | | active |
| `PreToolUse` | Before tool execution | `tool_name` | ✅ | active |
| `PostToolUse` | After tool execution | `tool_name` | ✅ | active |
| `PostToolUseFailure` | After a tool call fails | `tool_name` | | active |
| `PostToolBatch` | After a parallel batch of tool calls completes | | ✅ | active |
| `PermissionRequest` | Before a permission dialog is shown | `tool_name` | ✅ | active |
| `PermissionDenied` | A permission request is denied | `tool_name` | | active |
| `Notification` | A notification is sent | `notification_type` | | active |
| `MessageDisplay` | An assistant message is displayed | | | active |
| `SubagentStart` | A subagent starts | `agent_type` | | active |
| `SubagentStop` | Right before a subagent concludes its response | `agent_type` | ✅ | active |
| `TeammateIdle` | An agent teammate goes idle | | | **dormant** — needs agent teams |
| `TaskCreated` | A task is created | | | **dormant** — needs a task system |
| `TaskCompleted` | A task is completed | | | **dormant** — needs a task system |
| `ConfigChange` | Settings change mid-session | `source` | | active |
| `CwdChanged` | The working directory changes | | | **dormant** — the workspace is fixed for a run |
| `DirectoryAdded` | `/add-dir` adds a working directory mid-session (payload: `directory`, `source`) | `source` | | active |
| `FileChanged` | piko edits a workspace file | `file_path` | | active |
| `InstructionsLoaded` | Instruction files are loaded | `file_path` | | active |
| `WorktreeCreate` | A git worktree is created | | | **dormant** — needs worktree isolation |
| `WorktreeRemove` | A git worktree is removed | | | **dormant** — needs worktree isolation |
| `PreCompact` | Before conversation compaction | `trigger` | ✅ | active |
| `PostCompact` | After conversation compaction | `trigger` | | active |
| `Elicitation` | An MCP server requests user input | `server` | | **dormant** — needs MCP elicitation |
| `ElicitationResult` | An MCP elicitation request resolves | `server` | | **dormant** — needs MCP elicitation |

Nine events are dormant: `Setup`, `TeammateIdle`, `TaskCreated`, `TaskCompleted`, `CwdChanged`,
`WorktreeCreate`, `WorktreeRemove`, `Elicitation`, and `ElicitationResult`.
This list matches Claude Code's event registry exactly. Configuring a dormant event warns at
startup so a guard that can never fire is never silently mistaken for an armed one.

### Blank sessions

`/archive`, and archiving or deleting the open session from the agents list, leave the window on a
blank session. Its `SessionStart` and `InstructionsLoaded` hooks wait for its first turn, and the
`SessionStart` context joins the first prompt. A blank session closed before it runs a turn fires
neither `SessionStart` nor `SessionEnd`. If the daemon stops first, opening the session again fires
`SessionStart` with source `resume`, as for any saved session.

A saved session opened while the computer is signed in to another account than the session's holds
these hooks for its first turn too. It then fires `SessionStart` with source `resume`, or with
`clear` after a `/clear`. If it was saved without any messages, the source is `startup` either way.

`SessionStart` doesn't fire again if you open a session within 24 hours after piko unloaded it because
it was idle, or after an update took it over. It does if the daemon has stopped since, or was updated
after the session was unloaded.

## Reviewing hooks

- **`/hooks`** — opens an interactive browser: arrow-navigable event list → matcher groups →
  hooks → hook detail. It shows each hook's type, timeout, and source file, tags dormant events,
  marks untrusted project hooks, and lists recent hook activity. (Non-interactive `-p` runs print
  a text listing instead.)
- **`/hooks trust`** — enables the project hooks you just reviewed for this workspace.
- **`/hooks reload`** — re-reads all settings files mid-session (project hooks still need trust).

## Divergences from Claude Code

- `FileChanged` fires only for piko's own WriteFile/EditFile edits — there is no filesystem
  watcher.
- `ConfigChange` reports in-app changes with sources `model`, `permission_mode`, `allowlist`,
  `asklist`, and `denylist`;
  settings-file watching is not implemented (use `/hooks reload`).
- `tool_response` in `PostToolUse` payloads is the tool's text output (truncated to 50KB), not a
  structured object.
- The per-hook fields `if`, `statusMessage`, `once`, `shell`, and `asyncRewake` are recognized
  but not implemented — each is warned about and ignored, so an `if`-narrowed hook runs on every
  matched occurrence and an `asyncRewake` hook never wakes the agent.
- `permissionDecision: "defer"` (print-mode pause/resume in Claude Code) is treated as `"ask"`
  with a notice: interactive runs prompt, one-shot `-p` runs fail closed and deny the tool call.
- `suppressOutput` is accepted for schema compatibility but has no effect.
- `SessionEnd`'s default timeout is 30s (Claude Code: 1.5s) — slow cleanup hooks get to finish,
  at the cost of a slower quit.
