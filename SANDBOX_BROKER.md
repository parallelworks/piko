# Public reads from a local sandbox

On macOS, `pw piko sandbox --registry-access` permits reads from the public Go module proxy and npm registry. `--github-read` permits public repository and release metadata from the GitHub REST API. Use either flag, or both, before `--` and the command. They don't grant network access to other commands or to an agent session.

Run curl **inside** the sandbox so the inner shell expands `PW_SANDBOX_BROKER_SOCKET`:

```sh
pw piko sandbox --registry-access -- sh -c '/usr/bin/curl -qfsS --noproxy "*" --unix-socket "$PW_SANDBOX_BROKER_SOCKET" http://broker/go/golang.org/x/text/@v/list'
pw piko sandbox --registry-access -- sh -c '/usr/bin/curl -qfsS --noproxy "*" --unix-socket "$PW_SANDBOX_BROKER_SOCKET" http://broker/npm/react'
pw piko sandbox --github-read -- sh -c '/usr/bin/curl -qfsS --noproxy "*" --unix-socket "$PW_SANDBOX_BROKER_SOCKET" http://broker/github/repos/golang/go'
```

`broker` is a placeholder HTTP host, not a DNS name to connect to. The request travels over one Unix socket; pw holds the upstream connection. `-q` skips curl's config file and `--noproxy "*"` ignores proxy environment settings. The broker accepts only unauthenticated GET/HEAD requests to selected paths, not arbitrary URLs, writes, or private repositories. Requested names and versions are visible to the corresponding public service. Don't put secrets in them.

This is a curl interface, **not** transparent `go`, `npm` or `gh` integration. The flags do not configure those clients, set proxy variables, or enable general dependency installation. See the [broker's allowed routes](internal/registrybroker/README.md) for details or use [`pw piko sandbox-npm-ci --registry-access`](internal/registrybroker/npmci/README.md) to install a pinned npm project on macOS.

The broker disables host loopback even when `sandbox.allowLocalhost` is on. Its socket lives in a new owner-only directory under the macOS per-user cache, outside the sandbox's writable roots and pw state. It closes when the command returns or is canceled. If pw can't verify private parentage or apply Seatbelt, it refuses the command; it never retries with TCP, a temporary-directory socket, or without the sandbox. Linux and `--print` are not supported with these flags.
