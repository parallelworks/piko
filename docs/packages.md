# Go package map

Piko is one Go module, `github.com/parallelworks/piko`. Both the standalone CLI and `pw` embed
its root package. Core imports Piko, never the reverse. When Piko needs a capability from the
embedding program, look in [`host`](../host) first.

## Module-root API

The root package exposes four entry points for embedding Piko:

- `piko.Cmd` is the `*cobra.Command` for the Piko CLI.
- `piko.AgentsCmd` is the `*cobra.Command` that browses and manages Piko sessions on this machine.
- `piko.NewPromptSecretCmd` creates the hidden credential prompt command for the TUI.
- `piko.ApiErrorMessage` extracts a user-facing message from an API error.

The application and its tests live in [`internal/piko`](../internal/piko).
[`internal/agents`](../internal/agents) implements `piko.AgentsCmd` and calls `internal/piko` directly.

## Where to start

| Change | Entry points |
| --- | --- |
| File content search | [`tools_grep.go`](../internal/piko/tools_grep.go) selects allowed paths and runs ripgrep. [`internal/grep`](../internal/grep) decodes ripgrep results and searches approved files in Go. |
| Standalone command and host setup | [`cmd/piko`](../cmd/piko) configures `piko.Cmd`, installs a `host.Host` and adds [`piko.AgentsCmd`](../internal/agents). Keep standalone-only flags and overrides here. [`command.go`](../internal/piko/command.go) drives unattended prompts; [`internal/oneshot`](../internal/oneshot) manages waits on background work between goal turns. |
| Skills and custom commands | [`internal/skilldef`](../internal/skilldef) finds and parses skills and custom commands, fills in the argument and shell placeholders in their text without running any command itself, and saves which of them the user trusts and which skills are turned off. Its `Activation` records a skill a session activated. [`internal/skillmeta`](../internal/skillmeta) decodes and validates a skill's YAML frontmatter and parses lists for both. [`skill_runtime.go`](../internal/piko/skill_runtime.go) tracks which skills a session trusts and has active, [`skill_invocation.go`](../internal/piko/skill_invocation.go) expands a skill and runs the shell commands in it, and [`skill_messages.go`](../internal/piko/skill_messages.go) marks the messages that carry one. |
| Subagent definitions | [`internal/agentdef`](../internal/agentdef) finds and parses definition files and holds the built-in types. [`agent_catalog.go`](../internal/piko/agent_catalog.go) keeps each session's types and asks before a project definition nobody approved runs; [`agents.go`](../internal/piko/agents.go) parses `--agents` JSON. |
| Input history | [`client_runner.go`](../internal/piko/client_runner.go) selects the current workspace for input recall. [`internal/inputhistory`](../internal/inputhistory) reads, appends and compacts local prompt history. |
| Hooks | [`internal/hooks`](../internal/hooks) parses hook settings, keeps a project's hooks off until the user trusts them, runs the hooks an event matches and merges their results. Its `ResolvePermissionRequest` lets a hook answer a confirmation before a person is asked. [`hooks_wiring.go`](../internal/piko/hooks_wiring.go) connects it to a session: it loads the hook settings and builds the engine, which the code behind each event calls. Command hooks start with the variables of the terminal the session is driven from, which `Terminal` in [`internal/env`](../internal/env) keeps. |
| Settings files | [`internal/config`](../internal/config) reads the user's and the workspace's settings files, merges them with the organization's and lists their permission rules, hooks, MCP servers, additional directories and mistakes. A workspace's own files wait for the user's approval, except its ask and deny rules. The public [`settings`](../settings) package defines the format, saves changes and records approvals. |
| Settings paths and JSON persistence | [`internal/configdirs`](../internal/configdirs) resolves the vendor-neutral user settings path. [`internal/jsonkeep`](../internal/jsonkeep) preserves unknown JSON fields when settings and session headers are saved. |
| Replacing files | [`internal/atomicfile`](../internal/atomicfile) writes a temporary file beside the target and renames it, so a reader never sees half a file. Its `Replace` keeps the mode of the file it replaces. The first time a process replaces a file in a folder, it also removes temporary files there that are over an hour old. |
| State directory | [`appdirs`](../appdirs) resolves it. [`internal/statedirs`](../internal/statedirs) locates the sessions, plans, worktrees, `agy` folders and daemon sockets piko keeps in it. [`internal/pathguard`](../internal/pathguard) lists what a remote turn can't change there, and [`shell_sandbox.go`](../internal/piko/shell_sandbox.go) what a sandboxed command can reach. |
| Turn execution and tool registration | [`agent.go`](../internal/piko/agent.go) runs turns; [`tools.go`](../internal/piko/tools.go) wires tools to the session and workspace. See [`internal/backend`](../internal/backend) for provider interfaces and [`internal/permissions`](../internal/permissions) for policy. |
| Approvals | [`internal/approval`](../internal/approval) holds what settles a call that needs approval: the function that asks a person, the answer or refusal that comes back, the reviewer that answers in auto mode, and the decision to record. [`auto_review.go`](../internal/piko/auto_review.go) runs the reviewer, and [`tool_decisions.go`](../internal/piko/tool_decisions.go) keeps a session's decisions. |
| Bash command checks | [`tools_bash.go`](../internal/piko/tools_bash.go) decides what a command needs confirmed. [`internal/shellscan`](../internal/shellscan) expands its words as bash would: the paths they name, the directories it moves to and where its git calls look for a repository. [`internal/pathguard`](../internal/pathguard) checks those paths against protected files and the deny and ask rules. [`internal/localsession`](../internal/localsession) finds the commands that open a piko session the daemon takes as local, which a remote turn may not run. [`internal/gitguard`](../internal/gitguard) checks those repositories for programs their config, hooks or submodules name, catches git config writes that name one and builds the git config that switches nested repositories' programs off. Its `Baseline` holds what the workspace's own repository named for git to run when the session started, so a command asks once the repository names anything more. Its read-only `View` runs git against a private copy of a worktree's metadata, so the repository's own config never runs a program. [`internal/env`](../internal/env) builds the environment the command starts with. |
| Workspace paths | [`internal/fspath`](../internal/fspath) resolves a path through its symbolic links, including a parent that doesn't exist yet, expands a leading `~` and checks whether it lies under given directories. [`internal/pathguard`](../internal/pathguard) says whether a path is protected, as piko's configuration, the user's settings and repository metadata are, or covered by a deny or ask rule, for file tools and Bash commands alike. [`file_access.go`](../internal/piko/file_access.go) applies that to a file tool and asks where it must. Deny rules also cover the files a prompt names, as `@file` or as an image's path, and a text file is attached only when its resolved path is in the workspace, or a link in the workspace leads to it in a folder `/add-dir` added. |
| Model requests and replies | [`internal/inference`](../internal/inference) keeps the inference servers registered on this computer, sends a conversation to one of them or to ACTIVATE, as chat completions or over the Responses API, and collects the streamed reply. [`turn_work.go`](../internal/piko/turn_work.go) checks the turn's token budget first, and [`agent.go`](../internal/piko/agent.go) retries a request that fails. |
| Stopped turns and stalls | [`internal/turnstop`](../internal/turnstop) says why a turn stopped before it finished, from the cause its context was canceled with, and cuts off one that stops making progress. [`subagent.go`](../internal/piko/subagent.go) runs subagents under that watchdog. |
| Streaming tool calls | [`internal/toolcalls`](../internal/toolcalls) assembles argument fragments and reports ready calls in order. [`reply_calls.go`](../internal/piko/reply_calls.go) runs those calls while the rest of the reply streams. |
| Message content | [`internal/chatcontent`](../internal/chatcontent) defines the text and image parts of a chat message and reads its content in any form: a plain string, parts built in this process, or parts reloaded from a saved session. |
| Images for the model | [`internal/modelimage`](../internal/modelimage) defines the image a prompt or tool result carries, reads one from a file and fits it to the size the model accepts. [`internal/clipimage`](../internal/clipimage) resizes and encodes it. [`images.go`](../internal/piko/images.go) makes the previews clients show. |
| Daemon and session lifecycle | [`server.go`](../internal/piko/server.go) owns live sessions and queues; [`session.go`](../internal/piko/session.go) defines saved session data. [`internal/hostkey`](../internal/hostkey) holds the stable key and the hostname this machine goes by, for daemon state, session leases and saved commands. |
| Pull request links and states | [`internal/prdetect`](../internal/prdetect) matches Bash commands to the pull or merge request URLs they print. [`internal/prstatus`](../internal/prstatus) looks up, caches and refreshes states via `gh` or `glab`. [`pull_request.go`](../internal/piko/pull_request.go) records links and shares state changes across sessions. |
| Client/server protocol | [`serverapi`](../serverapi) defines wire types shared by the daemon and [`internal/tui`](../internal/tui) without importing the agent. Check the [npm client](../packages/piko/CONTRIBUTING.md) for corresponding types and reducers. |
| Workspace diffs | [`workspace_diff.go`](../internal/piko/workspace_diff.go) reads checkpoints, files on disk and Git, through the read-only `View` in [`internal/gitguard`](../internal/gitguard). [`internal/filediff`](../internal/filediff) compares file versions, builds hunks and limits the file list. |
| Git indexes | [`internal/gitindex`](../internal/gitindex) reads indexed submodule paths for the repository guard in [`internal/gitguard`](../internal/gitguard) and finds split-index links for its read-only Git view. |
| Git repositories | [`internal/gitrepo`](../internal/gitrepo) reads folders as git does when it looks for a repository, and the settings a git config file holds. Its `Output` runs git for a command that only reads, with the options in [`owngit`](../owngit). |
| Scheduled prompts | [`cron.go`](../internal/piko/cron.go) owns the scheduler and saved jobs. [`internal/cronspec`](../internal/cronspec) parses expressions and calculates times. |
| Text helpers | [`internal/textutil`](../internal/textutil) shortens text and strips terminal control characters from it, formats durations, keeps a command's output to a fixed size, makes random identifiers, and parses and orders task ids. |

## Compatibility checklist

- Preserve the embedding API and the import paths and signatures that Core uses.
  Core imports the root package and `appdirs`, `conpty`, `exitstatus`, `host`, `ossandbox`,
  `owngit`, `podsources`, `problems`, `procgroup`, `serverapi`, `settings` and `tunnel`.
  Core's development tooling also builds `./internal/fakeclaude/claude`.
- Check both ways of running the CLI when changing command names, flags, defaults, or exit
  behavior. The standalone target is `./cmd/piko`; `pw` registers commands directly.
- Preserve the docs generator's linker setting, `-X github.com/parallelworks/piko/templates.generatingDocs=true`.
  [Help normalization](../templates/normalizers.go) runs at package initialization, so the
  generator sets this string at link time to retain Markdown.
- Keep wire and storage formats stable, including JSON names, omitted fields and how older
  sessions resume.
- Preserve the `@parallelworks/piko` root entry point, declarations and `./locales/*.json` exports.
  Keep the [coordinated Go and npm release](../.github/workflows/release-please.yml) intact;
  internal packages need neither a new module nor a separate version.

## Working on the implementation

Follow Go's [mixed library and command layout](https://go.dev/doc/modules/layout). Keep the
embedding API at the module root and the standalone executable in `cmd/piko`. Group
implementation code by responsibility under `internal`, with tests beside the code they exercise.
Import internal packages directly rather than adding wrappers to the public root package.
Keep integration tests with the callers that own the behavior.

For example, [`internal/process`](../internal/process) owns the Unix and Windows implementations
of process liveness, daemon launch settings, socket creation masks and terminal restart.
The daemon decides when to start or hand off; session leases decide when to reclaim a holder.

Where a whole move would introduce an import cycle, start with the part that can take values
and return results without importing `internal/piko`:

1. **Cron timing:** `cronspec.Parse`, `Schedule.Next` and `cronspec.Jitter` take expressions, IDs
   and times. [Lint](../.golangci.yaml) limits this package to the standard library. The application
   owns the clock, locks, `SessionCron` JSON, missed-run policy and the check that an
   early one-shot won't fire in the past. See the [scheduler test commands](skills.md#testing-your-skills).
2. **Review arguments:** [`internal/reviewargs`](../internal/reviewargs) resolves `/code-review`
   arguments, returning the expanded text, typed changes and reviewer effort override.
   [`code_review_args.go`](../internal/piko/code_review_args.go) selects the built-in skill and reads defaults.
   Only user invocations save changes, applying them to the latest settings under lock.
3. **Notebook documents:** [`internal/notebookdoc`](../internal/notebookdoc) edits `.ipynb` cells,
   preserves unknown fields and renders notebook outputs.
   [`tools_notebook.go`](../internal/piko/tools_notebook.go) handles approvals, local and remote
   file access and kernel execution.

From the repository root, run the application tests with `go test ./internal/piko`. For an
extraction, test the new package and its callers, then run `go build ./...`, `go vet ./...` and
`golangci-lint run ./...`. The [Go workflow](../.github/workflows/go.yml) includes nested packages
in its race tests and cross-builds.
