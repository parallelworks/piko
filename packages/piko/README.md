# @parallelworks/code

What every client that shows pw code sessions shares. The web app's `/code`
pages use it today; it lives outside `packages/web` so the mobile app and
ACTIVATE Studio can take the same code instead of keeping a copy.

It holds:

- the wire a pw code daemon serves, as far as a client reads it (the `PwCode…`
  types);
- the transcript: the pure reducers that turn a session's replayed history and
  live event stream into the messages and parts `@parallelworks/ui/ai` draws,
  and `usePwCodeTranscript`, the React state they reduce into;
- the URLs a session's images are served from.

## What belongs here

Code moves here only when it runs the same in every host:

- The host owns the fetch and the socket. Nothing here imports an API client,
  opens a WebSocket, or knows how a host signs its requests; it takes callbacks.
- No router, translations or user preferences. Text a person reads comes in
  from the host, as `TranscriptWords` and `GoalNotice` do.
- Nothing that needs a DOM. A native app imports this package, so from
  `@parallelworks/ui` it takes only `@parallelworks/ui/ai/headless`; the other
  entries reach React components, and lint refuses them here.
- A host that generates its API types asserts that they extend the wire types
  here, as `packages/web/routes/_main/_ai/code/-agentsApi.test.ts` does, so a
  change to the daemon's wire fails type-checking in every host.

`cmd/cli/cmd/code` is the spec for the wire and for how a session is drawn, so
change this package with it.

## Not published yet

The package is private: the web app imports its source through the workspace,
and nothing is built or released from here.
