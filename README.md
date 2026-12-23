# piko

**Prompt In, Knowledge Out.**

piko (*Parallel Interactive Knowledge Orchestrator*) is an open-source AI coding agent from Parallel Works
built for massively parallel software development. From one session, you can put dozens of agents to
work on the same [goal](docs/goal.md):

> Our new solver is faster on average. Run all 10,000 simulations on the cluster. Find the cases
> that got slower, fix the regressions, and verify that the answers still match.

piko can submit the runs through your cluster’s scheduler, divide the regressions among agents,
and test competing fixes in isolated Git worktrees. Review the patch and the before-and-after
benchmarks in the same session.

Close your terminal and piko keeps working. With [remote control](docs/remote-control.md) enabled,
you can steer the same session from your phone through Parallel Works ACTIVATE.

## Install

On Linux or macOS, install piko with the Parallel Works CLI, `pw`:

```sh
curl -fsSL https://activate.parallel.works/cli/install.sh | bash
piko
```

The script puts `pw` in `~/.local/bin`, links `piko` beside it and tells you if that directory is not
on your `PATH`.

On Windows, install `pw` from PowerShell:

```powershell
$dir = "$env:LOCALAPPDATA\Programs\pw"
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
New-Item -ItemType Directory -Force $dir | Out-Null
curl.exe -fL "https://activate.parallel.works/cli/pw-windows-$arch.exe" -o "$dir\pw.exe"
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
$env:Path += ";$dir"
pw upgrade --platform-host activate.parallel.works
piko
```

`pw upgrade` adds `piko` beside `pw`. piko runs commands with `bash`, so install
[Git for Windows](https://gitforwindows.org) and put its `bin` directory, usually
`C:\Program Files\Git\bin`, on your system `PATH` ahead of `C:\Windows\System32`, where `bash` is WSL's.

Or, with Go 1.27.5 or newer, install the standalone command:

```sh
go install github.com/parallelworks/piko/cmd/piko@latest
piko --version
piko
```

Make sure Go's binary directory (`GOBIN`, or `$(go env GOPATH)/bin` by default) is on your `PATH`.
The standalone command does not require `pw`. For `attach` and `pod`, use `pw piko`.

With any of these, run `piko agents` to browse sessions or `piko --resume` to resume one.
Use `--context` to select a saved ACTIVATE sign-in shared with `pw`.

Besides ACTIVATE's models, a session can run on [inference servers](docs/inference-servers.md) you
configure, a Claude subscription through Claude Code (`--backend claude-code`), or a
[Google AI plan through Antigravity](docs/antigravity.md) (`--backend acp`).

## Run from source

```sh
go build -o piko ./cmd/piko
./piko --help
./piko
```

## Packages

- Go module: `github.com/parallelworks/piko` (the agent, its TUI and daemon; `host` is the interface a host program
  such as `pw` implements)
- npm package: [`@parallelworks/piko`](packages/piko), the session wire types and transcript reducers web clients share
- [Go package map and compatibility boundaries](docs/packages.md)
- Docs: [docs/](docs)

Licensed under the Apache License 2.0; see [LICENSE](LICENSE).
