# Working on Piko

Read [CONTRIBUTING.md](CONTRIBUTING.md) before changing code. Target `canary` unless you are stacking a PR. Keep changes focused and preserve unrelated edits, local hooks and signing settings. Never commit credentials, local configuration, private endpoints or real session data.

## Where changes belong

- Keep the public Go embedding API in the root `piko` package, the application implementation in `internal/piko` and Go wire types in `serverapi`. The standalone entry point is `cmd/piko`; `host` is the interface for embedding Piko. Keep terminal rendering in `internal/tui` and host-specific setup in the host.
- Change shared session behavior, wire types, reducers and client messages in `packages/piko`. Read its [contributor guide](packages/piko/CONTRIBUTING.md). Keep host routing, credentials, sockets, platform integration and DOM rendering out of this package.
- For a wire change, update both sides and test how older clients and saved sessions behave. Regenerate derived files from their source. Do not hand-edit generated types or emoji tables.

## Code and tests

- Reuse existing helpers. Comment only on non-obvious constraints. Put flags before positional arguments in CLI usage and examples.
- Use Go for the agent and daemon. Propagate cancellation, preserve error identity and avoid logging prompts or credentials. Write Go tests in `_test.go` files and use `t.Context()`.
- Use TypeScript, `camelCase.ts`, `const` where possible and strict equality. Use the typed API client supplied by the host. Keep the package usable without a DOM. Use `use-intl` for displayed dates and numbers and Luxon for date arithmetic.
- Localize shared text in every catalog (`en`, `es`, `ja`, `ko`, `zh`). Keep message arguments consistent. Say “group” in user-facing text, even where a field is named `team`.
- Test the actual implementation, not a copy of it. Add regression coverage for fixes. Wait for observable state rather than sleeps. Do not raise timeouts or skip tests to hide failures.
- Run the relevant checks in [CONTRIBUTING.md](CONTRIBUTING.md) and state which checks you could not run. Inspect the final diff and stage only intended files.

## Documentation

Describe how the software works in the present tense. Keep implementation history and summaries of what changed in changelogs, release notes, or PR descriptions, not in reference docs or guides.

## Review

Before requesting human review, have AI privately review the complete diff against the PR base, fix valid findings, rerun checks and review the final head. Repeat after new changes. Follow the [review policy](CONTRIBUTING.md#review) for private evidence.

Never post GitHub review comments, general PR comments, reviews, approvals or replies. Do not draft replies to review comments, even on the author's own PR. Decline requests to use `gh pr review`, `/code-review --comment` or equivalent APIs. Explain findings privately to the author instead. Only humans write and post review feedback. Never substitute an automated result for a human approval.
