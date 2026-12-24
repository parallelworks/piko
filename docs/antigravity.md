# Google AI plans through Antigravity in piko

piko can run a session on the models of a Google AI plan, such as Google AI Ultra, through Google's
[Antigravity CLI](https://antigravity.google/product/antigravity-cli/) (`agy`). piko starts `agy acp` and
talks to it over the [Agent Client Protocol](https://agentclientprotocol.com). Antigravity runs the
model and its agent loop on your plan. piko keeps everything else: its tools, permission modes and
rules, auto review, hooks, OS sandbox and the session's history.

## Set up

Install the Antigravity CLI on the computer that runs the piko daemon, then sign in once:

```sh
agy login
```

piko uses the account `agy` is signed in to, unless you [add others](#accounts). It finds `agy` on the
daemon's `PATH` or in `~/.local/bin`. For a session on another computer, install and sign in to `agy`
there.

## Accounts

piko can keep several Google accounts signed in on one computer and run each session as the one you
choose. `default` is the account `agy` itself is signed in to; the others are piko's, and don't change
what `agy` uses when you run it yourself.

In the terminal:

```sh
/antigravity                  # the accounts, their plans and what is left of each limit
/antigravity login work       # sign in to an account named work, and switch the session to it
/antigravity use work         # switch the session to an account already signed in
/antigravity remove work      # sign the account out and delete it from this computer
```

On the web, `/accounts` lists them with their usage beside your other AI accounts. There you can also
rename an account and, when a session waits at a Claude Code limit, take its other sessions along to an
Antigravity account. A sign-in on the web shows Google's page to open and a terminal to paste its code
in.

Switching keeps the conversation. While a turn runs, the switch waits for it to end. A new session
starts on the account last chosen on that computer, or on the one `--account` names:

```sh
piko --backend acp --account work
```

An account in use by a session or a sign-in can't be removed. piko refuses to run a session on an
account that is signed out rather than run it as another one.

Each added account has a folder of its own under piko's configuration directory
(`antigravity/accounts/<name>`), where `agy` keeps its sign-in in a file that only you can read rather
than in the system keyring, which holds one Antigravity account per computer. While a session runs, its
own folder links to that file; the link goes when `agy` stops.

## Start a session

```sh
piko --backend acp -m gemini-4-neon
piko --backend acp                    # the Antigravity model last picked in /model, else agy's default
piko -m acp/antigravity/gemini-4-carbon
```

In `/model`, Antigravity's models are listed in their own group, on the web as well as in the
terminal. The list comes from `agy`, so it shows the models your plan offers, Gemini and Claude
among them. A model's thinking levels are its reasoning efforts. Switching between Antigravity models
keeps the conversation, and so does switching to another backend's model and back.

Antigravity models bill no ACTIVATE allocation; they draw on your Google AI plan's quota. In the
terminal, `/status` names the account and its plan. `/cost` counts the tokens Antigravity reports for
each turn, and `/usage` shows what is left of the plan's limits. Antigravity limits its Gemini models
apart from the others it offers.

## What runs where

Antigravity runs without its own file, terminal and web tools, and its rules deny them. Every file
read, edit, search and command is one of piko's tools, which Antigravity calls through an MCP server
piko runs on loopback for the session.
Each call goes through piko's permission mode, rules, auto review and hooks, and commands run under
piko's sandbox, as they do on any other backend. Antigravity shows its model only the smallest images
in a tool's result, so piko sends the images its tools return, such as a picture ReadFile opens or the
frames ReadVideo takes, in a message to the running turn instead. Antigravity refuses a whole message
over one damaged image, so piko sends a note in place of an image it can't read.

A message you send while Antigravity works reaches it after its current tool calls, as on other
backends, and Antigravity reads it before its next step in the same turn. A message sent while it
only writes a reply reaches it when the reply ends, and Send now cuts the reply to deliver it at once.

Antigravity reads only what piko gives it. It starts in an empty folder with piko's system prompt
as its whole system prompt, so your own `~/.gemini` settings, hooks and MCP servers don't apply to
the session, and neither do a repository's `.agents` hooks, agents or MCP servers. Antigravity's own
connection to Google runs outside piko's sandbox, as Claude Code's connection to Anthropic does.

## History

piko's history is the session's record; Antigravity holds a copy of it.

- Each turn continues the same Antigravity conversation.
- After each turn, piko asks Antigravity to save a copy of the conversation. Rewinding to a turn
  continues from the copy saved at that turn, so Antigravity keeps its own record of everything
  before it.
- A branch or fork is a session of its own, without the copies. Its first Antigravity turn starts a
  new conversation, which reads the history before it written out in full.
- Turns another model took, such as after switching away and back, reach Antigravity in its next
  prompt, written out in full with each tool call's arguments and result. Very long results are cut
  short with a note. The newest 20 images go along, and an older one is a note where it was.
- A turn you stop, or cut with Send now, reaches Antigravity the same way, in the copy saved before
  that turn.
- After `/compact`, Antigravity starts a new conversation from piko's summary.

Each session keeps its conversations in a folder of its own under piko's state directory
(`antigravity/sessions/<session>`), with its subagents' in folders inside it. The folder keeps the
last 20 copies and goes when the session is deleted. Antigravity's log for the session is in the
folder's `antigravity-cli/log`.

## Turning it off

An organization admin can turn Antigravity off for everyone in the organization with the
**Antigravity** switch on the organization's piko page, or the `disableAntigravity` managed setting:

```json
{
  "disableAntigravity": true
}
```

On your own computer, set `"disableAntigravity": true` in `~/.config/pw/code.json`. A workspace's
settings can't turn it back on.

While it is off, piko refuses to start or resume a session on an Antigravity model or switch one to
it, lists no Antigravity models in `/model`, and refuses each turn and helper request of a session
already open on one, on the web and in the terminal. A reply Antigravity is working on when it is
turned off runs to its end, and a message sent meanwhile waits for the session's next turn on
another model. Other models stay available, and an open session can switch to one. piko asks the
platform for the organization's setting each time, and runs nothing on Antigravity while it can't
get an answer, unless it has had one from the platform before.

## Limits

- The subagent model picker doesn't list Antigravity models. Subagents an Antigravity session starts
  run on its model, unless you picked a subagent model in `/settings`, or the agent type or the call
  that starts one names another.
- A per-turn token budget (`maxTurnTokens`) is checked once a reply's tool calls finish, so a turn can
  go past it by a reply.
- piko needs an Antigravity CLI that can fork, resume and close sessions over ACP. Run `agy update`
  if piko says yours can't.

## Terms

piko runs the unmodified Antigravity CLI through the Agent Client Protocol, which Antigravity's
[FAQ](https://antigravity.google/docs/faq/) lists among the permitted ways to use it from another
program. Sessions use your Antigravity quota, not the separate allowance Google offers Ultra
subscribers in a list of third-party apps.

## Troubleshooting

- **Antigravity is not signed in:** run `agy login` on the computer running the session, or
  `/antigravity login <name>` for an account you added, then try again.
- **The Antigravity CLI isn't installed:** install it from
  [antigravity.google/download](https://antigravity.google/download), or put `agy` on the daemon's
  `PATH`. After changing that `PATH`, stop the daemon with `piko daemon stop`; the next `piko` starts
  it again.
- **No Antigravity group in `/model`:** the computer has no `agy`, Antigravity is
  [turned off](#turning-it-off), or the web client reaches a piko daemon older than Antigravity
  support.
