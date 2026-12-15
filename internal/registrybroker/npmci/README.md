# Install a pinned npm project through the macOS broker

From a project with a trusted `package.json` and a matching npm v3 `package-lock.json`:

```sh
pw piko sandbox-npm-ci --registry-access
```

This runs `npmCi.ts` inside `pw piko sandbox --registry-access`, where the command reaches no network but its own broker socket. It needs a Node.js that runs TypeScript without flags (22.18 or later) and npm on `PATH`.

For each distinct pinned package, the adapter builds the registry's tarball path **from the package name and exact version**. The lockfile's `resolved` must be exactly the matching public HTTPS URL. The adapter reads the tarball through the broker and checks it against the lock's SHA-512 before npm sees it. npm gets only those verified files, through `npm cache add` into a temporary private cache. Stock `npm ci --offline --ignore-scripts` then installs from that cache, with audit, funding messages and update checks off. As usual, `npm ci` replaces the project's `node_modules`; it doesn't update the lockfile, and no shared npm cache is written.

Supported: a non-workspace project whose dependencies are all pinned public registry packages, scoped and nested `node_modules` entries included. Not supported: version resolution, lock generation, aliases, git/URL/file dependencies, workspaces, bundled entries, an `npm-shrinkwrap.json` (which `npm ci` would install in place of the checked lock) and lifecycle scripts. A package that needs its install script may not work after installation. Package names and versions in the lock are sent to the public registry, optional dependencies included, but not an optional package whose `os`, `cpu` or `libc` this machine fails, which `npm ci` skips too. A matching hash shows the tarball is the one the lock names, not that the package is safe. Seatbelt is the boundary, not the adapter. There's no Linux socket grant and no `gh` or Go adapter.

Limits: a 2 MiB lockfile, 256 distinct tarballs (the broker's per-command request cap), 16 MiB per archive, 64 MiB compressed in all, and 30 seconds per broker request. These don't bound what an archive expands to; npm extracts it, scripts off, inside the sandbox.

## Tests

From the repository root, `node --test internal/registrybroker/npmci/npmCi.test.ts` checks how the lock maps to tarballs. On macOS, `go test -run TestSeatbeltOfflineNpmCi ./internal/registrybroker` runs the adapter, stock npm and the broker's real handler under Seatbelt against a mock upstream, and `go test -run TestSandboxNpmCi ./internal/piko` runs the `pw piko sandbox-npm-ci` command end to end. Each checks the hash of `index.js` from the installed `is-number@7.0.0` package and verifies that the lockfile stays unchanged and no root lifecycle script runs. Each also checks that a mismatched tarball fails before anything is installed. Neither reaches a public registry.

`testdata/is-number-7.0.0.tgz` is the published MIT-licensed package archive (Jon Schlinkert; its license is inside the archive). Its SHA-512 matches the integrity value in both Go tests' lockfiles.
