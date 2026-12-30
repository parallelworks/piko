# Goals in piko

`/goal` sets a **completion condition** and piko keeps working toward it without you
prompting each step. After every turn a checker decides whether the condition holds; if it
doesn't, the session starts another turn instead of handing control back. The goal clears
itself once the condition is met. The command surface matches Claude Code's, so the habits
carry over.

Reach for a goal when the work is substantial and the end state is verifiable: migrating a
module until every call site compiles, implementing a design doc until its acceptance
criteria hold, working through a backlog until the queue is empty.

## Setting a goal

```text
/goal all tests in cmd/cli pass and go vet is clean
```

Setting a goal starts a turn immediately with the condition as the directive — no separate
prompt needed. A new goal replaces any existing one; there is one goal per session. The
condition can be up to 4,000 characters, and `◎ /goal active (<elapsed>)` sits on its own
right-aligned line above the prompt while it stands, one row under the activity line. Where
no prompt is drawn — a permission request, a picker — it moves to the status line so it is
never off screen.

A goal does not change permission mode. Goal turns still raise permission prompts unless
the session runs in `accept-edits` or `bypass-permissions`.

### Asking piko to set the goal

You can also ask in plain words, such as "set a goal to get the cmd/cli tests passing and keep
going until they do". The model writes the condition itself with the `create_goal` tool, and
it is the same goal `/goal` sets: the same marker, check and loop, and `/goal`, `/goal edit`,
`/goal pause` and `/goal clear` all work on it. The model only sets a goal when you ask for
one, and it cannot replace a goal that is still active or paused; only you can replace or
clear one. It can read the goal (`get_goal`), and it can pause it (`update_goal`), but only
when you ask it to stop. It never marks the goal achieved; the check after each turn decides
that. In a `--prompt` run, a goal the model sets is followed to completion just like
`/goal` in the prompt.

### Editing a goal

```text
/goal edit                                   # load the condition into the prompt to rewrite
/goal edit all tests pass, or stop after 30 turns
```

An edit rewrites the condition of the standing goal and keeps its timer, turn count and token
spend. An active goal continues right away under the new condition. A paused goal stays
paused until you resume it.

### Writing a condition that holds up

The checker reads the conversation. It cannot run commands or read files, so write the
condition as something the agent's own output can demonstrate — "all tests in `cmd/cli`
pass" works because the agent runs the tests and the result lands in the transcript.

A condition that survives many turns usually has:

- **One measurable end state**: a test result, an exit code, a file count, an empty queue.
- **A stated check**: how to prove it, such as "`go test ./cmd/piko` exits 0".
- **The constraints that matter**: anything that must not change on the way there.

The loop is unbounded, so bound it in the condition itself: `… or stop after 20 turns`. The
checker is told how many turns have run and how long the goal has been working, and treats
reaching a stated limit as met.

## Checking, pausing, and clearing

```text
/goal          # condition, elapsed time, turns evaluated, token spend, last check
/goal clear    # stop working toward it (stop, off, reset, none, cancel also work)
/goal pause    # stop the loop, keep the condition (hold also works)
/goal resume   # pick a paused loop back up (continue also works)
```

`/goal` with no argument shows the standing goal, or the one achieved earlier in the
session. `/goal` runs even while a turn is in flight — stopping a running loop never waits
for the loop.

Interrupting with ctrl+c stops the turn and **pauses** the goal rather than forgetting it,
which is `/goal pause` sent on your behalf. The marker reads `◎ /goal paused`;
only `/goal resume` picks it back up. A message you send while it is paused runs as an
ordinary turn and leaves the goal paused, so you can ask about the work without restarting
the loop. `/clear` drops the goal along with the conversation.

Only an explicit pause stops a loop. Cancelling a turn does not: a client cancels the turn
it is streaming whenever a turn ends, so a session that read a cancellation as "stop the
goal" could never run one unattended.

The goal belongs to the session, not to the window you typed it in. Closing piko leaves
it working, and reattaching (`pw piko -r`, `pw piko attach`) drops you back into a run already
in progress; two windows on one session watch the same loop rather than each running their own.
Stop it with `/goal clear`, or interrupt to pause it.

Resuming a session restores a goal that was still standing, and picks the loop back up. The
condition carries over; the timer, turn count, and token baseline start fresh. A goal that was
already achieved or cleared is history and is not restored.

If the computer is signed in to a different account than the session's, the goal shows as paused
and spends nothing. It picks back up once you sign in with `/auth`, or when the session is next
opened if it was unloaded meanwhile.

## How the check works

After each turn, the session sends the condition and a budgeted excerpt of the conversation to
its model and asks for a yes/no verdict with a one-sentence reason. The verdict
lands in the transcript either way, quietly while there is work left and as one line when
there is not:

```text
○ Goal not yet met… continuing
✓ Goal achieved (52s · 5 turns · 2.1k tokens)
```

A "no" starts the next turn with that reason as its guidance. A "yes" stops the loop. The
reason behind a "no" stays folded, like a tool call's output: click the line to see the goal
and the reason, or ctrl+o to open every block in the transcript at once. `/goal` reports the
last reason alongside the turn count and token spend. If a check itself fails — the gateway is down, the reply is
unparseable — the failure is reported, the loop stops, and the goal stays set for the next
turn's check, so a broken checker can never spin the session. `/goal resume` restarts it
without waiting for that turn.

A turn that ends while background agents or commands are still running is waiting for them,
so the check waits too. So does a web fetch that Send now left running. It runs after the turn
that reads the last result, or as soon as you stop the last of the work. Until then the goal stays active, and a turn or time limit in the
condition takes effect only when the check next runs. Every goal turn tells the agent that
work left running holds the check, so it stops a dev server or watcher it no longer needs
before it ends the turn.

A long wait gets a check-in: a turn that looks at the work still running, keeps waiting if it
is progressing, and stops or redirects what is stuck. The first comes 30 minutes into the
wait, the next an hour after that, then every two hours, and no more than three in a row
before you next send a message:

```text
○ Goal check-in: background work still running (1h 30m)
```

Check tokens are billed like any other request on the session model and are small next to a
turn.

## Subagents in a long goal

A session can start 200 subagents in any 24 hours, counting nested ones and skills that run as
subagents, such as `/code-review`. This stops a runaway loop. Each subagent stops counting 24
hours after it started, and messaging one that already exists doesn't count. At the limit, piko
says how long until the session can start another.

To change the limit, set "Subagent daily limit" in `/settings`, which applies to the open session
right away, or `subagentDailyLimit` in `code.json`, which applies to sessions opened from then on.
If the project's settings or your organization's set it, theirs apply when a session opens.

## Non-interactive runs

`/goal` works with `--prompt`, where the run follows the loop to completion before exiting:

```bash
pw piko -p "/goal CHANGELOG.md has an entry for every commit since the last tag, or stop after 10 turns"
```

The model's answer goes to stdout; the goal's progress lines go to stderr, so piping the
result stays clean. Reading (`/goal`) or clearing (`/goal clear`) prints its text and exits
without running a turn. Interrupt with ctrl+c to stop before the condition is met; that pauses
the goal, so `pw piko -r <id> -p "/goal resume"` picks the same run back up.

A run waits for background agents and commands the goal's check is waiting on, but only for
10 minutes after the last turn. Then it stops what is still running, pauses the goal, and
exits with the last turn's answer, so a dev server left running can't hold the run forever:

```text
Background work still running 10m after the last turn (command "npm run dev"); stopping it and pausing the goal.
```

Set `promptBackgroundWaitMinutes` in `code.json` to wait longer, or to `-1` to wait however
long the work runs.

Background commands a `--prompt` run started, with or without a goal, are stopped when it exits,
including when it is interrupted or killed. If it is killed while its prompt is queued or its turn
is running, the daemon still runs that turn, and the commands are stopped once it ends, or once
anything in the session needs an approval.

Other work a run leaves in the daemon keeps going without those commands: a background agent still
running, or a goal whose run was killed. Commands that work starts later aren't tied to the run.

Commands that were already running in a session resumed with `-r` are left alone, unless a goal
reaches the wait limit above, which stops everything still running.
