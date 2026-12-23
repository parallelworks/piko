---
name: code-review
context: fork
description: Review the current diff, or a PR number, branch or path, for correctness bugs, plus reuse, simplification and efficiency cleanups, at an effort level given before any target (low, medium, high, xhigh or max, from a few high-confidence findings to many, some uncertain). Pass --fix to apply the findings after the review, in a new worktree when the target is not checked out, --comment to post them as inline comments on the PR, and --max-findings <n> or --max-findings all to change how many are reported. With no level given, it reuses the level you typed last; a --max-findings choice stays until you pass --max-findings default. Use when the user asks to review their changes, a branch or a pull request, or to find bugs in a diff. Pick the max level only at the explicit request of the user or of instructions such as AGENTS.md or a skill, never by your own choice, since it costs the most and starts many reviewer subagents.
argument-hint: "[low|medium|high|xhigh|max] [PR number|branch|path] [--fix] [--comment] [--max-findings <n>|all|default]"
---

# Code review

Find the defects a careful senior reviewer would block a merge on, prove each one
against the code, and report only what survives. A short list of real bugs beats
a long list of maybes.

## 1. Read the arguments

The arguments are in `ARGUMENTS` below (or substituted into this text). Read
them in this order:

- **Effort level**, the first word: `low`, `medium`, `high`, `xhigh` or `max`.
  piko always puts one there: the level typed, else the one the user typed
  last, else the session's effort, else `medium`. Never choose `max` yourself.
- **Target**, optional, after the level:
  - a number, `#123` or a pull request URL: that pull request;
  - a name `git rev-parse --verify <name>` accepts that is not a path in the
    working tree: that branch, compared with the base it would merge into. When
    only `origin/<name>` is known, or the local branch only lacks commits that
    `origin/<name>` has, use that one; when neither is known, run
    `git fetch origin` and check again. When the user clearly named a target and
    it still cannot be found, say so and stop; never review something else in its
    place;
  - a file or directory: the changes under that path, or the whole of it when it
    has none;
  - nothing: the current changes (see step 2).
- **Flags**, anywhere:
  - `--fix`: apply the findings after the review (step 7).
  - `--comment`: post the findings as inline comments on the pull request
    (step 8). Only valid with a pull request target, or when the current branch
    has an open pull request.
  - `--max-findings <n>` or `--max-findings all`: report up to `n` findings, or
    every one. piko repeats the last one the user typed until they pass
    `--max-findings default`. Without it, use the level's cap below.
- A note in parentheses that starts with `piko:` after the arguments says
  what piko filled in or ignored. Open your report with one short line that
  passes it on to the user, as the note asks.
- Anything else the user wrote, such as "focus on the auth changes" or "skip
  tests", is a constraint on the review. Keep it and follow it.

| Level  | Review                                                       | Verification                      | Default cap |
|--------|--------------------------------------------------------------|-----------------------------------|-------------|
| low    | you alone, one pass over the diff hunks                      | none                              | 4           |
| medium | you alone, 8 angles in turn, up to 6 candidates each         | none, duplicates dropped          | 10          |
| high   | you alone, 8 angles in turn, up to 6 candidates each         | none, duplicates dropped          | 10          |
| xhigh  | you alone, 10 angles in turn, up to 8 candidates each, sweep | none, duplicates dropped          | 15          |
| max    | 10 angles as parallel subagents, up to 8 candidates each, sweep | one verifier subagent per finding | 15       |

`low` reports only bugs visible in a hunk itself. Every other level reviews for
recall: a missed bug ships, so surface a finding with a concrete failure
scenario even when you could not fully prove it.

## 2. Collect the change

Run only commands that read state. Do not switch branches, stash, reset or
check out anything; the review runs against the working tree the user has.

Branch names and paths come from whoever wrote the change and can hold shell
syntax. Put single quotes around them in every command you run or give the user,
and write a `'` inside one as `'\''`.

- **No target.** Review the branch's commits and the uncommitted work together.
  Find the base with `git merge-base HEAD <base>`, where `<base>` is the
  upstream default branch (`git symbolic-ref refs/remotes/origin/HEAD`, falling
  back to `main` or `master`), then read `git diff <merge-base>` (committed and
  uncommitted changes to tracked files), `git log --oneline <merge-base>..HEAD`,
  `git status --porcelain`, and the content of each untracked file that is not
  ignored. When all of that is empty, say there is nothing to review and stop.
- **Pull request.** `gh pr view <n> --json number,title,body,baseRefName,headRefName,headRefOid,isCrossRepository,files,url`
  and `gh pr diff <n>`. Given a URL, take the number from it, add
  `-R <owner>/<repo>` to both, and use that owner and repository in `gh api`
  below, so a pull request with the same number in this repository is never read
  instead. Read the body: it says what the change is for. When the pull
  request's head is not checked out here, read changed files with
  `gh api repos/{owner}/{repo}/contents/<path>?ref=<headRefOid>` or
  `git show <headRefOid>:<path>` after `git fetch origin refs/pull/<n>/head`,
  never from the working tree, which holds different code.
- **Branch.** `git merge-base <base> <branch>`, then `git diff <merge-base>..<branch>`
  and `git log --oneline <merge-base>..<branch>`. Read files at `<branch>` with
  `git show <branch>:<path>`.
- **Path.** `git diff <merge-base> -- <path>`, with the merge base found as for no
  target, plus untracked files under it. When that is empty, review the files
  under the path as they stand.

Skip generated, vendored and lock files (`*.lock`, `*-lock.json`, `go.sum`,
`vendor/`, `node_modules/`, generated clients, minified bundles, snapshots)
unless the target is one of them.

Then read the repository's own rules: `AGENTS.md`, `CLAUDE.md` and
`CONTRIBUTING.md` at the root and in each directory the change touches. A rule
written there is a review criterion; a finding that breaks one quotes the rule.

## 3. Understand before judging

At `low`, stay in the diff: read the hunks, skip test and fixture files
(`*_test.*`, `*.test.*`, `test/`, `testdata/`, `fixtures/`), and do not read
whole files or start subagents. At every other level, for every changed hunk,
read enough of the surrounding file to know what the code did before and what it
does now: the whole function, its callers, the types it uses, and the tests that
cover it. A diff alone hides most real bugs, which live
in what the change did not update. Search for other callers of each changed
function, other implementations of each changed interface, and other readers of
each changed field or format.

## 4. Review

Look for, in this order of weight:

1. **Correctness.** Wrong logic, inverted or off-by-one conditions, unhandled
   errors or error paths that lose data, nil or undefined dereferences, races
   and missing synchronization, resource leaks, wrong state transitions, broken
   invariants, callers or readers left behind by a changed signature, format or
   meaning, and behavior that contradicts the pull request's own description.
2. **Security.** Missing authorization or ownership checks, injection (shell,
   SQL, path, template), secrets logged or returned, unsafe deserialization,
   trust in client-supplied values, and checks that run after the action they
   guard.
3. **Tests.** A test that cannot fail, asserts the wrong thing, reimplements
   the code under test instead of calling it, or leaves the changed behavior
   untested where the risk is real.
4. **Reuse, simplification and efficiency.** A helper that already exists in the
   codebase and is reimplemented here, code that can be deleted or made much
   simpler without changing behavior, and work that is repeated, quadratic or
   unbounded where it does not need to be. Report these only when the gain is
   clear, never as taste.
5. **Repository rules** from step 2, for the lines the change adds or edits.

Do not report: style a formatter or linter already enforces, naming preferences,
missing comments, speculative "consider" advice, problems in lines the change did
not touch unless the change makes them reachable or worse, or anything you cannot
tie to a concrete failure.

### Angles (medium and up)

Run each angle as its own pass and do not let one pass's conclusions suppress
another's: when two angles flag the same line for different reasons, keep both.
medium and high run angles 1 to 3 and 6 to 10; xhigh and max run all ten.

1. **Line by line.** Every hunk, then the enclosing function: what input,
   state, timing or platform makes this line wrong?
2. **Removed behavior.** For every deleted or replaced line, name what it
   enforced and find where the new code enforces it again.
3. **Callers and callees.** For every changed function, check each call site
   against the new preconditions, return shape, errors and ordering.
4. **Language pitfalls.** The classic traps of the language and framework the
   diff is written in.
5. **Wrappers.** A type that wraps another routes every method to the wrapped
   instance and forwards every method its callers use.
6. **Reuse.** New code that re-implements a helper the codebase already has.
7. **Simplification.** Redundant state, copy-paste with small changes, dead
   code left behind.
8. **Efficiency.** Repeated work, sequential work that could run in parallel,
   blocking work on a hot path.
9. **Altitude.** A special case patching a symptom where a simpler change to
   the underlying mechanism fixes the cause.
10. **Repository rules** from step 2, quoting the rule and the line that breaks
    it.

At xhigh and max, finish with a **sweep**: re-read the change as a fresh
reviewer who has the list, looking only for defects not on it, up to 8 more.

### Delegating (max)

Start one subagent per angle in one response so they run in parallel, with the
Task tool and `subagent_type: explore`, which is read-only. Give each one the
target, how to read files at the right revision (from step 2), the list of
changed files, the repository rules you found, the user's constraints, and its
angle. Ask for up to 8 findings in the shape in step 5, with the evidence for
each. Merge the reports, dropping duplicates, then run the sweep yourself. When
you have no Task tool, run the angles yourself one after another and verify each
finding yourself; say so in the report.

## 5. Verify

- **low through xhigh:** no verification pass. Drop only duplicates: the same
  defect at the same place for the same reason. Do not drop a finding because
  you are unsure of it.
- **max:** one verifier subagent (`explore`) per finding. Tell it to try to
  disprove the finding, not to confirm it: open the exact lines, trace the
  inputs that reach them, and check whether something elsewhere already
  prevents the failure (a guard in a caller, a validator, a type that rules the
  value out, a test that pins the behavior). It answers CONFIRMED, PLAUSIBLE
  (real if a stated condition holds, which the code does not rule out) or
  REFUTED with the reason. Drop every REFUTED finding.

Each surviving finding has:

- **file and line**: repository-relative path and the 1-based line it anchors to;
- **summary**: one sentence stating the defect;
- **failure scenario**: the concrete input or state and the wrong result, crash
  or leak it produces;
- **category**: correctness, security, tests, reuse, simplification,
  efficiency or rules;
- **verdict**, at max: CONFIRMED or PLAUSIBLE;
- **fix**: the change that resolves it, in a sentence or a short snippet.

## 6. Report

Rank by severity: security and data loss first, then wrong results and crashes,
then everything else. Keep the first `cap` findings and say how many more were
found and left out, with the flag that shows them (`--max-findings all`).

Write the report as markdown in your reply:

```
## Code review: <target>, <level>

<the piko note passed on, when there is one>

<one line: what was reviewed (files, commits) and how many findings it reports>

### 1. <summary>  `path/to/file.go:123`
**<category>**

<failure scenario>

**Fix:** <fix>
```

At max, follow the category with the verdict: `**correctness, CONFIRMED**`.

When nothing survives, say so in one line and name what was reviewed. Do not pad
the report with praise, a recap of the diff, or findings you dropped.

## 7. Apply with --fix

Apply only after the report is written, and only the findings in it.

1. Make each fix in the working tree, the smallest change that resolves the
   finding while following the code around it. When the target is a pull request
   or branch that is not checked out, never ask the user to check it out: make a
   worktree at the reviewed commit from the repository root and fix it there,
   which leaves the user's checkout as it is. The fetch is for a pull request,
   and hooks are off because the target can hold hooks git would run:

   ```sh
   git fetch origin refs/pull/<n>/head
   git -c core.hooksPath=/dev/null worktree add --no-track -b '<name>' '.agents/worktrees/<name>' <commit>
   ```

   Use `review-fixes-<n>` for a pull request, or `review-fixes-` and the branch
   name with every character other than a letter or digit as `-`. Add a number
   when the name is taken. Only a pull request that `origin` does not have cannot
   be fixed from here; say so.
2. Run the checks that cover the changed files: the focused tests, build, type
   check and linter the repository uses for them, not the whole suite. When
   `isCrossRepository` is true and you made a worktree, do not run the fork's
   code: skip the checks, edit the worktree by path without entering it, pass
   `-c core.hooksPath=/dev/null` to every git command you run in it, `git status`
   included, and say that a build, a test or any plain git command there can run
   the fork's code.
3. When a fix breaks a check, or turns out to be wrong once you are in the code,
   revert that fix and mark the finding skipped with the reason.
4. Do not commit or push unless the user asked for it.

End with one line per finding: `fixed`, `skipped: <reason>`, or
`no change needed: <reason>`, followed by the checks you ran and their result.
When you fixed in a new worktree, also give its path and branch, and the command
that puts the fixes on the target once they are committed: for a pull request
that is not from a fork, or a branch only `origin` has,
`git push origin 'HEAD:<branch>'` run in the worktree; for a local branch,
`git merge '<name>'` run on that branch.

## 8. Post with --comment

Post only when the user's own invocation carried `--comment`; that flag is their
confirmation, since this review runs as its own subagent and cannot ask. Never
add it yourself.

After writing the report, when the target is a GitHub pull request, post each
finding as an inline comment on it, one call per finding:
`gh api repos/{owner}/{repo}/pulls/<n>/comments -X POST` with `commit_id` set to
the head commit, `path`, `line`, `side: RIGHT` and `body`. Include a suggestion
block only when it fully fixes the finding. For a GitLab merge request, post the
findings as one note with `glab mr note <n> -m "<body>"`. When the target is not a
pull request, or the tool to post is not available, print the findings and say
that `--comment` was ignored. Never approve or request changes.
