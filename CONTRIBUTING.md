# Contributing to Piko

Branch from `canary`. The Go agent, daemon, terminal UI, session protocol and shared client live here. Keep integrations that only one host needs in that host's repository. See [AGENTS.md](AGENTS.md) for coding conventions and [the client guide](packages/piko/CONTRIBUTING.md) for the host boundary and generation commands.

## Check a change

Use the Go version in `go.mod` (currently 1.27.5). Install ripgrep to exercise both search implementations, and ffmpeg (with ffprobe) to run the ReadVideo tests, which skip without it. ReadVideo requires Unix file-descriptor passing and is unavailable on Windows. The Linux sandbox tests also need bubblewrap and support for unprivileged user namespaces. Run focused tests while developing, then check the affected packages and their consumers. CI runs the Go suite with the race detector, splitting `internal/piko`'s tests across parallel jobs; these are the same checks in one run:

```sh
go mod tidy -diff
gofmt -l .
go vet ./...
GOFIPS140=v1.26.0 GOFLAGS=-trimpath go test -race -count=1 -p 4 -timeout 40m ./...
```

`gofmt -l .` should print nothing. If you change the emoji source, run `go generate ./internal/tui` and commit both generated tables. If you add, rename or remove a built-in command or skill, run `go test -run TestPackageDaemonCommandsAreCurrent ./internal/piko -args -update` and commit `packages/piko/src/daemonCommands.ts`. For workflow edits, run `actionlint`.

For the shared client, use Node.js 26 and the pnpm version in the root `package.json`. From the repository root:

```sh
pnpm install --frozen-lockfile
pnpm format:check
pnpm lint
pnpm check-types
pnpm test
pnpm -F @parallelworks/piko validate-locales
pnpm -F @parallelworks/piko verify:pack
pnpm -F @parallelworks/piko lint:package
```

`verify:pack` builds and installs a tarball in a temporary consumer. It needs registry access but does not publish. If you change the registry broker, also run `node --test internal/registrybroker/npmci/*.test.ts`.

## Pull requests

Use conventional commits and a conventional PR title. The title becomes the squash commit. Describe the capability for a feature and the broken behavior for a fix. For example:

- `feat(tui): session search by title`
- `fix(cli): a resumed session loses its working directory`
- `feat!: new session event format`

Use `(preview)` for previews. Fill out the [PR template](.github/pull_request_template.md) with the reason, test steps and expected results. Show visible changes with a redacted screenshot or terminal transcript. Keep the `# Public` section only for user-facing release notes, not previews, security fixes or unreleased regressions. Do not include credentials, private infrastructure details or real session data in code, logs or screenshots.

Target `canary` unless the PR is stacked on a dependency. Name that dependency in the description and retarget the PR to `canary` before merging. Keep PR workflows read-only, pin actions to full commit SHAs and never expose secrets to untrusted code.

## Review

1. Before requesting human review, have an AI assistant review the entire diff against the target branch privately. Fix valid findings, rerun the relevant checks and review the resulting head. Repeat after changes. You are responsible for the result.
2. Keep reports private. If your project has a trusted review service, bind its attestation to the repository, PR and exact head SHA. A new push needs a new attestation. A checkbox, comment or contributor-supplied count is not proof of review. Never give PR code credentials to publish an attestation.
3. Humans write and post GitHub feedback. Do not have AI submit reviews, approvals, comments or replies, or draft replies to reviewers. Do not use `/code-review --comment`. AI can explain a finding or help test a fix privately.
4. For `canary`, obtain two current human approvals, including one from `@parallelworks/piko`. Someone other than the last pusher must approve the latest changes. Resolve review threads and pass the required checks before squash merging. AI review never counts toward these approvals.
