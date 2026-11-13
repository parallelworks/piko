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

No workflow publishes this package yet. Bump `version` in a
`chore(code): release x.y.z` commit, and from a clean checkout of `canary` at
that commit:

```bash
pnpm -F @parallelworks/code verify:pack
pnpm -F @parallelworks/code pack --pack-destination /tmp/code-release
npm publish /tmp/code-release/parallelworks-code-x.y.z.tgz --access public
```

Pack with pnpm, not npm: the `exports` that point at `dist` live in
`publishConfig`, and substituting them is a pnpm feature.
