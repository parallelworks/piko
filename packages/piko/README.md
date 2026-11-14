# @parallelworks/code

Shared client logic for pw code sessions on Parallel Works ACTIVATE: the calls
and data hooks a session's pages read through, what a session's daemon sends,
and the transcript its history and live event stream reduce to. Every app that
shows a session uses the same code, so a session reads the same in each.

It draws nothing. The host hands it an API client, which carries the
platform's address and signs each request, and a way to open its sockets; it
renders the messages this package turns the session into, worded in the
reader's language.

```bash
pnpm add @parallelworks/code @parallelworks/ui @parallelworks/problem react openapi-fetch swr use-intl
```

`@parallelworks/ui`, `@parallelworks/problem`, `react`, `openapi-fetch`, `swr`
and `use-intl` are peer dependencies. Only the ui package's two entries without
a DOM are imported: `@parallelworks/ui/ai/headless`, for the message and part
types and the reducers that build them, and `@parallelworks/ui/headless`, for
its duration format and its clock. Of `@parallelworks/problem`, only its root,
to read an error's code as the host's own error messages do.

## What is in it

- `createPwCodeApi(client, options)`, the calls and SWR data hooks of pw code
  sessions over the host's `openapi-fetch` client: the sessions and machines
  listed (`useSessions`, `useMachines`), a session's transcript
  (`useSessionDetail`), its live event feed (`useSessionEvents`), what can be
  done to it (`useSessionMutations`, `sendMessage`, `steer`, `answerApproval`,
  `resolveTyped`, ...), its subagents, pull requests and worktree, and the
  Claude Code models, accounts and sign-in of its machine.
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
- Starting a session, as hooks a host draws its own start screen over:
  where it starts (`useStartLocation`, `startMachines`), the permission mode
  it starts in (`useStartPermissionMode`, `startingMode`), its model,
  allocation and Claude Code account (`useStartModel`), and the start itself
  with its first prompt and images (`useStartSession`). The host passes in its
  saved preferences and opens the session once it starts.
- Choosing that directory: a machine's directories as it lists them
  (`listDirectories`, `useDirectories`), and the rows a path field offers
  under what is typed, the directory it names, the recent ones and the
  directories inside it (`usePathCompletion`, `pathCompletions`), with the
  helpers that read typed text as a path (`splitTypedPath`, `typedDirectory`,
  `joinDirectory`, `parentDirectory`).
- The models a session can run (`isClaudeModel`, `runsClaude`, `canRunModel`,
  `modelLabel`), the picker a typed command opens (`pickerCommand`), and the
  machine's Claude models a model picker offers (`useModelCatalog`).
- A session's working directories: the path helpers that cut a long path to
  fit (`pathSegments`, `shortestPath`, `cutToFit`, `cutSpacing`,
  `lastSegmentAt`), where a directory is saved (`isSavedDirectory`,
  `directoryScopes`), what an approval allowed in one (`allowedAccess`), and
  closing one added for the session only (`useRemoveSessionDirectory`).
- The choice to keep or remove a session's worktree when the session is
  deleted (`useWorktreeChoice`), and what removing it would delete
  (`worktreeWork`).
- Where typed text goes (`slashAction`, `shellCommand`) and the commands a
  session offers (`paletteOptions`), read from the structural `PwCodePalette`.
- The short label of a pull or merge request link (`pullRequestLabel`,
  `pastedPullRequestLabel`), and how a session's pull requests are listed:
  their order (`orderPullRequests`), which fold into a count and how the
  counts read (`foldPullRequests`, `donePullRequestsToFold`,
  `pullRequestGroupState`, `pullRequestWords`), and the row of directories
  and pull requests under a session's title (`sessionContextRow`).
- What a session's header offers: picking the session up in a terminal
  (`terminalHandoffPanel`), the line a turn shows while it waits for a usage
  limit (`useUsageLimitWait`), the worktree the session works in, read again
  when it moves (`useFollowedWorktree`), and how sessions get listed
  (`howSessionsAppear`).
- The messages a session is shown in, in English, Spanish, Japanese, Korean
  and Chinese (`loadPwCodeMessages`), and the words built from them: a
  session's label and status (`sessionLabel`, `sessionStateText`), why a
  machine can't be reached (`machineHint`), what the composer says while it is
  locked (`composerState`), and the transcript's own lines
  (`useTranscriptWords`, `useGoalNotice`, `useCompactionNotice`,
  `useRecapNotice`, `useToolStrings`).
- Every word of `@parallelworks/ui/ai`'s chat a session's pages show, by
  `ChatStrings` section (`usePwCodeChatStrings`), for a host to pass as its
  chat config's `strings`.
- How long ago something happened, as "5m", for labels passed as strings
  (`useCompactAgo`). It reads the `agents` messages, not `@parallelworks/ui`'s
  `time` strings, and re-reads every 30 seconds on the ui package's clock.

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

## The API

```ts
import { createPwCodeApi } from '@parallelworks/code'
import createClient from 'openapi-fetch'
import type { paths } from './api' // the host's own types of the platform's API

const client = createClient<paths>({ baseUrl: 'https://activate.example.com' })
export const pwCode = createPwCodeApi(client, {
  // The event feed's socket, opened on the platform's host and signed in as
  // the client is. It may resolve asynchronously, after fetching a token.
  openSocket: path => new WebSocket(`wss://activate.example.com${path}`),
})
```

Create it once per client, at module level. Its hooks key SWR's cache as
`@parallelworks/client/swr`'s hooks do (`['api', path, init]`, or `null` for a
read they skip), and throw the client's error as those do, so a host that reads
the same routes through those shares their cache entries, and revalidating one
revalidates the other. `hidden`, when given, says the app is out of sight,
where animation frames do not run and feed frames are applied as they arrive.

The package carries the types of the routes it calls (`PwCodePaths`), generated
from the platform's OpenAPI spec. A client whose own API types lack one of
those routes, or type one differently, is refused at compile time, naming the
routes it lacks; regenerate the host's types from a newer spec.

## Using the hook

```tsx
import {
  pasteRefs,
  pendingMessages,
  turnRunning,
  usePwCodeTranscript,
} from '@parallelworks/code'
import { pwCode } from './pwCode'

function useSession(machine: string, sessionId: string) {
  // The session's status, history and last seq.
  const { data: detail, mutate } = pwCode.useSessionDetail(
    machine,
    sessionId,
    undefined
  )
  const { transcript, onEvent, cursor, sendMessage } = usePwCodeTranscript({
    sessionId,
    detail,
    // Resolves to { turnId, queued } once accepted, or { error } to show.
    send: async (text, pastes, images) => {
      const { data, error } = await pwCode.sendMessage(machine, sessionId, {
        text,
        ...pasteRefs(pastes),
        ...(images ? { images } : {}),
      })
      return error ? { error: error.message } : data
    },
    onEffect: effect => {
      // What a frame asks of the host: 'refetch', 'cleared', 'state' or 'notice'.
      if (effect.type === 'refetch') {
        void mutate()
      }
    },
  })
  // The feed reconnects from cursor(), the last seq applied.
  pwCode.useSessionEvents(machine, sessionId, cursor, onEvent)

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
transcript's own lines in the reader's language: `useGoalNotice()`,
`useCompactionNotice()`, `useRecapNotice()` and `useTranscriptWords()` give
them from this package's messages. `imageUrl` turns an image's `ref` into the URL the host serves it
from.

On the web, `SessionView` from `@parallelworks/ui/ai` draws these messages. A
host with its own components renders `ChatMessage` and its parts itself.

## No DOM

The build imports `react`, `luxon`, `swr`, `use-intl`, `gemoji` (for the
emoji shortcodes in a session's name), `@parallelworks/ui/ai/headless`,
`@parallelworks/ui/headless` and `@parallelworks/problem`, and its
declarations `openapi-fetch` too, and
nothing else, so it loads where there
is no DOM: a React Native bundle, a server, a test. It opens sockets only
through the host's `openSocket`. The reducers need no React at all.

## Versions

The wire types follow the pw code daemon. Before 1.0 a minor release can
change them.
