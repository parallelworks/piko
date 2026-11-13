# @parallelworks/code

Shared client logic for pw code sessions on Parallel Works ACTIVATE: what a
session's daemon sends, and the transcript its
history and live event stream reduce to. Every app that shows a session uses
the same code, so a session reads the same in each.

It draws nothing and makes no requests. The host fetches the session, holds
the socket and renders the messages; this package turns the one into the
other, and words them in the reader's language.

```bash
pnpm add @parallelworks/code @parallelworks/ui react use-intl
```

`@parallelworks/ui`, `react` and `use-intl` are peer dependencies. Only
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
- The messages a session is shown in, in English, Spanish, Japanese, Korean
  and Chinese (`loadPwCodeMessages`), and the words built from them: a
  session's label and status (`sessionLabel`, `sessionStateText`), why a
  machine can't be reached (`machineHint`), what the composer says while it is
  locked (`composerState`), and the transcript's own lines
  (`useTranscriptWords`, `useCompactionNotice`, `useRecapNotice`,
  `useToolStrings`).

## Messages

The messages are use-intl catalogs, keyed by namespace (`agents`,
`agentTranscript`). Load them for the reader's language and merge them into the
host's own, wherever its `IntlProvider` takes messages:

```tsx
import { loadPwCodeMessages, pwCodeLocales } from '@parallelworks/code'
import { IntlProvider } from 'use-intl'

// One of pwCodeLocales; any other locale rejects.
const code = await loadPwCodeMessages(locale)

root.render(
  <IntlProvider locale={locale} messages={{ ...hostMessages, ...code }}>
    <App />
  </IntlProvider>
)
```

Each language is its own import, so a bundler that splits code loads only the
one shown. The JSON files themselves ship too, as
`@parallelworks/code/locales/<lang>/<namespace>.json`.

The functions that word a session take a translator over the `agents`
namespace. `usePwCodeTranslations('agents')` gives one typed from these
catalogs, whatever the host declares to use-intl; outside React, use-intl's
`createTranslator` makes one:

```ts
import { createTranslator } from 'use-intl'
import { loadPwCodeMessages, sessionStatusText } from '@parallelworks/code'

const t = createTranslator({
  locale: 'es',
  messages: await loadPwCodeMessages('es'),
  namespace: 'agents',
})
sessionStatusText({ status: 'awaiting_approval' }, t) // "aprobación necesaria"
```

A host that types its own messages for use-intl adds `PwCodeMessages` to them,
so its `useTranslations('agents')` checks keys too.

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
transcript's own lines in the reader's language: `useCompactionNotice()`,
`useRecapNotice()` and `useTranscriptWords()` give them from this package's
messages. `imageUrl` turns an image's `ref` into the URL the host serves it
from.

On the web, `SessionView` from `@parallelworks/ui/ai` draws these messages. A
host with its own components renders `ChatMessage` and its parts itself.

## No DOM

The build imports `react`, `luxon`, `use-intl`, `gemoji` (for the emoji
shortcodes in a session's name) and `@parallelworks/ui/ai/headless`, and
nothing else, so it loads where there is no DOM: a React Native bundle, a
server, a test. The reducers need no React at all.

## Versions

The wire types follow the pw code daemon. Before 1.0 a minor release can
change them.
