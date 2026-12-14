# piko

**Prompt in, Knowledge Out.**

piko is an AI coding agent from Parallel Works. Ask it to trace a failing test, fix the bug,
and run the suite again. It works where your code lives, from your laptop to a remote cluster.

piko stands for *Parallel Interactive Knowledge Orchestrator*.

## Install

With Go 1.27.5 or newer, install the standalone command:

```sh
go install github.com/parallelworks/piko/cmd/piko@latest
piko --version
piko
```

Make sure Go's binary directory (`GOBIN`, or `$(go env GOPATH)/bin` by default) is on your `PATH`.
Run `piko agents` to browse sessions or `piko --resume` to resume one.
Use `--context` to select a saved ACTIVATE sign-in shared with `pw`.
The standalone command does not require `pw`. For `attach` and `pod`, use `pw piko`.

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
- Docs: [docs/](docs)

Licensed under the Apache License 2.0; see [LICENSE](LICENSE).
