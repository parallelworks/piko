# Token usage in `pw code`

`/cost` shows cumulative session token usage and estimated cost, including subagents,
compaction, session naming, prompt hooks, goal checks, and verification agents. The
totals survive daemon restarts and session resume. `/clear` starts a new session with
fresh totals; resuming the previous session restores its recorded usage.

Usage is appended to the existing session files under
`~/.local/state/pw/code-sessions/` (or `$XDG_STATE_HOME/pw/code-sessions/`). Subagent
records live in their own transcripts under `<session-id>/subagents/`. Retention and
session deletion remove these records with the rest of the session.

Each `type: "usage"` JSONL entry contains a timestamp and a `usage` object with:

- `request_id`: a locally generated identifier for one model request attempt.
- `session_id`: the owning session or subagent transcript ID.
- `model`: the model identifier, including its provider qualification.
- `purpose`: `conversation`, `compaction`, `naming`, `hook`, or `hook_agent`.
- `tokens`: input (`prompt_tokens`), output (`completion_tokens`), total tokens,
  and reported prompt-cache details. Cached tokens are included in input tokens.
- `reasoning_tokens`: reasoning output when supplied by the Responses transport;
  these tokens are already included in output tokens.
- `estimated`: true when the provider omitted usage and the counts were estimated
  locally. Failed attempts with no output and no reported usage have no record.
- `pricing`: the known per-token rates used for that request's cost estimate.
- `ancestors`: the parent session IDs whose totals include this request.

Retracted and interrupted responses still count when usage was reported or output
was received. Compaction preserves earlier usage records even though it replaces
the active conversation. Usage records are not sent to the model.

Resuming sums each request once and restores subagent totals separately from the
main agent's own usage. Forks inherit conversation history but start with fresh
usage totals. When reading copied subagent transcripts, only count records whose
`session_id` matches the transcript's current ID; duplicate `request_id` values
must not be summed again.

Cost remains an estimate. Saved rates keep historical estimates stable if model
pricing changes. A request without known pricing still records its tokens but
contributes no dollar estimate. Provider billing remains authoritative.

Sessions created before usage persistence show a notice that historical usage is
unavailable. New requests are recorded, but earlier consumption cannot be recovered
from the conversation text. The live context-size estimate is separate from these
cumulative totals and is recomputed when a session resumes.
