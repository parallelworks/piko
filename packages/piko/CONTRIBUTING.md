# Contributing to @parallelworks/piko

This file is deliberately not `README.md`: npm force-includes `README*` in every
tarball regardless of the `files` allowlist, so anything written there reaches
consumers. `verify:pack` fails the build if a file outside the allowlist lands
in the tarball.

The package is public: releases up to 0.8.0 are on npm as
`@parallelworks/code`, and it will be published as `@parallelworks/piko` from
piko's own repository. Its source comments ship in the declarations, so keep
anything about how the platform is run out of them.

## What belongs here

The web app's `/code` pages use this package, and it lives outside
`packages/web` so the mobile app and ACTIVATE Studio take the same code.

piko's rules start here, not in the web app: what a screen shows and when,
the words it says, what input it accepts, and state derived from the data,
such as which group a new session starts in. The web host
(`packages/web/routes/_main/_ai/code/`) only draws them and wires in what is
the web's own: the DOM, the router, its stores and its API client. Lint
(`packages/web/lint/pw-code-host.grit`) refuses a hook declared there, and
an import of the web's API client, which piko reads through `pwCode`; a
hook that is the web's own stays with the reason on the line above it:
`// biome-ignore lint/plugin/pw-code-host: web-only: <why>`.

A flow is piko's too: calling the API, checking what is sent first, and
what follows the answer, such as starting a sandbox or removing one of its
sources. It lives here, and the host passes in what is its own: navigation,
its confirm dialog and its toasts, as `useSessionActions` and
`useSandboxActions` take them. Lint refuses a call to one of `pwCode`'s
requests in the host, and a plain function there handed piko's
translator, since that function decides what piko says. A web-only reason
covers the one line under it, so a hook that navigates still can't hold the
checks and the request beside the navigation.

Code moves here only when it runs the same in every host:

- The host owns its API client and its sockets. Requests go through the
  `openapi-fetch` client it passes to `createPwCodeApi`, and the event feed
  through its `openSocket`; nothing here knows the platform's address or how a
  host signs its requests.
- No router: a host navigates, through the callbacks it passes in. User
  preferences are named in `preferences.ts`, so every client keeps a choice
  under the same key and fallback; `usePreference` keeps them in the account,
  and a host with its own store hands its `[value, set]` pair to the rules.
- Text a person reads comes from the package's own catalogs in `locales/`,
  through use-intl, so every host words a session alike; a host that formats
  it with something this package cannot import passes it in.
- Nothing that needs a DOM. A native app imports this package, so from
  `@parallelworks/ui` it takes only `@parallelworks/ui/ai/headless` and
  `@parallelworks/ui/headless`, which draw nothing; the other entries are ui's
  components, its stylesheets and what serves them. Lint refuses them in the
  source, and `verify:pack` refuses them in the build.
  Of `@parallelworks/problem` it takes only the root, which imports nothing;
  `/react` stays the host's.
- Nothing that Hermes in a React Native 0.88 host lacks once the README's host
  setup has loaded. `scripts/hermesSupport.ts` lists it, each entry with its
  evidence; `src/hermesSupport.test.ts` refuses it in the source, and
  `verify:pack` in the build.
- A host that generates its API types asserts that they extend the wire types
  here, as `packages/web/routes/_main/_ai/code/-agentsApi.test.ts` does, so a
  change to the daemon's wire fails type-checking in every host.

`cmd/cli/cmd/code` is the spec for the wire and for how a session is drawn, so
change this package with it. `@parallelworks/ui/ai`'s agent rendering
(`agent/toolfmt`, `diff`, `transcript`, `classifier` and `ActivityLine`)
reproduces piko's TUI: `cmd/cli/cmd/code/tui`'s `toolfmt.go`, `diff.go`,
`fs_app.go` and `shared.go`, and `cmd/cli/cmd/code/compact.go`, are its spec.

## Messages

`locales/<lang>/<namespace>.json` holds the messages, one file per namespace,
in every language the package lists in `pwCodeLocales`. Change a key in every
language, not just English. A new namespace needs a file in each language and
a line in each `src/locales/<lang>.ts`; `pnpm locales:index` regenerates
`locales/en/index.ts`, which `pnpm validate-locales` checks along with the
keys, ICU syntax and arguments of every language. `pnpm find-dead-locale-keys`
looks for keys neither this package nor the web app reads.

Keys are type-checked from the English catalogs: take a translator with
`usePwCodeTranslations`, or type one passed in as `PwCodeTranslator`. The
package never declares use-intl's `AppConfig`, which belongs to each host.

## Development

The monorepo consumes the package directly from `src/`.

`src/api.d.ts`, the types of the routes the package calls, is generated from
`openapi/piko.json`: the platform's OpenAPI spec, pruned to the routes in
`scripts/generate-api.ts` and the components they reach. A route the package
starts calling goes in that list first. `pnpm -F @parallelworks/piko sync-api`
rewrites both files from the platform's spec:

```bash
pnpm -F @parallelworks/piko sync-api                 # the monorepo's sdk/openapi.json
pnpm -F @parallelworks/piko sync-api path/to/openapi.json
pnpm -F @parallelworks/piko sync-api --ref go/v8.2.0 # parallelworks/sdk at a branch, tag or commit
pnpm -F @parallelworks/piko sync-api --check         # writes nothing; fails if either file differs
```

`parallelworks/sdk` takes the spec on each stable release, so it lacks routes
added since; the sync refuses a spec missing a listed route and names them.

While the package lives in the monorepo, `./sdk/generate.sh` runs the sync, so
a pull request that changes the platform's routes updates the package's types
too, and CI's `--check` fails one that doesn't. `src/api.test.ts` fails until
`src/api.d.ts` and `openapi/piko.json` agree and hold just the listed routes;
`pnpm -F @parallelworks/piko generate-api` rewrites `src/api.d.ts` alone.
`openapi/` is a private workspace package too: it installs `openapi-typescript`
on the TypeScript 6 API it needs, apart from the TypeScript 7 this package
builds with.

```bash
pnpm -F @parallelworks/piko test
pnpm -F @parallelworks/piko check-types
pnpm -F @parallelworks/piko validate-locales
pnpm -F @parallelworks/piko build
```

The published artifact is built with Vite (`pnpm build`) and validated with
`pnpm lint:package` and `pnpm verify:pack`. On macOS, `pnpm verify:hermes`
runs it on React Native's own Hermes after the polyfills in
`scripts/hermes/hostSetup.js`, which the README's host setup copies; change
the two together. A date the device writes differently from the web goes in
`scripts/hermes/dateDifferences.json`.

`verify:hermes` needs read access to the mobile app's repository. It packs the
package, or takes a published version or a tarball, installs it into a fresh
clone of the app, and bundles it for iOS with Metro as a release build does:
calls of its functions and hooks, and every message with a formatted argument
in each language. It runs the bundle on React Native 0.88.1's own Hermes and on
Node, and ends with two lines, each passing (✓) or failing (✗):

```
✓ imports on Hermes with no polyfills
✓ on Hermes with the host's polyfills, all <n> calls print what Node prints, but for <m> known date differences
```

The first says the package loads before any polyfill does. The second holds
each call on Hermes, after the polyfills, to what it prints on Node, as the web
formats: a call that prints anything else, or a known date difference that no
longer shows, fails it and is listed under it.

## Releasing

The package will be released from
[`parallelworks/piko`](https://github.com/parallelworks/piko) once piko moves
there. Until then this repository doesn't release it: release-please opens no
version bumps for it, and no workflow here publishes it to npm. The README
ships in the tarball, so the first release drops its note that the package
isn't on npm under this name yet.
