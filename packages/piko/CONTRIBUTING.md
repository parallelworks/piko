# Contributing to @parallelworks/piko

This file is deliberately not `README.md`: npm force-includes `README*` in every
tarball regardless of the `files` allowlist, so anything written there reaches
consumers. `verify:pack` fails the build if a file outside the allowlist lands
in the tarball.

The public package is `@parallelworks/piko` (formerly `@parallelworks/code`
through 0.8.0). Its source comments ship in the declarations, so keep anything
about how the platform is run out of them.

## What belongs here

The web app's `/code` pages, the mobile app and ACTIVATE Studio share this
package. Paths under `packages/web` below refer to ACTIVATE's core repository.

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

A panel's calls get a builder of their own, such as `createPwCodeHooksApi`,
which takes the API `createPwCodeApi` returns, and the panel's hook takes only
that builder's API. A host builds it in the module that draws the panel, so a
page without the panel loads none of it, and `createPwCodeApi` holds only
what the pages of a session share.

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

The Go package at the repository root defines the wire protocol. Change this
package with it. `@parallelworks/ui/ai`'s agent rendering (`agent/toolfmt`,
`diff`, `transcript`, `classifier` and `ActivityLine`) follows piko's TUI:
see `toolfmt.go`, `diff.go`, `fs_app.go` and `shared.go` in `internal/tui/`, and
`compact.go` at the repository root.

## Messages

`locales/<lang>/<namespace>.json` holds the messages, one file per namespace,
in every language the package lists in `pwCodeLocales`. Change a key in every
language, not just English. A new namespace needs a file in each language and
a line in each `src/locales/<lang>.ts`; `pnpm locales:index` regenerates
`locales/en/index.ts`, which `pnpm validate-locales` checks along with the
keys, ICU syntax and arguments of every language.

Some keys are read only by the web app. To check for unused keys, run this
from `packages/piko`, passing the path to the web app's source:

```bash
pnpm exec parallelworks-i18n unused --dir locales --src src --src /path/to/core/packages/web
```

Keys are type-checked from the English catalogs: take a translator with
`usePwCodeTranslations`, or type one passed in as `PwCodeTranslator`. The
package never declares use-intl's `AppConfig`, which belongs to each host.

## Development

`src/api.d.ts` is generated from `openapi/piko.json`, the platform's OpenAPI
spec pruned to the routes in `scripts/generate-api.ts` and the components they
reach. Add new routes to that list first. To update both files, pass the full
spec or a branch, tag or commit of `parallelworks/sdk` to `sync-api`:

```bash
pnpm -F @parallelworks/piko sync-api path/to/openapi.json
pnpm -F @parallelworks/piko sync-api --ref canary
pnpm -F @parallelworks/piko sync-api --check path/to/openapi.json
```

`--check` compares both files to the supplied spec without writing them.
`parallelworks/sdk` receives the spec on stable releases, so it may lack new
routes. The sync lists missing routes and stops if any are absent.

CI checks the committed spec, not the upstream version. `src/api.test.ts`
fails until `src/api.d.ts` and `openapi/piko.json` agree and hold just the listed routes;
`pnpm -F @parallelworks/piko generate-api` rewrites `src/api.d.ts` alone.
Generation uses `openapi-typesafe` directly from this package without a
separate TypeScript compiler. The generated declarations keep the same shape
as the platform SDK's types.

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

Go and npm share one version. Release Please opens or updates a PR against
`canary` with the changelog, release manifest, `packages/piko/package.json`
and the README's install command. Review those changes and the required CI
checks before merging. Merging that PR creates the Go `vX.Y.Z` tag and a
GitHub release, then publishes `@parallelworks/piko` from the same commit.
Stable versions go to `latest` and prereleases to `next`. The same run builds
the standalone CLI for macOS, Linux and Windows with
[GoReleaser](../../.goreleaser.yaml) and attaches the archives and their
checksums to the GitHub release.

The macOS binaries are signed with a Developer ID Application certificate and
notarized by Apple. Nothing is attached unless both pass. The `release-signing`
environment, which only `canary` can use, holds these secrets:

| Secret | Value |
| --- | --- |
| `MACOS_SIGN_P12` | The certificate and its private key, exported as a `.p12` and base64-encoded |
| `MACOS_SIGN_PASSWORD` | The `.p12` password |
| `MACOS_NOTARY_KEY` | An App Store Connect team API key (`.p8`), base64-encoded |
| `MACOS_NOTARY_KEY_ID` | That key's ID |
| `MACOS_NOTARY_ISSUER_ID` | The issuer ID shown above the team keys |

To inspect the artifact locally, run `PIKO_TARBALL=/tmp/piko.tgz pnpm verify:pack`
and `pnpm lint:package` in `packages/piko`. Only `pnpm pack` applies the
`publishConfig` exports. The `npm` environment publishes the verified tarball
with trusted publishing, without an npm token. If publishing fails after the
tag is created, check npm for that version and re-run only the failed jobs
of the original `release-please.yml` run if the version is missing. If
`build-cli` or `upload-cli` fails, re-run the failed jobs; uploading again
replaces any archives already attached. A notarization that times out fails
`build-cli`, and re-running it signs and submits the binaries again. If
`verify-macos-cli` fails, re-run it in case Apple's check was unavailable,
then `build-cli` if it fails again.
