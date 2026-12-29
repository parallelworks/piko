# piko Skills

Skills are pre-packaged instruction sets that piko loads from disk. A skill is a
directory containing a `SKILL.md` file with YAML frontmatter (metadata) and a markdown
body (the instructions). Skills give the agent — or you, via a slash command — a
repeatable, specialized procedure without pasting the same prompt every time.

Repository skills are workspace-authored instructions. On first interactive launch,
piko lists those `SKILL.md` files alongside the repository's settings, agents, and
custom commands and asks whether to apply them. One-shot runs do not prompt and ignore
unapproved repository definitions.

## Anatomy of a skill

```
<skills-dir>/
  deploy/
    SKILL.md          # required — frontmatter + body
    runbook.md        # optional supporting files, referenced by relative path
    scripts/check.sh
```

The **directory name is the skill name** (`deploy` above). It becomes the slash command
(`/deploy`) and the `name` the model passes to the `Skill` tool.

### `SKILL.md` format

```markdown
---
name: deploy
description: Deploy the service to an environment and verify health.
argument-hint: <environment>
allowed-tools: Bash(kubectl get *) Bash(git status *)
user-invocable: true
disable-model-invocation: false
---
Deploy the app to $ARGUMENTS.

1. Run `git status` to confirm a clean tree.
2. Apply the manifests and wait for the rollout.
3. Report the resulting pod status.

See runbook.md in this skill's directory for the full checklist.
```

Everything after the closing `---` is the **body** — the instructions that get expanded
on invocation. Frontmatter is parsed as YAML. Invalid YAML, duplicate fields, missing
required fields, or fields with the wrong YAML type reject the skill and produce an
actionable entry under `/skills`; no permissive fallback parser is used.

## Frontmatter fields

The open [Agent Skills specification](https://agentskills.io/specification) defines these
fields:

| Standard field | Type | Requirement | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | Must exactly match the directory name and use 1–64 lowercase letters, digits, or single hyphens. |
| `description` | string | required | A 1–1024 character explanation of what the skill does and when to use it. It appears in the `/` palette and bounded model catalog. |
| `license` | string | optional | License name or a reference to a bundled license file. |
| `compatibility` | string | optional | A non-empty environment requirement of at most 500 characters. |
| `metadata` | string-to-string map | optional | Additional portable metadata. It is retained but not interpreted as instructions. |
| `allowed-tools` | space-separated string | optional/experimental | Tool patterns requested for the invocation's turn. piko treats these as grants only after execution trust checks; it never uses them to widen the active permission mode. |

piko also supports these explicitly product-specific extensions:

| Extension | Type | Default | Meaning |
| --- | --- | --- | --- |
| `argument-hint` | string | — | Shown after the name in the slash palette, e.g. `/deploy <environment>`. Documentation only. |
| `arguments` | list or scalar | — | Names for positional arguments, in order. Declaring `arguments: [issue, branch]` lets the body use `$issue` / `$branch` instead of `$0` / `$1`. Scalars may be comma- or space-separated. |
| `allowed-tools` list form | list | — | A piko convenience equivalent to the standard space-separated scalar. |
| `user-invocable` | bool | `true` | `false` = the skill is hidden from the `/` palette and only the model can call it via the `Skill` tool. |
| `disable-model-invocation` | bool | `false` | `true` = slash-only. Hidden from the model and the `Skill` tool; only you can run it via `/name`. |
| `context` | string | — | `fork` runs the skill as a new subagent whose task is the skill's instructions and arguments. The subagent does not see the conversation, so the instructions must stand on their own. Any other value rejects the skill. |
| `agent` | string | the default type | The subagent type a `context: fork` skill runs as: `explore`, `default`, or a custom type. Claude Code's `Explore` and `general-purpose` are accepted too. |
| `background` | bool | `true` | With `context: fork`, `false` makes the invoking turn wait for the subagent's report instead of getting it when it finishes. One-shot runs, subagents and scheduled prompts always wait. |
| `model` | string | the session's | With `context: fork`, the model the subagent runs on. `inherit` runs it on the session's model, even when its agent type names another. |
| `effort` | string | the session's | Reasoning effort for the rest of the invoking turn (`low` to `max`); the session's effort is back for the next message. With `context: fork`, the subagent's effort instead. A level the model doesn't support steps down to the strongest one it does. |

`user-invocable: false` and `disable-model-invocation: true` are opposite restrictions —
one hides the skill from you, the other from the model. Setting both makes the skill
uninvocable.

These five follow Claude Code's fields of the same names. A project skill's `model`,
`effort` and `allowed-tools` apply only once you trust it with `/skills trust`. A skill
with `context: fork` always runs as a subagent, as in Claude Code: `disableSubagents`
only removes the Task tool, and where a background subagent can't start (inside a
subagent, in a one-shot run, or while the same skill already runs) the invoking turn
waits for it instead. Its own subagent can't invoke it again, and forks stop nesting at
depth 3 or your `subagentDepth`, whichever is higher.

Unknown metadata that does not change behavior is retained or ignored safely. Known
unsupported behavior-changing fields are rejected rather than silently changing model,
tool, isolation, or activation semantics.

## Where skills are loaded from (precedence order)

piko scans these directories in order; the **first** occurrence of a given skill
name wins. Personal skills come before project skills, so a repository can never
silently replace a skill you installed; a shadowed skill is surfaced by `/skills`:

1. `$HOME/.agents/skills/` — the piko user skill directory
2. `<workspace>/.agents/skills/` — repo-local (checked into your project)
3. `.agents/skills/` in each **parent directory up to the git repository root** — so a
   skill committed at the repo root is found even when you launch piko from a
   subdirectory. The nearest directory wins a name collision.
4. **Built-in** — first-party skills compiled into the `pw` binary: `activate`, which
   carries ACTIVATE product and `pw` CLI knowledge, `diagnose-run`, which traces a
   failed workflow run or a dead session to its cause, `code-review`, which
   reviews the current diff, a pull request, a branch or a path for bugs at an
   effort level (`/code-review high 123 --fix`), and `security-review`, which
   reviews the branch's changes against `origin/HEAD`, a pull request or another
   branch for exploitable vulnerabilities (`/security-review 123 --fix`). Neither
   needs the pull request or branch checked out: `--fix` then works in a new
   worktree under `.agents/worktrees`. Leaving the `code-review` level out reuses
   the one you typed last, and a `--max-findings` choice stays until
   `--max-findings default`. They load at the
   lowest precedence, so a skill of the same name in either directory above overrides
   one, and `/skills` shows the built-in as shadowed. They have no filesystem
   directory, so they bundle no resources and grant no resource reads, and they are
   implicitly trusted because a repository cannot alter them.

Those are the complete discovery locations. Put portable skills in an
`.agents/skills/` directory.

The Agent Skills specification standardizes the `SKILL.md` bundle format, not
filesystem discovery locations. The two paths above are an intentional piko
product convention; XDG configuration directories and vendor-specific skill roots are
not scanned.

The walk-up stops at the git root (the directory holding `.git`); if the workspace is not
inside a git repository, only the workspace's own skill directory is scanned, so
discovery never reaches past the project boundary. A project skill directory, its
`SKILL.md`, and bundled resources must resolve within the directory that owns its
`.agents/skills` root; external or broken links are rejected. Personal skill-directory
symlinks are supported, but internal resource symlinks cannot receive execution trust.

## The two ways to invoke a skill

### 1. Slash command (you invoke it)

In the TUI, type `/` to open the command palette. User-invocable skills appear alongside
built-in and custom commands, showing their `argument-hint` and a one-line description.
Run one with arguments:

```
/deploy staging
```

The body is expanded (see *Argument substitution* below), trusted `allowed-tools` are
applied for that turn, and the result is submitted as your turn's prompt.

Dispatch precedence for a typed `/name` is **built-in → skill → custom command**: every
built-in name (`clear`, `permissions`, `help`, `compact`, `diff`, …) is reserved, so a
skill or custom command can never shadow one — a skill named `clear` will never dispatch
(and can't be invoked by the model either); `/clear` always reaches the built-in. Among
non-built-in names, a skill shadows a same-named custom command. If that skill sets
`user-invocable: false`, `/name` is unavailable rather than falling through to the
custom command; `/skills` shows the winner, blocked built-in names, and lower-precedence
collisions. MCP prompt commands use their own reserved names and do not silently replace
skills.

One invocation per message: `/lint /test src` is rejected with an error rather than
activating both. Invoke skills in separate messages, or ask in natural language and let
the model activate several via the `Skill` tool. Slash-leading paths as arguments are fine —
`/review /src/main.go` only rejects when the first argument is itself an invocable
command name.

### 2. The `Skill` tool (the model invokes it)

Model-invocable skills are advertised in the system prompt's `# Skills` section as a
bulleted list of `name: description`. When a task matches, the model calls the `Skill`
tool:

```json
{ "name": "deploy", "args": "staging" }
```

Naming a skill in prose also asks the model to activate it. For example:

```text
Run the /code-review skill but use fewer subagents than normal and do not use Fable subagents.
```

The model is instructed to pass those trailing constraints verbatim in `args`, so the
skill receives the complete override. Starting the message with the slash invocation is
the deterministic route: `/code-review xhigh but use fewer subagents` is resolved by the
client before the model request. Prose activation still depends on the model making the
advertised `Skill` tool call; the transcript's tool block makes that activation visible.

The tool returns the expanded skill body as a structured `<skill_content>` block (the model
then follows those instructions), and applies trusted `allowed-tools` for the current turn.
Calling the same skill again with identical expanded instructions returns a short
already-active result instead of reinjecting the full body. Skills with
`disable-model-invocation: true` are excluded from the advertised list and rejected if
called; unknown names return an error listing the available skills.

Only the `description` (collapsed to one line and individually bounded) is advertised — so
**write descriptions that make the trigger condition obvious**. The complete model-facing
catalog is capped at 8 KB and the `Skill` tool's name enum at 128 entries (alphabetical);
skills past the cap are hidden from the model, and `/skills` labels them
`model (hidden: over catalog limit)`. Enabled user-invocable entries still work through
their slash command; a model-only entry past the cap is unavailable until the collection
is reduced or the skill is made user-invocable.

## Scheduled prompts

`/loop [interval] [prompt]` schedules prompts within the current hosted session. With an
interval it creates a five-field local-time cron task; without one it starts a self-paced
loop whose model chooses a 1–60 minute delay after each iteration. A bare `/loop` uses
`.claude/loop.md`, then `~/.claude/loop.md`, then the built-in maintenance prompt (files
are capped at 25,000 bytes). It passes over a file a deny rule covers. It also passes over
the workspace's `.claude/loop.md` when that file, or the whole `.claude` folder, is a link
leading outside the workspace, except into a folder `/add-dir` added. The user's own
`~/.claude/loop.md` may be a link leading anywhere. Recurring tasks expire after seven days,
one-shot tasks disappear after firing, and self-paced wakeups are not restored on resume.

`/loop` is a built-in command, not a skill, so its name is reserved: a project or personal
skill named `loop` can never intercept the session scheduler. Unlike the other built-ins
its handler produces a directive for the model rather than text for the user, which is
what lets a reserved name drive work the way a skill does. `CLAUDE_CODE_DISABLE_CRON=1`
withholds it from the palette and refuses the invocation while keeping the name reserved.

Scheduled prompts are low priority: one due firing is coalesced per task while busy,
and a newly submitted user prompt runs ahead of queued scheduled work. Fixed tasks are
persisted in the session header and pin an otherwise idle hosted session; `/clear`,
session deletion, and teardown cancel them. Interrupting cancels only the self-paced
loop. If a self-paced iteration fails to reschedule, one 20-minute fallback is added;
a second omission stops it.

A scheduled slash prompt expands `/loop` and any enabled, model-invocable skill. Other
built-in commands, MCP prompts, unknown skills, and skills with
`disable-model-invocation: true` remain plain text.

[Shell placeholders](#dynamic-context-injection) in the skill's own text run each time it
fires. One in the arguments, or one that forms only when the arguments are filled in, isn't run,
because the model writes the scheduled prompt and may copy text you pasted into it. For output
that is fresh on each firing, put the placeholder in the skill. As in any skill, a command in its
own text gets the arguments as they are, so
[text in them can run as part of it](#dynamic-context-injection).

A schedule set up on a remote turn fires as a remote turn.

This behavior was compared with the official Claude Code scheduled-tasks documentation
on 2026-09-10. piko applies deterministic fire-time jitter and honors
`CLAUDE_CODE_DISABLE_CRON=1`, which withholds `/loop` and the scheduling tools and prevents
persisted tasks from firing. Daemon-hosted schedules remain active without an attached
terminal, unlike Claude's foreground-session limitation.

## Argument substitution

When a skill is invoked with arguments, the body is templated before expansion:

| Placeholder | Replaced with |
| --- | --- |
| `$ARGUMENTS` / `$ARGS` | The full argument substring. The slash parser trims framing whitespace around the whole submission and command separator; quotes, spacing, punctuation, Unicode, and newlines inside the arguments remain verbatim. |
| `$0`, `$1`, … `$9` | The Nth argument, **0-based** (`$0` is the first). Only when the digit isn't part of a longer number, so `$100` stays prose. |
| `$ARGUMENTS[N]` | The Nth argument by explicit index, e.g. `$ARGUMENTS[10]` for multi-digit indices. |
| `$name` | The argument at `name`'s position in the `arguments` frontmatter list. A declared name with no matching argument expands to empty; undeclared `$name`s stay literal. |
Arguments are split shell-style, so a quoted value counts as one argument:
`/migrate "search bar" React` gives `$0` = `search bar` and `$1` = `React`. `$ARGUMENTS`
always expands to the full string exactly as typed (quotes included). Backslash escapes
are supported outside single quotes. An unterminated quote or trailing escape is rejected
before the skill is activated, with an error naming the invocation.

Example — `SKILL.md` body:

```markdown
Open a PR from $0 into $1 titled "$ARGUMENTS".
```

Invoked as `/open-pr feature/login main` →

```
Open a PR from feature/login into main titled "feature/login main".
```

Named form — with `arguments: [head, base]` in the frontmatter, the same body reads
`Open a PR from $head into $base titled "$ARGUMENTS".`

Unless the body consumes the full argument string via `$ARGUMENTS`/`$ARGS`, supplied
arguments are also appended as a trailing `ARGUMENTS: <args>` line — indexed and named
placeholders read individual fields, so the raw request is preserved alongside them and
nothing is silently dropped.

### Escaping a literal `$`

To keep a `$` before a digit, `ARGUMENTS`, or a declared name literal (e.g. a dollar
amount in prose), escape it with a backslash — the backslash is consumed:

| Body | Args | Result |
| --- | --- | --- |
| `costs \$1.00` | `x y` | `costs $1.00` |
| `see \$ARGUMENTS` | `x` | `see $ARGUMENTS` |
| `\$0 vs $0` | `hit` | `$0 vs hit` |

A backslash before a `$` that isn't a placeholder is left as-is (`\$HOME` → `\$HOME`). A
doubled backslash keeps both backslashes and the placeholder still expands (`\\$0` →
`\\<arg>`) — in general an odd-length backslash run escapes, an even-length run does not.

> **Note:** `$N` is 0-based (`$0` is the first argument), consistent with
> `$ARGUMENTS[N]`.

Every expansion is prefixed with a line stating the skill's directory, e.g.:

```
Skill "deploy" loaded from "/repo/.agents/skills/deploy". Relative paths in these
instructions resolve against that directory; use ReadFile to open referenced files
on demand.
```

That is why supporting files (like `runbook.md` above) can be referenced by relative path
in the body — the agent knows where to find them.

The activation envelope tells the model the canonical skill directory so references,
scripts, and assets can be opened relative to it.

## Dynamic context injection

A piko skill body can embed product-specific shell placeholders that run **before**
the body reaches the model, so
the agent starts with live data already inlined instead of having to go fetch it.

- **Inline** — `` !`command` ``. The `` ! `` is recognized only at the start of a line or
  right after whitespace (so `KEY=!`cmd`` stays literal). Everything up to the next
  backtick is the command; the placeholder is replaced with its output.
- **Fenced block** — a code fence opened with ` ```! ` runs its lines together as one
  script, and the whole block (fences included) is replaced with the output.

```markdown
---
name: working-tree-summary
description: Summarize the working tree and flag risky changes.
allowed-tools: [Bash(git diff *)]
---
## Current changes

!`git diff HEAD`

## Instructions

Summarize the diff above in a few bullets, then list anything risky.
```

Injection runs on the already-substituted body (so `` !`echo $0` `` sees your arguments),
as a single left-to-right pass. A command in the skill's own text gets the arguments as they
are, so text in them can run as part of that command, even inside quotes. Command output is
inserted verbatim and is **not** re-scanned, so a command can't emit a placeholder for a later
pass to expand. Commands run with `bash -c` in the workspace directory, each bounded by a
30-second timeout and 100 KB each of captured stdout and stderr. A ` ```! ` fence without a
closing ` ``` ` is left as literal text rather than executed. In a
[scheduled prompt](#scheduled-prompts), only placeholders in the skill's own text run, not those
its arguments hold or complete.

A paste the message shows as a `[Pasted text #N …]` label goes in after the placeholders
have run, so nothing in it runs, and a command that takes the argument gets the label. The
label contains spaces and a `#`, so quote it in the command, as in
`` !`echo '$ARGUMENTS'` ``. `$0`, `$1` and named arguments get only part of it.

When only a command takes the paste, the pasted text follows on the `ARGUMENTS:` line. When a
prompt hook changes the arguments of a `context: fork` skill and they hold a paste, they go in
whole, as one paste: no placeholder in them runs, and `$0`, `$1` and named arguments get only
part of its label.

**Every command goes through the same permission engine and command classifier as the Bash
tool.** A placeholder runs only when shell is allowed without prompting: plan mode never
executes; read-only requires an explicit user allow rule just like the Bash tool; in
accept-edits each command must match the user allowlist or a trusted skill's `allowed-tools`;
and destructive or out-of-workspace commands
that normally require confirmation are skipped instead of bypassing that confirmation.
A command that is not pre-approved is replaced with
`[shell command skipped: not pre-approved by allowed-tools]`. Bypass-permissions still
requires project-skill trust, but otherwise follows its normal shell behavior.

This applies to custom slash commands too (they accept the same `allowed-tools`
frontmatter). To turn injection off entirely, set `"disableSkillShellExecution": true` in
`.agents/settings.json` (or the user-level `~/.config/agents/settings.json`); every placeholder is then replaced with
`[shell command execution disabled by policy]` instead of running.

On a remote turn, the user allowlist and `allowed-tools` don't count, but a built-in skill's own
commands are approved. A skill or custom command that someone sends remotely is refused if it
runs any other placeholder. Scheduled prompts, and skills the model starts, are not refused
there and rely on the permission check.

## Permissions: `allowed-tools`

A skill's `allowed-tools` are **not** pre-approved at startup. They are merged into the
permission engine only **when a trusted skill is invoked** (via slash or the `Skill` tool),
and they expire automatically when that turn ends. Concretely, given
`allowed-tools: Bash(git status *)`:

- Before invoking: a `git status` Bash call still prompts for confirmation.
- During the invocation's turn: `git status` runs without a prompt.
- On the next turn: `git status` prompts again unless the skill is invoked again or a user
  allow rule covers it.

Patterns follow the same glob form as `--allowedTools` and the settings allowlist, e.g.
`Bash(git status *)`, `Bash(kubectl get *)`. In practice only `Bash` patterns matter: file
and search tools never prompt in accept-edits mode, and skill grants are not consulted for
MCP tools. Bash patterns must be narrowly scoped — bare `Bash`, match-everything wildcards
(`Bash(*)`, `Bash(**)`), shell interpreters (`Bash(bash *)`, `Bash(sh *)`), and rules that run
any script or package (`Bash(npm *)`, `Bash(npx *)`, `Bash(git *)`) are rejected so a skill
cannot silently grant unrestricted shell access.

`/permissions` distinguishes removable user/session rules from effective skill rules, which
are labeled **current turn only**.

## Project-skill trust

Project skills are repository-controlled instructions. Their `SKILL.md` metadata and body
load only after the workspace-definition approval described above. That approval makes the
skill available to the palette and model, but it does not grant tool authority: its
`allowed-tools` and dynamic shell placeholders stay disabled until the user separately
trusts that skill directory. Model invocation can never grant either approval.

The same rule applies to custom slash commands: trust follows authorship. Commands in
your user directories (`~/.config/agents/commands/`, `~/.claude/commands/`) are implicitly
trusted; commands in the workspace (`<workspace>/.agents/commands/`) are
repository-controlled, so their `allowed-tools` and dynamic shell stay disabled until you
run `/skills trust <name>` on them.

`/skills` opens a browser listing every skill, plus any custom commands whose
`allowed-tools` or dynamic shell are trust-gated. Each row shows whether the skill is on,
who can run it, its source, its trust state and roughly what its catalog entry costs the
model's context. Enter or space turns the selected skill on or off, typing or `/` searches, and `t`
sorts by that cost. → opens the skill's details: its exact location, description,
declared `allowed-tools`, dynamic-shell use, lower-precedence collision locations and
problems, with Enable/Disable and Trust/Untrust. The changes are also commands, which
clients without the browser print or run directly:

```text
/skills
/skills disable deploy
/skills enable deploy
/skills trust deploy
/skills untrust deploy
```

Disablement is a user-owned setting bound to the winning skill's name, source, and
canonical directory. It survives restart and content edits, does not reveal a shadowed
lower-precedence skill, and cannot be overridden by repository settings. Disabling
immediately removes the skill from the palette, model catalog, tool schema, active
resource access, current conversation context, and live subagents. Re-enabling makes the
skill discoverable again but does not resurrect an earlier activation.

State-changing `/skills` operations (`reload`, `disable`, `enable`, `trust`, and
`untrust`) require the root and every live subagent to be idle. If any turn is running,
the command makes no changes and asks you to retry after all agents finish. This keeps an
in-flight request from using one skill definition or trust policy and committing another.

Trust decisions are stored in the user settings file as canonical paths bound to a hash of
the complete skill bundle, including scripts, references, and assets; project settings
cannot populate or override them, and editing any bundled file revokes trust until
re-approved. Bundles containing internal symlinks cannot receive this grant because their
target could change outside the reviewed directory. A symlink of the complete skill
directory remains supported and is hashed at its resolved target. Allow rules
(`permissions.allow`) in workspace settings files apply only once you approve the files'
exact content at launch, and never from a symlinked file. Only user skills (files you placed in your own
skill directories) are implicitly trusted; project skills require an explicit
`/skills trust`. The global `disableSkillShellExecution` setting remains the hard opt-out
for every source.

Active skill instructions are retained across automatic and manual conversation compaction
up to a 64 KB preservation budget — when exceeded, the oldest activations are dropped from
the compacted context and deactivated, so re-invoking (or the model calling the `Skill`
tool) re-injects them. Skill bodies are omitted from the summarizer input and reattached
only through the authenticated active-skill block, so a summary cannot turn removed
instructions into untracked lifecycle state. Retained activations are restored when a compacted session is
resumed only when the same enabled skill identity is still present, while per-turn
permission grants are not. `/clear` and a new session reset every activation. Reloading
after an edit, removal, or disablement scrubs stale activation content and resource
authority from the current session and live subagents.

A session can have at most 32 distinct active skills. A 33rd activation is rejected with
an instruction to run `/clear` or disable an active skill; an older skill is never
silently labeled inactive while its instructions remain in the conversation.

An explicit slash activation is transactional through the model's first accepted
response: its expanded prompt, activation record, and resource scope commit together only
after that response completes successfully. Cancellation or a terminal failure before
then rolls them all back, clears turn-only grants, and shows no activation notice. If an
accepted response starts tool work and that later work is interrupted, the activation
remains recorded and the already-emitted notice makes that state explicit; its grants
still expire at the turn boundary. Interactive success prints an `Activated skill ...`
notice; one-shot text mode writes that notice to stderr, while `--output json` reports the
names in `activated_skills` without contaminating the answer text.

The expanded instructions are hidden from the rendered user transcript, but they are sent
to the configured model provider and retained in the local session JSONL so resumption and
compaction can preserve the activation. This includes any output produced by dynamic shell
placeholders. Skill authors should not place secrets in instructions or emit them as
dynamic context.

## Complete examples

### A slash-only helper (no model invocation)

`$HOME/.agents/skills/changelog/SKILL.md`:

```markdown
---
name: changelog
description: Draft a changelog entry from the staged diff.
argument-hint: <version>
disable-model-invocation: true
allowed-tools: Bash(git diff --cached *)
---
Summarize the staged changes into a changelog entry for version $0.
Run `git diff --cached` to see what's staged, then produce markdown bullets
grouped by feat / fix / chore.
```

Use it with `/changelog v7.63.0`. The model will never auto-invoke it.

### A model-invocable skill (auto-triggered by task match)

`<repo>/.agents/skills/flaky-test/SKILL.md`:

```markdown
---
name: flaky-test
description: Investigate a flaky Go test — run it repeatedly, isolate the race, propose a fix.
argument-hint: <package-or-test>
allowed-tools: Bash(go test *)
---
Investigate flakiness in $ARGUMENTS.

1. Run the test 20× with -count and -race to reproduce.
2. If it fails intermittently, inspect shared state and goroutine ordering.
3. Propose the smallest fix and re-run to confirm stability.
```

Because it is model-invocable and has a clear description, the agent will call
`Skill{name:"flaky-test", args:"./cmd/ingress/... -run TestFoo"}` on its own when you ask
it to chase down a flaky test — no slash command needed.

## Testing your skills

From the repository root, build piko and test a skill in a scratch workspace:

```bash
WS=$(mktemp -d)
go build -o "$WS/piko" ./cmd/piko
mkdir -p "$WS/.agents/skills/hello"
cat > "$WS/.agents/skills/hello/SKILL.md" <<'EOF'
---
name: hello
description: Greets a target by name.
argument-hint: <name>
allowed-tools: Bash(git status *)
---
Say hello to $ARGUMENTS, then run git status.
EOF
"$WS/piko" --workspace "$WS"
```

In the TUI: type `/` and confirm `hello` appears; run `/hello world` and confirm the body
expands with `world` substituted and the skill dir stated; confirm `git status` is
pre-approved only *after* invocation.

The skill machinery is covered by unit tests in [`internal/piko`](../internal/piko)
(`skills_test.go`, `tools_skill_test.go`, `system_prompt_test.go`, and the parity tests).
From the repository root, run them with:

```bash
go test -run 'Skill|LoadSkills|ParseSkill' -v ./internal/piko
```

For `/loop`, test the cron calculations separately from the session scheduler:

```bash
go test ./internal/cronspec
go test -run '^Test(Cron|Schedule|SelfPaced|OneShotJitter|Loop)' ./internal/piko
```

## Troubleshooting

Skills and custom commands are discovered at startup; after adding, editing, or removing
one mid-session, run `/skills reload` to re-scan (this also refreshes the palette, the
`Skill` tool's name list, and the system-prompt catalog). Repository definitions reload
only when that workspace was approved at launch; if you add the first repository
definition to an unapproved session, restart `pw piko` to review the workspace prompt.
Edits invalidate the saved approval for the next launch, while the current approved
session can reload them. `/skills` shows discovery
problems — unreadable files, oversized `SKILL.md`s, invalid names, `name`/directory
mismatches, and malformed YAML — under its list, or in the details of the skill they
belong to. Clients without the browser print them under "Skill problems".

| Symptom | Likely cause |
| --- | --- |
| Skill doesn't appear in the `/` palette | `user-invocable: false`, a built-in's name (`clear`, `model`, …), a same-named model-only skill shadowing a custom command, an unapproved repository definition, or a higher-precedence skill. |
| Model never invokes the skill | `disable-model-invocation: true`, the skill is disabled or beyond the bounded model catalog, or its `description` is too vague to match the task. |
| Skill not loaded at all | No `SKILL.md`, wrong skills directory, a non-portable directory name, or a frontmatter `name` that conflicts with the directory. Run `/skills` for diagnostics. |
| Edited skill behaves stale | Skills load at startup; run `/skills reload`. |
| Tool still prompts after invoking | The project skill is not trusted, the pattern is absent/unscoped, or its turn-scoped grant has already expired. Run `/skills` and `/permissions` to inspect both states. |
| `/skills` shows a skill problem | Fix the exact YAML, required-field, type, size, name, symlink, or unsupported-field diagnostic shown there, then run `/skills reload`. |
| `` !`cmd` `` shows up literally / as a policy notice | The `` ! `` isn't at a line start or after whitespace, or `disableSkillShellExecution` is set. |
| `` !`cmd` `` replaced with a "skipped" notice | The project skill is untrusted, the command is not covered by `allowed-tools`, it requires normal destructive/path confirmation, or the mode forbids shell. |
| `$0` / `$1` grabs the wrong argument | Indices are 0-based (`$0` is the first argument); a quoted `"a b"` counts as one argument. |

## Ecosystem comparison and product decisions

Checked **2026-07-23** against the current official
[Agent Skills specification](https://agentskills.io/specification),
[Claude Code skills](https://code.claude.com/docs/en/slash-commands),
[Codex skills](https://learn.chatgpt.com/docs/build-skills),
[Codex developer commands](https://learn.chatgpt.com/docs/developer-commands?surface=cli),
[OpenCode skills](https://opencode.ai/docs/skills),
[OpenCode commands](https://opencode.ai/docs/commands/),
[Gemini CLI skills](https://geminicli.com/docs/cli/using-agent-skills/), and
[Gemini CLI commands](https://geminicli.com/docs/reference/commands/).

| Product | Discovery and precedence | Explicit invocation and `/` UX | `/skills`, mentions, implicit use | Skills versus custom commands |
| --- | --- | --- | --- | --- |
| Claude Code | Product-specific enterprise, personal, project, nested, added-directory, and plugin scopes; enterprise then personal then project, with plugin and nested namespaces. | Each user-invocable skill is a direct `/skill-name` palette entry with argument hints. | No general `/skills` invocation picker is documented; direct slash and implicit activation are supported. No `$skill` syntax. | Command files and skills share direct slash behavior; skills add bundles and automatic activation. |
| Codex CLI | Repository `.agents/skills` walk-up, `$HOME/.agents/skills`, admin, system, and plugin sources. Duplicate names can both appear in selectors. | Skills are selected through `/skills`; individual skills are not documented as top-level slash commands. | `/skills` is an invocation picker; `$skill` mentions and implicit activation are supported. | Skills are reusable bundles selected through a dedicated picker/mention syntax; developer slash commands remain a separate command surface. |
| OpenCode | Product, compatibility, and `.agents/skills` user/project roots; project roots walk up to the worktree. Documentation requires unique names rather than defining a namespace. | Official skill docs describe model loading through the `skill` tool, not direct skill slash entries. | No `/skills` manager or `$skill` mention is documented; activation is model-driven and can be allow/deny/ask gated. | Custom commands are direct `/name` prompt templates with their own directories and argument placeholders; skills are on-demand bundles exposed to the model. |
| Gemini CLI | Built-in, extension, user, then workspace tiers; workspace wins duplicates. Both product roots and `.agents/skills` aliases are supported. | Official management docs do not document a direct `/skill-name` invocation palette. | `/skills` lists, reloads, enables, disables, and links skills; it is a manager, not an invocation picker. Activation is model-driven with per-activation consent. No `$skill` syntax is documented. | Skills are managed expertise bundles; custom commands are a separate slash-command feature. |
| piko | Exactly `$HOME/.agents/skills` plus `.agents/skills` from the supplied workspace up to its git root. Personal wins; then nearest project root. One winner owns a name and `/skills` shows shadows. | Every enabled user-invocable skill is a direct `/skill-name` palette entry. Manual typing, palette Enter, and Tab completion use the same resolver. | `/skills` is a list/reload/enable/disable/trust manager. There is no `$skill` alias. Description matching enables implicit model activation through the `Skill` tool. | Skills are strict `SKILL.md` bundles with progressive loading and lifecycle state. Custom commands remain prompt files; built-ins win, then skills, then custom commands. |

| Product | Arguments and duplicate visibility | Reload and activation feedback | Progressive disclosure and permission boundary |
| --- | --- | --- | --- |
| Claude Code | Direct slash arguments, hints, positional/named expansion; qualified plugin/nested variants make some duplicates explicit. | Live `SKILL.md` watching; invoked skills enter conversation context and tool use follows normal permissions plus declared grants. | Metadata first, full body on activation, bundled resources on demand. |
| Codex CLI | The picker or `$skill` inserts skill context into the request; duplicate selectors can coexist and paths identify sources. | Changes are detected automatically with restart as fallback; selector insertion makes explicit use visible. | Name, description, and path catalog is bounded to 2% of context or 8,000 characters; full body loads on use and normal sandbox/approvals remain in force. |
| OpenCode | Skill tool accepts a name; no skill argument-hint or duplicate namespace is documented. | No live-reload command is documented; the visible `skill` tool call is the activation signal. | Name and description are in the tool description; full content loads on demand. Per-skill allow/deny/ask controls access to that content. |
| Gemini CLI | Management is name-based and the higher-precedence tier wins; no direct skill argument syntax is documented. | `/skills reload` refreshes discovery; each activation requires consent and therefore supplies explicit feedback. | Skills provide on-demand expertise and resources; activation consent gates resource access. |
| piko | After framing whitespace is trimmed, raw `$ARGUMENTS` survives byte-for-byte; indexed/named values use shell-style quoting. Source, shadows, reserved collisions, and disabled state are visible in `/skills`. | Startup discovery plus explicit `/skills reload`; successful activation produces a source-aware notice or `activated_skills` JSON, while pre-acceptance failures/interruption roll back silently. | Bounded name/description catalog first, full body only on activation, resources on demand. Workspace approval, execution trust, permission-mode ceilings, and turn-scoped grants are independent boundaries. |

The common expectations are a standard `SKILL.md` bundle, metadata-first discovery,
model-driven activation, and on-demand body/resource loading. There is no ecosystem
consensus on direct slash syntax, `/skills` semantics, scope precedence, duplicate
namespaces, reload, or activation consent. piko therefore chooses direct slash
entries to satisfy its terminal UX requirement, keeps `/skills` as a manager, and limits
filesystem discovery to the two defined `.agents/skills` scopes above. Additional
vendor-specific, managed, extension, plugin, or configuration roots are not searched;
place a portable skill in an explicitly supported `.agents/skills` directory.

The built-in tier is not an exception to that. It is not an extension mechanism and
takes no configuration: it ships first-party product knowledge with the binary so
every user has it without an install step, and it loses every name collision so the
user stays able to override it.
