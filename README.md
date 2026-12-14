# piko

**Prompt In, Knowledge Out.**

piko (*Parallel Interactive Knowledge Orchestrator*) is an open-source AI coding agent from Parallel Works.

Run piko on your laptop or a remote cluster. Give it a [goal](docs/goal.md):

> Cut this simulation’s runtime from six hours to three. Verify that the results match and show me
> the benchmarks.

piko can run several agents in parallel. While one profiles the solver, another traces disk I/O.
piko uses their findings to optimize the code and benchmark each change against the original.

Close your terminal and piko keeps working. With [remote control](docs/remote-control.md) enabled,
you can steer the same session from your phone through Parallel Works ACTIVATE.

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
