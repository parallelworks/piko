# Remote control in piko

Remote control lets the owner continue the same session running on the host from another interface.
The daemon keeps the conversation, tools, files, credentials, and running work on the host;
attached clients send instructions, answer approvals, and watch the same session.

This document defines the daemon's remote-control contract. The platform provides
the authenticated tunnel and web interface.

## Owner authority and approvals

A remote client represents the same owner as the local client. Approving an action remotely
authorizes that action on the host, with the host user's access to files, credentials, and
services. Approvals belong to a particular pending request in that session; the first answer
wins and other attached clients receive the resolution.

Permission modes govern which tools can run and when they need confirmation. They do not
provide an OS sandbox or isolate approved code from the daemon's Unix user. The session opt-in,
local settings controls, and permission ceiling are application safeguards.
OS isolation requires a separate execution boundary, such as a dedicated user or container.

## Opt-in and disconnection

Remote control starts off for locally created sessions. `/rc` or `/rc on` enables it for the
current session; `pw piko --remote` does the same when starting or resuming a session. An
explicit `--remote=false` disables it. `/rc status` reports the current choice. The session
header preserves the choice across eviction, resume, and daemon restart. The status line shows
a bare `/rc` while the web app can drive the session, and `/rc connecting`, `/rc offline` or
`/rc view-only` when it can't. `/rc ?` means the link's state isn't known: a new session before
its first message, or an older daemon.

Run `/web` in the terminal to get a link to the current session, even during a turn. If remote
control is off, piko asks before turning it on for that session. Enter on the default choice
or Escape leaves it off. The link uses the same permission ceiling as `/rc`.

`/rc off` blocks subsequent remote access to the session and disconnects its remote event
feeds. It leaves local clients attached. Work already accepted by the daemon, including queued
messages and goals, can continue; disconnection does not cancel that work or undo its effects.
Interrupt running work and pause or clear goals separately when that is the intended outcome.

The host owner's `/settings` controls four independent defaults. `/rc setup` asks about all but
Allow remote shell commands in turn, starting on the recommended answer (on, on, `auto`) and
saving each one as it is answered. Only the host's local client may change them, so the web is
refused with `standing_grant`, and a local client other than piko in a terminal gets
`command_unavailable`.

| Setting | Default | Effect |
| --- | --- | --- |
| Remote control for new sessions | Off | Enables remote control for newly created local sessions. Resumed sessions keep their recorded choice. |
| Allow remote session start | Off | Allows the owner to create sessions remotely. Those sessions start with remote control enabled unless explicitly disabled in the create request. |
| Allow remote shell commands | Off | Allows `!` commands typed remotely to run in sessions with remote control on. While off, the daemon refuses them with `remote_shell_off`; the terminal's own `!` is unaffected. |
| Remote permission ceiling | `auto` | Caps the permission mode remote clients may use. |

After the ceiling, `/rc setup` asks whether to open existing sessions to the web app.
**No** (the default) leaves them unchanged. **Yes** is a one-time action, independent of the
new-session default. It includes listed sessions across workspaces, even archived sessions
and those closed with `/rc off`. It doesn't unarchive them or change their order. Sessions
held by another process or stamped with a different account are skipped. The terminal
reports how many sessions it opened and how many it couldn't change.

These settings come only from the host user's settings file and the machine's own (below),
never workspace settings. They are changed through the host's local client, including an
owner-authenticated SSH attachment. In this contract, “local” means a direct owner client
without the platform bridge's origin marker, not physical presence at the machine. An attached
client's settings apply to the host running the daemon.

### The machine's settings

`/etc/pw/code.json` sets the same settings, and `selfConnect`, for every user of the machine:

```json
{"remoteControl": {"start": true, "newSessions": true, "selfConnect": false, "maxPermissionMode": "accept-edits"}}
```

pw reads it only when root owns it and nobody else can write it; one anyone else could write
counts as absent. Its values are defaults: the user's own settings file overrides each one it
sets.

The user workspace image turns on remote start and remote control for new sessions this way,
and turns off self-connect, since the platform reaches the workspace's daemon through the
workspace's API.

With `"managed": true` beside `remoteControl`, the machine's administrator decides remote control
alone. This is for a machine whose only rightful client is the platform, such as the pod a piko
session runs in on Kubernetes:

- The user's settings file can't change remote control. The daemon refuses both
  `PATCH /v1/remote-policy` and `POST /v1/remote-policy/enable-existing` with
  `machine_managed`. A root-owned file that pw can't
  read or parse, or a managed one whose `remoteControl` doesn't parse, counts as managed at
  the defaults, so a mistake in it closes the machine rather than opening it.
- Every request to the daemon counts as remote, whether or not it carries `X-PW-User`. Anything
  that reaches the socket runs as the daemon's user, as the agent's own commands do, so the
  remote permission ceiling and the other remote limits apply to all of them. For the same
  reason a daemon started from an updated pw can't take running sessions over from its
  predecessor; each reopens from its transcript when next used. A pod never updates pw in
  place: it gets the new one when it is recreated.

The remote API cannot change these settings, toggle a session's opt-in, or add standing grants.
In `accept-edits` mode, remote shell and MCP actions require individual approval; in `auto`, the
automatic reviewer answers those approvals, as it does locally. Remote turns
do not use saved allowlists or skill grants to skip those prompts. A remote `!` command, once
Allow remote shell commands is on, runs only what a remote one-time approval of the same Bash
call could.

A skill or custom command sent remotely is refused when it runs
[shell placeholders](skills.md#dynamic-context-injection), other than a built-in skill's own.
Scheduled prompts, and skills the model starts itself, are not refused on a remote turn. There
a placeholder, other than a built-in skill's own, runs only if the turn's permission mode allows
its command without asking; otherwise a notice takes its place.

Raising the ceiling to `bypass-permissions` is an explicit host-owner choice that permits remote
clients to select that mode and run tools without individual prompts. A session already above
the ceiling remains viewable and interruptible remotely, but remote clients cannot send messages
or approve actions in it. Changing the ceiling affects subsequent requests and turns; it does
not cancel work already accepted or retroactively change a running turn's ceiling.

## Transport and ownership

The daemon binds one owner-only Unix socket shared by local clients and the authenticated
platform bridge. A nonempty `X-PW-User` header marks a request as remote for policy enforcement.
The daemon trusts the bridge to supply that marker; it does not authenticate a browser using
the header. Direct owner clients, including the SSH TUI attachment, omit it.

Before forwarding HTTP or WebSocket traffic, the platform integration must:

- Authenticate the platform account and authorize the requested machine and session for that
  account. Machine access alone does not grant access to another owner's sessions.
- Refuse a platform session that is impersonating the account. Impersonation grants the
  platform account, not the owner's authority to run code on the host.
- Bind the authenticated owner to the correct host Unix user and forward only to that user's
  daemon socket. Session listings and registry summaries must obey the same ownership rules.
- Strip incoming `X-PW-User`, `X-PW-User-Token`, `X-PW-Subject`, and `X-PW-ImpersonatedBy`
  headers, then set a nonempty `X-PW-User` from the authenticated owner on every forwarded
  HTTP request and WebSocket handshake. Stamp it after removing hop-by-hop headers. Never
  expose a raw tunnel that lets browser clients omit or replace this marker.
- Bind a tunnel to its platform subject and disconnect it when that identity changes. Session
  opt-in must not transfer a prior owner's sessions to the newly signed-in account.
- Preserve the daemon's policy errors and use authenticated, encrypted transport.

The daemon's filesystem permissions protect its socket from other Unix users. Socket access
does not establish the remote browser's identity; that check belongs to the authenticated
platform transport. Omitting the origin marker grants local-client authority, so bridge
authentication, owner binding, and header rewriting are part of the trusted boundary.

## Bridge compatibility

Protocol version 2 uses the shared socket. A bridge connecting directly must verify
`GET /v1/status` before forwarding requests. The stdio transport is
`pw code daemon proxy --trusted-bridge`: it checks the protocol on the connection it will relay,
then emits `OK` followed by a newline and relays bytes unchanged. The bridge must already have
authenticated the owner and must stamp the headers described above; this command does not
rewrite HTTP. A missing daemon returns `ERR no_daemon ...`; a failed protocol check returns
`ERR daemon_outdated ...`. Both failures close the connection without forwarding client bytes.

A bridge that relays to the socket itself, such as the user workspace's API, runs the hidden
`pw code daemon ensure`, which starts the daemon if it is not running, checks its protocol, and
prints `{"socket": ..., "protocolVersion": ...}`. The bridge then checks each connection's
`GET /v1/status` against that protocol, and runs the command again when a connection fails the check.
What decides whether the machine may stop runs the hidden `pw code daemon busy`, which prints
`{"busy": ...}` from a running daemon's status and never starts one.

Older daemons must be restarted with the updated CLI. Local TUI and SSH clients continue to use
the shared socket, subject to the existing protocol-version check.

## Self-connect

A computer with no pw agent reaches the platform through the daemon's own tunnel
(`/ws/agentd/tunnel`, QUIC first with a WebSocket fallback). The daemon dials it only while
something on the machine is open to remote drive: remote session start is allowed, or a live or
recorded session has `/rc` on. It authenticates with the machine's signed-in platform
credential, re-reads that credential every 30 seconds, and reconnects when the identity changes.
`remoteControl.selfConnect: false` in the user settings file turns it off.

The tunnel carries only the `CONNECT pwcode:` verb: the daemon answers `OK` and serves its own
API on the stream, and answers `ERR unsupported ...` to anything else. Every request that
arrives over it is remote, whether or not the platform stamped `X-PW-User`. The platform lists
the machine under a stable id kept in the state directory as `code-<hostname>.machine-id`,
which `GET /v1/status` reports as `machineId`. Dropped connections, and a credential check the
platform could not finish (`auth_unavailable`, 503), reconnect with backoff. A computer that slept
redials as soon as it wakes, rather than waiting up to a minute for the old link to time out. A refusal (a
rejected credential or an older platform that does not offer the tunnel) is retried after
30 seconds, doubling for each refusal of the same credential up to 10 minutes, so a
re-enabled account or a raised limit still recovers. A changed credential (a new
`pw auth`) or the owner acting (`/rc`, a settings change) dials at the next check. Only
another connection taking the machine over holds the tunnel down, until the owner acts again or
the signed-in identity changes. Each user can have `AGENTD_MAX_COMPUTERS` (default 20) computers
connected at once; a machine already connected re-registers within its own slot, and one beyond
the cap is refused like a rejected credential. `/rc status` reports the tunnel's state.
