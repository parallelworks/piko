# Go package map

Piko is one Go module, `github.com/parallelworks/piko`. Both the standalone CLI and `pw` embed
its root package. Core imports Piko, never the reverse. When Piko needs a capability from the
embedding program, look in [`host`](../host) first.

## Where to start

| Change | Entry points |
| --- | --- |
| File content search | [`tools_grep.go`](../tools_grep.go) selects allowed paths and runs ripgrep. [`internal/grep`](../internal/grep) decodes ripgrep results and searches approved files in Go. |
| Standalone command and host setup | [`cmd/piko`](../cmd/piko) configures `piko.Cmd`, installs a `host.Host` and adds [`agents.Cmd`](../agents). Keep standalone-only flags and overrides here. [`command.go`](../command.go) drives unattended prompts; [`internal/oneshot`](../internal/oneshot) manages waits on background work between goal turns. |
| Skill metadata | [`skills.go`](../skills.go) discovers skills and sanitizes fields. [`internal/skillmeta`](../internal/skillmeta) decodes and validates YAML frontmatter and parses lists for skills and custom commands. |
| Input history | [`client_runner.go`](../client_runner.go) selects the current workspace for input recall. [`internal/inputhistory`](../internal/inputhistory) reads, appends and compacts local prompt history. |
| Turn execution and tool registration | [`agent.go`](../agent.go) runs turns; [`tools.go`](../tools.go) wires tools to the session and workspace. See [`backend`](../backend) for provider interfaces and [`permissions`](../permissions) for policy. |
| Streaming tool calls | [`stream.go`](../stream.go) handles provider events and dispatches calls. [`internal/toolcalls`](../internal/toolcalls) assembles argument fragments and reports ready calls in order. |
| Daemon and session lifecycle | [`server.go`](../server.go) owns live sessions and queues; [`session.go`](../session.go) defines saved session data. [`internal/hostkey`](../internal/hostkey) resolves stable machine keys for daemon state and session leases. |
| Pull request links and states | [`internal/prdetect`](../internal/prdetect) matches Bash commands to the pull or merge request URLs they print. [`internal/prstatus`](../internal/prstatus) looks up, caches and refreshes states via `gh` or `glab`. [`pull_request.go`](../pull_request.go) records links and shares state changes across sessions. |
| Client/server protocol | [`serverapi`](../serverapi) defines wire types shared by the daemon and [`tui`](../tui) without importing the agent. Check the [npm client](../packages/piko/CONTRIBUTING.md) for corresponding types and reducers. |
| Workspace diffs | [`workspace_diff.go`](../workspace_diff.go) reads checkpoints, Git and files on disk. [`internal/filediff`](../internal/filediff) compares file versions, builds hunks and limits the file list. |
| Git indexes | [`internal/gitindex`](../internal/gitindex) reads indexed submodule paths for the repository guard and finds split-index links for the read-only Git view. |
| Scheduled prompts | [`cron.go`](../cron.go) owns the scheduler and saved jobs. [`internal/cronspec`](../internal/cronspec) parses expressions and calculates times. |

## Compatibility checklist

- Keep existing public import paths and exported signatures. At v0.9.0 Core uses `piko.Cmd`,
  `piko.NewPromptSecretCmd` and `piko.ApiErrorMessage`, plus `agents`, `appdirs`, `conpty`,
  `exitstatus`, `host`, `ossandbox`, `owngit`, `podsources`, `problems`, `procgroup`, `serverapi`,
  `settings`, `tui` and `tunnel`. This is a consumer snapshot, not a list of the only public APIs.
  Core's development tooling also builds `./internal/fakeclaude/claude` as a command.
- Check both ways of running the CLI. The standalone target is `./cmd/piko`; `pw` registers
  commands directly. Preserve command names, flags, defaults and exit behavior.
- Keep wire and storage formats stable, including JSON names, omitted fields and how older
  sessions resume. A Go-only move should not require a protocol bump or a client update.
- Preserve the `@parallelworks/piko` root entry point, declarations and `./locales/*.json` exports.
  Keep the [coordinated Go and npm release](../.github/workflows/release-please.yml) intact;
  internal packages need neither a new module nor a separate version.

## Extracting code from the root

Follow Go's [mixed library and command layout](https://go.dev/doc/modules/layout). Keep the
importable `piko` API at the module root and the standalone executable in `cmd/piko`.
Group private implementations by responsibility under `internal`, with tests beside the
code they exercise. Import these packages directly rather than leaving private wrappers in
`piko`. Keep integration tests with the callers that own the behavior.

For example, [`internal/process`](../internal/process) owns the Unix and Windows implementations
of process liveness, daemon launch settings, socket creation masks and terminal restart.
The daemon decides when to start or hand off; session leases decide when to reclaim a holder.

Where a whole move would introduce an import cycle, start with the part that can take values
and return results without importing `piko`:

1. **Cron timing:** `cronspec.Parse`, `Schedule.Next` and `cronspec.Jitter` take expressions, IDs
   and times. [Lint](../.golangci.yaml) limits this package to the standard library. The root
   still owns the clock, locks, `SessionCron` JSON, missed-run policy and the check that an
   early one-shot won't fire in the past. See the [scheduler test commands](skills.md#testing-your-skills).
2. **Review arguments:** [`internal/reviewargs`](../internal/reviewargs) resolves `/code-review`
   arguments, returning the expanded text, typed changes and reviewer effort override.
   [`code_review_args.go`](../code_review_args.go) selects the built-in skill and reads defaults.
   Only user invocations save changes, applying them to the latest settings under lock.
3. **Notebook documents:** [`internal/notebookdoc`](../internal/notebookdoc) edits `.ipynb` cells,
   preserves unknown fields and renders notebook outputs. [`tools_notebook.go`](../tools_notebook.go)
   handles approvals, local and remote file access and kernel execution.

Each candidate can ship in its own PR. Run tests for the new package and its callers, then
`go build ./...`, `go vet ./...` and `golangci-lint run ./...`. The [Go workflow](../.github/workflows/go.yml)
already includes nested packages in its race tests and cross-builds.
