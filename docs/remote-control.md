# Remote control in `pw code`

Remote control lets the owner continue the same session running on the host from another interface.
The daemon keeps the conversation, tools, files, credentials, and running work on the host;
attached clients send instructions, answer approvals, and watch the same session.

This document defines the daemon's remote-control contract. The platform's authenticated
tunnel and web interface are separate integration work in the [Agents Web UI epic](agents-web-ui-epic.md).

## Owner authority and approvals

A remote client represents the same owner as the local client. Approving an action remotely
authorizes that action on the host, with the host user's access to files, credentials, and
services. Approvals belong to a particular pending request in that session; the first answer
wins and other attached clients receive the resolution.

Permission modes govern which tools can run and when they need confirmation. They do not
provide an OS sandbox or isolate approved code from the daemon's Unix user. The separate
remote socket, local settings controls, and permission ceiling are application safeguards.
OS isolation requires a separate execution boundary, such as a dedicated user or container.

## Opt-in and disconnection

Remote control starts off for locally created sessions. `/rc` or `/rc on` enables it for the
current session; `pw code --remote` does the same when starting or resuming a session. An
explicit `--remote=false` disables it. `/rc status` reports the current choice. The session
header preserves the choice across eviction, resume, and daemon restart.

`/rc off` blocks subsequent remote access to the session and disconnects its remote event
feeds. It leaves local clients attached. Work already accepted by the daemon, including queued
messages and goals, can continue; disconnection does not cancel that work or undo its effects.
Interrupt running work and pause or clear goals separately when that is the intended outcome.

The host owner's `/settings` controls three independent defaults:

| Setting | Default | Effect |
| --- | --- | --- |
| Remote control for new sessions | Off | Enables remote control for newly created local sessions. Resumed sessions keep their recorded choice. |
| Allow remote session start | Off | Allows the owner to create sessions remotely. Those sessions start with remote control enabled unless explicitly disabled in the create request. |
| Remote permission ceiling | `accept-edits` | Caps the permission mode remote clients may use. |

These settings come only from the host user's settings file, never workspace settings. They
are changed through the host's local client, including an owner-authenticated SSH attachment.
In this contract, “local” means the owner's main daemon socket, not physical presence at the
machine. An attached client's settings apply to the host running the daemon.

The remote API cannot change these settings, toggle a session's opt-in, or add standing grants.
In `accept-edits` mode, remote shell and MCP actions require individual approval. Remote turns
do not use saved allowlists or skill grants to skip those prompts. Direct shell execution and
shell expansion without an approval step are unavailable through the remote API.

Raising the ceiling to `bypass-permissions` is an explicit host-owner choice that permits remote
clients to select that mode and run tools without individual prompts. A session already above
the ceiling remains viewable and interruptible remotely, but remote clients cannot send turns
or approve actions in it. Changing the ceiling affects subsequent requests and turns; it does
not cancel work already accepted or retroactively change a running turn's ceiling.

## Transport and ownership

The daemon binds two owner-only Unix sockets: the main socket for local clients and a remote
socket for the platform bridge. The remote listener classifies every request as remote,
discards supplied identity headers, and applies the host's policy. Its injected `X-PW-User`
header is an internal origin marker, not evidence of an authenticated platform identity.

Before forwarding HTTP or WebSocket traffic, the platform integration must:

- Authenticate the platform account and authorize the requested machine and session for that
  account. Machine access alone does not grant access to another owner's sessions.
- Bind the authenticated owner to the correct host Unix user and forward only to that user's
  remote socket. Session listings and registry summaries must obey the same ownership rules.
- Bind a tunnel to its platform subject and disconnect it when that identity changes. Session
  opt-in must not transfer a prior owner's sessions to the newly signed-in account.
- Preserve the daemon's policy errors and use authenticated, encrypted transport.

The daemon's filesystem permissions protect its sockets from other Unix users. Socket access
does not establish the remote browser's identity; that check belongs to the authenticated
platform transport. The remote listener is not a general-purpose network authentication service.
