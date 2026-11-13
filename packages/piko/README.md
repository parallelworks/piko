# @parallelworks/code

Shared client logic for pw code sessions on Parallel Works ACTIVATE: what a
session's daemon sends, and the transcript its
history and live event stream reduce to. Every app that shows a session uses
the same code, so a session reads the same in each.

It draws nothing and makes no requests. The host fetches the session, holds
the socket and renders the messages; this package turns the one into the
other.

```bash
pnpm add @parallelworks/code @parallelworks/ui react
```

`@parallelworks/ui` and `react` are peer dependencies. Only
`@parallelworks/ui/ai/headless` is imported from the ui package, for the
message and part types and the reducers that build them.

## What is in it

- The wire types (`PwCodeSessionDetail`, `PwCodeStreamEvent`,
  `PwCodeApprovalRequest`, ...): a session's replayed history, its event
  frames and the answers it accepts. A host that generates its API types can
  assert they extend these.
- The transcript reducers, which are pure functions: `initialTranscript` seeds
  a `TranscriptState` from a fetched session, `applyStreamEvent` applies one
  event frame to it, and `historyToMessages` maps replayed history alone.
- `usePwCodeTranscript`, the React state those reduce into, with sending,
  steering a running turn, and taking back a queued message.
- `approvalToPart` and `approvalAnswerBody`, between a session's approval
  requests and the answer it accepts.
- The paths a session's images are served from (`sessionImageUrl`,
  `sessionGitHubImageUrl`).
- What a list of sessions and machines means, as pure functions over the
  structural `PwCodeSession` and `PwCodeMachine`: which sessions wait on the
  reader and in what order they show (`triageSessions`, `newestFirst`,
  `needsYou`, `isActiveSession`, `isMidTurn`), the tone a row takes
  (`sessionVariant`), whether a machine can be reached or can start a session
  (`isMachineDown`, `canStartHere`), the folders a machine's sessions suggest
  (`recentDirectories`), and the command that picks a session up in a terminal
  (`terminalHandoff`).
- Where typed text goes (`slashAction`, `shellCommand`) and the commands a
  session offers (`paletteOptions`), read from the structural `PwCodePalette`.
- The short label of a pull or merge request link (`pullRequestLabel`,
  `pastedPullRequestLabel`).

## Using the hook

```tsx
import {
  pendingMessages,
  turnRunning,
  usePwCodeTranscript,
} from '@parallelworks/code'

function useSession(sessionId: string) {
  // The host's own fetch of the session: its status, history and last seq.
  const { detail, refetch } = useSessionDetail(sessionId)
  const { transcript, onEvent, cursor, sendMessage } = usePwCodeTranscript({
    sessionId,
    detail,
    // Resolves to { turnId, queued } once accepted, or { error } to show.
    send: (text, pastes, images) =>
      postMessage(sessionId, text, pastes, images),
    onEffect: effect => {
      // What a frame asks of the host: 'refetch', 'cleared', 'state' or 'notice'.
      if (effect.type === 'refetch') {
        refetch()
      }
    },
  })
  // The host's own socket: it reconnects from cursor(), the last seq applied.
  useSessionEvents(sessionId, cursor, onEvent)

  return {
    messages: transcript?.messages ?? [],
    streaming: transcript?.streaming ?? null,
    queued: transcript ? pendingMessages(transcript) : [],
    running: turnRunning(transcript),
    sendMessage,
  }
}
```

`steer` hands text to the turn that is running and `withdraw` takes a queued
message back; without them every message sent during a turn waits for it to
end. `goalNotice`, `compactionNotice`, `recapNotice` and `words` supply the
transcript's own lines in the reader's language, and `imageUrl` turns an
image's `ref` into the URL the host serves it from.

On the web, `SessionView` from `@parallelworks/ui/ai` draws these messages. A
host with its own components renders `ChatMessage` and its parts itself.

## No DOM

The build imports `react`, `luxon` and `@parallelworks/ui/ai/headless`, and
nothing else, so it loads where there is no DOM: a React Native bundle, a
server, a test. The reducers need no React at all.

## Versions

The wire types follow the pw code daemon. Before 1.0 a minor release can
change them.
