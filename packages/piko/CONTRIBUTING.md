# Contributing to @parallelworks/code

This file is deliberately not `README.md`: npm force-includes `README*` in every
tarball regardless of the `files` allowlist, so anything written there reaches
consumers. `verify:pack` fails the build if a file outside the allowlist lands
in the tarball.

The package is public on npm. Its source comments ship in the declarations, so
keep anything about how the platform is run out of them.

## What belongs here

The web app's `/code` pages use this package, and it lives outside
`packages/web` so the mobile app and ACTIVATE Studio take the same code. Code
moves here only when it runs the same in every host:

- The host owns the fetch and the socket. Nothing here imports an API client,
  opens a WebSocket, or knows how a host signs its requests; it takes callbacks.
- No router, translations or user preferences. Text a person reads comes in
  from the host, as `TranscriptWords` and `GoalNotice` do.
- Nothing that needs a DOM. A native app imports this package, so from
  `@parallelworks/ui` it takes only `@parallelworks/ui/ai/headless`; the other
  entries reach React components. Lint refuses them in the source, and
  `verify:pack` refuses them in the build.
- A host that generates its API types asserts that they extend the wire types
  here, as `packages/web/routes/_main/_ai/code/-agentsApi.test.ts` does, so a
  change to the daemon's wire fails type-checking in every host.

`cmd/cli/cmd/code` is the spec for the wire and for how a session is drawn, so
change this package with it. `@parallelworks/ui/ai`'s agent rendering
(`agent/toolfmt`, `diff`, `transcript`, `classifier` and `ActivityLine`)
reproduces pw code's TUI: `cmd/cli/cmd/code/tui`'s `toolfmt.go`, `diff.go`,
`fs_app.go` and `shared.go`, and `cmd/cli/cmd/code/compact.go`, are its spec.

## Development

The monorepo consumes the package directly from `src/`.

```bash
pnpm -F @parallelworks/code test
pnpm -F @parallelworks/code check-types
pnpm -F @parallelworks/code build
```

The published artifact is built with Vite (`pnpm build`) and validated with
`pnpm lint:package` and `pnpm verify:pack`.

## Releasing

Merging a version bump to `canary` is the release: a push touching
`packages/code/package.json` runs the **Publish code** workflow, which
publishes only when that version is not yet on npm. release-please opens the
bump as a `chore(code): release x.y.z` pull request once a `feat` or `fix`
that touches the package reaches `canary`; changes under `scripts/` alone
don't count. Dispatch the workflow manually with `dry_run` (on by default) to
rehearse everything up to the publish call.

The workflow holds no npm token; it authenticates over OIDC trusted publishing.
It refuses to republish a version that already exists.
