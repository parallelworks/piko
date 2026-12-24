# @parallelworks/piko

Shared client logic for piko sessions on Parallel Works ACTIVATE: the calls
and data hooks a session's screens read through, what a session's daemon sends,
the transcript its history and live event stream reduce to, and what each
screen around it shows. Every app that shows a session uses the same code, so
a session reads the same in each.

It draws nothing. The host hands it an API client, which carries the
platform's address and signs each request, and a way to open its sockets; it
renders the messages this package turns the session into, worded in the
reader's language, with its own components.

## Install

<!-- x-release-please-start-version -->
```bash
pnpm add @parallelworks/piko@0.18.0 @parallelworks/ui @parallelworks/problem react openapi-fetch swr use-intl
```
<!-- x-release-please-end -->

If you're migrating from `@parallelworks/code` (through 0.8.0), change your
imports, including locale paths, to `@parallelworks/piko`. Upgrade
`@parallelworks/ui` to at least 0.160.0 and regenerate your host's API types
for the new session routes. Use `usePanelHost` and `PwCodePanel` in place of
`useSessionPicker`, `pickerCommand` and `PwCodePicker`.

`@parallelworks/ui` (`>=0.160.0 <1`), `@parallelworks/problem`, `react`,
`openapi-fetch`, `swr` and `use-intl` are peer dependencies. Only the ui
package's two entries without a DOM are imported:
`@parallelworks/ui/ai/headless`, for the message and part types, the reducers
that build them and the chat's shared rules, such as its paste cards and the
model it picks first, and `@parallelworks/ui/headless`, for its duration and
byte formats and its clock. Of `@parallelworks/problem`, only its root, to
read an error's code as the host's own error messages do.

## What is in it

Most hooks take the API this package builds over the host's client, and
callbacks for whatever the host does itself: navigating, asking the reader,
showing a toast, wording an error. Types are exported beside each.

### The API and the wire

- `createPwCodeApi(client, options)`, the calls and SWR data hooks of piko
  sessions over the host's `openapi-fetch` client: the sessions and machines
  listed (`useSessions`, `useMachines`, `useMachine`,
  `useWaitingSessionCount`, and `useHeldSessions` for a listing already read,
  which never asks the machines), a session's transcript (`useSessionDetail`,
  and `preloadSessionDetail` to start reading it as the reader opens it, or
  `preloadSubagentDetail` as the reader opens it on a subagent), its
  live event feed (`useSessionEvents`), what can be done to it
  (`useSessionMutations`, `sendMessage`, `steer`, `withdrawQueued`,
  `withdrawDirection`, `answerApproval`, `resolveTyped`, ...), its settings
  (`useSessionSettings`), its commands (`usePalette`,
  `useBackgroundCommands`, `requestRecap`, `runGoal`), its subagents, pull
  requests, worktree, images and pastes, and the Claude Code models, accounts
  and sign-in of its machine, and the machine's directories
  (`useDirectories`, `usePathCompletion`, `useDirectoryTree`,
  `useStartDirectories`). It also reads
  the platform's models (`usePlatformModels`), the reader's allocations
  (`useAllocations`) and the AI chat a new session is to carry on
  (`useChatHandoff(chatId)`), and keeps the reader's choices in their account
  (`usePreference`).
- `createPwCodeSessions(client, options)`, only the sessions listed
  (`useSessions`, and `useHeldSessions` for a listing already read) and the
  count of those waiting on the reader (`useWaitingSessionCount`), for a host
  that shows them on every page and loads the rest of the API with the pages
  that show a session.
- `createPwCodeSkillsApi(api)`, `createPwCodeMcpApi(api)`,
  `createPwCodePermissionsApi(api)` and `createPwCodeHooksApi(api)`, the calls
  of a session's panels, built from the API apart from it, so a host loads them
  with the panel and not on every page. Each panel's hook (`useSkillsPanel`,
  `useMcpPanel`, `usePermissionsPanel`, `useHooksPanel`) takes its own.
- The wire types (`PwCodeSessionDetail`, `PwCodeStreamEvent`,
  `PwCodeApprovalRequest`, ...): a session's replayed history, its event
  frames and the answers it accepts. A host that generates its API types can
  assert they extend these.
- What the hooks build on, for a host that reads the same routes itself: the
  feed's path (`sessionEventsPath`), the SWR key's prefix
  (`QUERY_KEY_PREFIX`), how often lists are read again (`SESSIONS_REFRESH_MS`,
  `pullRequestsRefreshMs`), the patches a listing takes
  (`patchSessionNames`, `patchPullRequestStates`, `reachedByFeed`), which
  frames change a session's subagents (`changesSubagents`), whether a cached
  copy is still current (`cachedCopyCurrent`), when the session was last read
  (`useLastReadAt`), and the part of a paste a message names it by
  (`pasteRefs`).

### The transcript

- The reducers, which are pure functions: `initialTranscript` seeds a
  `TranscriptState` from a fetched session, `applyStreamEvent` applies one
  event frame to it, and `historyToMessages` maps replayed history alone.
  Beside them, what a transcript holds (`pendingMessages`,
  `pendingApprovals`, `turnRunning`, `bashRunning`, `reviewingCount`,
  `liveSessionStatus`), where its feed resumes (`resumeCursor`), a subagent's
  share of it (`subagentFrame`, `subagentSessionDetail`), and the edits the
  reader's own sends make to it (`appendOwnMessage`, `appendSteeredMessage`,
  `dropMessage`, `resolveApprovalEverywhere`).
- `usePwCodeTranscript`, the React state those reduce into, with sending,
  steering a running turn, and taking back a message the model has not been
  handed yet, queued behind the turn or steered into it (`canRemoveQueued`,
  `removeQueued`), or every one the machine still holds at once, each with
  its pastes and images, and the first refusal, since one the model read
  meanwhile stays sent (`takeBackPending`, each a `PwCodeTakenBack`).
  A message this window sent comes back too when its turn fails or stops
  before the model reads it, which leaves it out of the conversation:
  `handedBack` counts what is waiting to come back, and `takeBackPending`
  returns it first. One its turn failed on stays drawn where it was sent,
  as the machine records it; one a stop gave back leaves the transcript.
  Another window's message a stop gave back leaves the transcript too, as
  the machine keeps nothing of it, but only its own window gets it back.
  The `typed` option of its `sendMessage` keeps what was typed when a command
  resolved it to other text, so it comes back as typed. Its `streamingStore`
  holds the reply being written as of the last frame, for
  `@parallelworks/ui`'s `SessionView` (from 0.160.0). With `replyApart`, a
  frame that only adds to what the reply says reaches the store alone, a
  frame that changes nothing drawn, such as a subagent's in the main
  conversation, changes nothing, and `transcript` changes only with the rest
  of the turn: a call, an approval, a note placed, its end. A host that draws
  the reply from the store then draws nothing else for each of those frames.
- `approvalToPart` and `approvalAnswerBody`, between a session's approval
  requests and the answer it accepts.
- Where a session's images load from: by ref (`sessionImageUrl`,
  `isSessionImageUrl`), and for a GitHub attachment in a pull request the
  session opened, through its machine first (`markdownImageSources`,
  `githubAttachmentAsset`, `sessionGitHubImageUrl`), and the link it becomes
  once none of those loads (`markdownImageLink`).

### An open session

- `usePwCodeConversation`, the session's conversation: its live transcript,
  sends routed to its machine and taking them back while they wait, one at a
  time or all at once (`takeBackPending`, which takes nothing while another
  runs), approvals, the notice above the composer, and its subagents.
- `usePwCodeComposer`, what the composer can do and how the session stands
  for it: typed text goes out as a message, a direction to the running turn,
  a command or a `!` shell run, and the composer locks while the machine is
  unreachable, the session is live elsewhere, or it waits on an approval.
  Sending a message restores an archived session. Its `recall` takes back
  what waits into the composer, as ↑ or
  Edit under the queue does on the web: `available` says whether anything
  can come back, and `take` resolves to each message's text and pastes, in
  the order they would have reached the model (to none while another `take`
  runs), having put their images back
  through the `images` option's `restore`. A message still drawn where it was
  sent, as a failed turn leaves it, is marked `shown`, and its images wait
  for `placed`, which the composer calls with the messages it put in its box
  (from `@parallelworks/ui` 0.148.0): it may let that message go for what was
  typed meanwhile. A host drawing its own composer calls `placed` too. It has
  the shape of the `recall`
  that `@parallelworks/ui/ai`'s composer takes from 0.139.0. A host drawing
  its own composer takes back as that composer does with
  `usePwCodeTakeBack(recall, box)`, which returns `@parallelworks/ui`'s
  `createTakeBack` for the composer's life, reading the latest `recall` and
  box (a `TakeBackBox`, whose `holds` and `put` read the box as it is once a
  take answers) as each take starts: its `handleKey` takes back on ↑ in an
  empty box, and its `take` is the take-back the rest of this section names.
  It stops a turn with `stopTurn(composer, take)`, as that composer's stop
  does: while anything can come back, the take-back runs first, then the turn
  stops, even when the take-back threw, which `stopTurn` resolves to. Its
  `handedBack` grows as a turn gives back a message the model never read, and
  `usePwCodeTakeHandedBack(take, composer, { shown, holdsImages })` takes it
  into the composer then, as the terminal puts it back in its box; `take` is
  `usePwCodeTakeBack`'s, or on the web `recall` on the session view's handle.
  While `handedBackShown` says something waiting is still drawn where it was
  sent, as a failed turn leaves it, the hook takes back only into an empty
  composer (`take({ ifEmpty: true })`), and calls `dropShownHandedBack` when
  nothing came back: it stays in the transcript and its history, as the
  terminal refills only an empty line, and what a stop gave back then comes
  back as `handedBack` drops. `holdsImages` lets it go at once while the host
  holds images its box's `holds` cannot see, and nothing comes back while
  `shown` is false, such as while another conversation is in view.
  `recall`'s `take` marks such a message `shown`, so a composer typed into
  while it comes back lets it go too.
  With `startAgain` (a `PwCodeStartAgain`), stopping a new session before the
  model reads its first message shows the start screen again instead: when
  this window started the session and asked for the stop, nothing else shows
  in it, its permission mode and folders are those it was started with, and
  `drafting` says its composer holds nothing. `handedBack` then
  stays 0. The session is deleted once a fresh read of it shows the machine
  has nothing in it either, such as a message another window sent. It stays
  listed otherwise, and on a machine whose pw does not list the messages
  waiting in a session. A session started from a chat takes its message back
  into its own composer. Its command
  outputs (`useCommandOutputs`) and sent prompts (`promptHistory`, per
  person) go with it.
- `usePwCodeSessionScreen`, the screen around those two: the banner while
  nothing new can reach the transcript (`sessionBanner`, whose `tone` is
  `danger` for a machine that does not answer and `info` for a session live
  elsewhere), the activity line (`sessionActivity`), whether the turn waits
  at its account's usage limit as that line says, which it doesn't while the
  feed reconnects (`waitingAtLimit`, for the Claude Code account panel), the
  goal (`goalLabel`, whose dot, a `PwCodeGoalMark`, has the `info` tone,
  unlit while paused and pulsing while a check runs), what shows when the
  transcript never loaded (`loadErrorMessage`), the command menu and the
  settings row. A host that offers the `rename` panel passes `renamePrompt`, so
  the menu doesn't say that a bare `/rename` generates a name.
  The goal itself is read, edited, paused, resumed and cleared from a panel
  over `useSessionGoal` (a `PwCodeSessionGoal`), which also gives the panel's
  `view` and `note`, the run's `state`, `lastCheck` and `pausedNote`, which
  of pause and resume to offer (`toggle`), when nothing can be asked
  (`busy`), and the draft of a rewritten condition (`draft`, `setDraft`,
  `startEdit`, `empty`, `unchanged`, `canSave`, `saving`, `save`). Its
  working time runs with `useGoalElapsed` and is rounded by `goalElapsed`;
  `goalFacts` says what follows the state.
  Its parts: how stale the transcript is (`useStaleFor`), the draft's key
  (`sessionDraftKey`), the model it runs (`sessionModel`), the settings' options
  (`sessionSettingsOptions`), what the machine allows
  of Claude Code (`claudeOnMachine`), and the account a Claude model runs as
  (`claudeAccountChip`).
  The task list pinned above the composer (`useTodoPanel`, a
  `PwCodeTodoPanel`) gives its title, how far along it is (`progress`), the
  running task a folded panel names (`running`), up to six rows from the one
  before the running task, each with its status in words (`rows`), and the
  control that shows the rest or fewer again (`more`).
- Images and pastes sent with a message. `useComposerImages` holds the images
  until there is a session to save them with, through the host's encoder,
  which throws `PwCodeImageTooLarge` for one it cannot fit; `fitImageWith`
  works out the sizes an image is written at to fit `IMAGE_MAX_BYTES` and
  `IMAGE_MAX_SIDE`, `IMAGE_TYPES` are the types a session takes, and
  `nextImageSeq` numbers an image's placeholder. Each image is saved under its
  number, so every composer on one session's screen passes `useComposerImages`
  the same `numbering` counter, and none gives a number another's unsent image
  holds. `useComposerImages`'
  `restore` puts back the images of a message taken back, already saved with
  the session, and `withoutAppendedImages` takes the placeholders its send
  appended out of that message's text. `useComposerPastes` says where a
  session's long pastes are saved and past what size, set by its model until
  it is live, `usePasteCards` turns
  each one past it into a card that goes as its placeholder, and
  `pasteCardText` words a card.
- A recap written while the reader is away (`useAwayRecap`), as piko
  writes one while its terminal is out of focus.
- Subagents: one subagent's conversation in place of the main one
  (`usePwCodeSubagent`), with what its screen shows: whether it is still
  loading or never loaded (`loading`, and `failed` from its `subagent`
  read's `error`), whether messages show their author (`showAuthor`), its
  activity line (`activity`), where a queued message goes
  (`queueDelivery`), taking one back (`canRemoveQueued`, `removeQueued`) or
  all of them into the composer (`recall` and `handedBack`, as the main
  composer's), its
  composer's draft key (`draftKey`), the `id` its `promptHistory` takes
  (`historyId`), and the model it runs on (`model`) and
  that model's name (`modelLabel`, from the `modelNames` option, the session
  state's). Its `images` option, which `useComposerImages` returns for the
  subagent's own composer, sends images with what is typed, as the main
  composer's does. Its `streamingStore` and `replyApart` option draw its
  reply apart, as `usePwCodeTranscript`'s do. Beside it, the switcher that
  lists them
  (`usePwCodeAgentSwitcher`, `switcherAgent`, `usePwCodeAgentLine`,
  `useAgentTypeLabel`), taking one that is not running off the list, which
  shows the main conversation again when it was the one in view and the
  screen that asked is still open (`useDismissSubagent`), the mark each
  agent shows for its state (`agentMark`), and the tone of its state's word
  (`stateTone`, a `PwCodeStateTone` the host maps to its colors) and whether
  that word shows beside the mark (`flagged`), the main conversation's
  included.
- Where typed text goes (`slashAction`, `shellCommand`), the commands a
  session offers (`paletteOptions`), read from the structural
  `PwCodePalette`, whether a direction that got no answer may have landed
  (`steerMayHaveLanded`), and which running tool calls carry the offer to
  move a turn's commands to the background (`offersBackground`,
  `BACKGROUND_TOOL`).
- For inline `/model`, `/effort`, `/allocation` and `/skills` arguments, call
  `completeCommand(draft, { commands, picker, settings, allocations, skills })`
  with the caret at the end. Pass the screen's `commands`, `useModelPicker`,
  `useSessionSettings`, `useModelAllocations` and the skills API's
  `useSessionSkills` results as available. Only a local host that can change
  standing grants sets `skills.allowTrust` to offer `trust` and `untrust`.
  `undefined` leaves the palette alone. Otherwise show `matches` (including
  `current` and `description`) and `loading`; call `picker.opened()` when
  `command` is `model`. Pass `accept('Tab' | 'Enter', movedTo)` a match's
  `name` only after navigation. Replace the draft with its `text` for `fill`
  (including a skill verb awaiting a name), send it for `submit`, or do
  nothing for `undefined`. Reset navigation on edits; Escape hides choices
  until the draft changes.
- What a session's header offers: picking the session up in a terminal
  (`terminalHandoffPanel`, `handoffCommandParts`), the line a turn shows while
  it waits for a usage limit (`useUsageLimitWait`), the worktree the session
  works in, read again when it moves (`useFollowedWorktree`), and how sessions
  get listed (`howSessionsAppear`).
- A session's working directories: how one is written on its machine
  (`workingDirectoryText`, `PwCodeWorkingDirectoryText`), the path helpers
  that cut a long path to fit (`pathSegments`, `shortestPath`, `cutToFit`,
  `cutSpacing`, `lastSegmentAt`), where a directory is saved
  (`isSavedDirectory`, `directoryScopes`), what an approval allowed in one
  (`allowedAccess`), the added and allowed ones as they are listed
  (`sessionDirectories`, `PwCodeSessionDirectories`,
  `PwCodeAddedDirectoryRow`, `PwCodeAllowedDirectoryRow`), and closing one
  added for the session only (`useRemoveSessionDirectory`).
- The choice to keep or remove a session's worktree when the session is
  deleted (`useWorktreeChoice`), and what removing it would delete
  (`worktreeWork`).
- The short label of a pull or merge request link (`pullRequestLabel`,
  `pastedPullRequestLabel`, `pullRequestShortLabel`, `pullRequestKind`), and
  how a session's pull requests are listed: their order
  (`orderPullRequests`), the tone each state shows in (`pullRequestTone`),
  which fold into a count and how the counts read
  (`foldPullRequests`, `pullRequestGroupState`, `pullRequestWords`), with
  the merged and closed ones folding even when they fit once a row has
  `FOLD_DONE_PULL_REQUESTS_FROM` of them (`donePullRequestsToFold`), and the
  row of directories and pull requests under a session's title
  (`sessionContextRow`), whose states the API's `useSessionPullRequestStates`
  reads for the links the session lists.

### The session list

- What a list of sessions and machines means, as pure functions over the
  structural `PwCodeSession` and `PwCodeMachine`: which row is which session
  (`sessionKey`, `isSession`), which sessions wait on the reader and in what
  order they show (`triageSessions`, `newestFirst`, `needsYou`,
  `isActiveSession`, `isMidTurn`), the tone a row takes (`sessionVariant`),
  whether a machine can be reached or can start a session (`isMachineDown`,
  `isConnected`, `canStartHere`), computers apart from resources
  (`isComputer`, `splitMachines`), the folders a machine's sessions suggest
  (`recentDirectories`), and the command that picks a session up in a
  terminal (`terminalHandoff`).
- `useSessionList`, the list in sections: the pinned sessions, each of the
  reader's groups, then the rest by whether they wait on the reader, are live,
  rest or are archived (`sessionSections`, the one that waits on the reader
  with a `tone`), with folding, dropping a session on a section (`canDrag`,
  `dropSession`), naming a group without the spaces around its name and the
  words of the prompts for it (`renameGroup`, `groupNameWords`,
  `groupDeleteWords`), the menus and keys of a row, a group and the list, and
  the error to show in the list's place while no listing has loaded
  (`loadError`). Beside it, what a search lists (`searchedSessions`), what it
  finds a session by (`sessionSearchText`) and how well
  (`sessionSearchScore`, over the host's own fuzzy scorer, a
  `PwCodeSearchScorer` such as cmdk's `defaultFilter`), the state a result
  shows (`sessionSearchStatus`), each row's mark and second line
  (`sessionMark`, `sessionRowState`), what a session's mark on a collapsed
  list is called (`sessionRailLabel`), and the rows of a machine the listing
  lost, kept so they can say why (`useRetainedSessions`).
- `useSessionActions`, what can be done to a session from the list and the
  flows behind each: renaming, pinning, grouping, forking, leaving its
  worktree, stopping, archiving, restoring and deleting, asking the reader
  first where it should. Its `rename` carries the words of the prompt for the
  name, and `nameToSave` is the name a prompt saves, or none. Pass
  `renamePanel` while the `rename` panel is open, and the same prompt asks for
  that session's name.
- `useSessionPeek`, a look at where a session stands from its row, without
  leaving the one that is open: its title, state, machine and branch at once,
  and its last prompt and reply, or the command or question it waits on
  (`sessionPeekView`), and the conversation as the session's page draws it
  (`messages`). The host says what the pointer and the keys do
  (`point`, `leave`, `approach`, `hold`, `press`, `toggle`, `focus`, `blur`,
  `close`) and draws what it shows; the hook decides when the session is read,
  and when the peek opens, moves and closes. A host tells `point` when the
  pointer is on its way to the open peek, so the rows it crosses don't take the
  peek away, and calls `approach` for each move toward it, so a slow one
  arrives. It says a peek the reader `asked` for to a screen reader. Pass `toggle` to
  `useSessionList` as `peek`, and a row's menu and Space offer it. Opening the
  session takes over what the peek read (`usePointedSession`) while the
  session's row says that still holds.
- The reader's groups (`useSessionGroups`), and the sessions in each
  (`listGroups`, `inFlightFirst`, `groupOf`).

### Starting a session

- Hooks a host draws its own start screen over: where it starts
  (`useStartLocation`, `startMachines`, `machineMenu`, and the chip naming
  the machine, `machineChip`, whose `dot` has the `success` tone once one is
  chosen, and which says the machines are still being found while
  `finding`, and which machine a start waits for while `pending`, with
  `heldCard` saying where a prompt held for it goes, and `startAwayNotice`
  why none can be sent while it is down), the permission mode it
  starts in and the machine's bounds on its picker (`useStartPermissionMode`,
  a `PwCodeStartPermission`, `startingMode`), its model, allocation and
  Claude Code account (`useStartModel`), the group it starts in, of the
  reader's groups, or none on a machine whose pw predates groups, which its
  `blocked` says (`useStartGroup`, a `PwCodeStartGroup`), and the start itself
  with its first prompt and images, or a `/goal` or `/plan` typed first
  (`useStartSession`, whose `blocked` says why a start was not tried). The host
  passes in its saved preferences and groups, and opens the session once it
  starts. `startControls`
  (`PwCodeStartControls`) says which controls are locked while it starts or
  until a machine is chosen, and whether the model picker reads the
  machine's Claude models ahead (`canStart`).
- A start whose machine goes away stays on it rather than move to another.
  Until that machine answers, `useStartLocation` gives it as `pending` with no
  `machine`, and as `shown` the way it last answered: draw the start's folders,
  model and mode from `shown`, and start only on `machine`. Pass `holdsFor` to
  `useStartSession` as `pending`, call `useStartStays` with whether an image is
  attached, and give `useComposerImages` `uploadAheadWaits` while `pending` is
  set, so images already on the machine stay there and only the rest go up once
  it is back. A host that keeps a start while its screen is closed keeps
  `place` (`PwCodeStartPlace`) and hands it back as the hook's `draft`.
- A start opens on the folders the last one on its machine started in, the
  added ones included, until others are chosen: pass
  `useStartFoldersPreference` to `useStartLocation` as `folders`, and its
  `remember` to `useStartSession` as `rememberFolders`, which keeps them once a
  session starts.
- Opening on an earlier start, once `usePwCodeComposer`'s `startAgain` shows
  the start screen again: the API's `useStartDraft` returns what the session
  was started with (`PwCodeStartDraft`), for as long as the screen is open.
  Pass it to `useStartLocation`, `useStartPermissionMode`, `useStartGroup` and
  `useStartSession`, whose `heldFailed` then says the composer has a prompt to
  take back, as it does for a held one whose start failed. The host adds the
  draft's `images` to its composer again once, as it takes that prompt back,
  each under the number its placeholder names. The model, effort and account come back from the reader's
  saved preferences.
- Choosing that directory: a machine's directories as it lists them
  (`listDirectories` and `useDirectories` on the API), and the rows a path
  field offers under what is typed, the directory it names, the recent ones
  and the directories inside it (the API's `usePathCompletion`, over
  `pathCompletions`), with the helpers that read typed text as a path
  (`splitTypedPath`, `typedDirectory`, `joinDirectory`, `parentDirectory`,
  `isPathText`, `listedText`), and the refusal of a path that is no
  directory the machine can list (`isUnlistedDirectory`).
  `usePathCompletion` also returns each row as shown (`PwCodePathRow`:
  whether choosing it lists its folders, and the line beside its name), the
  rows in their headed sections (`sections`, from `pathSections`), the line
  under them (`note`, from `pathNote`, which words a failed listing with the
  host's `describeError`), whether to offer browsing, on a machine that lists
  its folders (`canBrowse`), and where browsing opens (`browseFrom`, from
  `browseStart`). `pickedOnClose` is the directory a field closed with an
  edited path picks, and `directoryChip` words the chip naming the directory.
- Checking what was chosen, before the start and again once it is refused
  (the API's `useStartDirectories`): `problems` names each directory the
  machine cannot list (`PwCodeDirectoryProblem`), and `error` is that of the
  `start` given in, from `useStartSession`, unless the problems said it.
  A host shows both, and still lets the reader start, since the directory may
  exist by then.
- Browsing for it: a folder tree of the machine, where it opens, its title
  and the way up (the API's `useDirectoryTree`), and the folders it shows,
  hidden ones only when asked for (`visibleFolders`).
- The screen around the composer (`useStartScreen`, `PwCodeStartScreen`):
  whether the listing is still loading or never loaded (`loading`,
  `failed`), whether the composer shows or the host says no machine can
  start a session (`showComposer`), whether nothing is listed, so the host
  explains how sessions appear (`explainEmpty`), and answering a listed
  session's question (`answer`).
- What a start screen offers besides: the sessions to pick back up
  (`startShortlist`, `waitingSince`) with the mark a live one shows
  (`shortlistMark`) and the questions they wait on (`waitingQuestions`); the
  session or chat its address asks for (`startSearch`, `useSessionLink`)
  with the card shown while a linked session is looked for
  (`sessionLinkNotice`, whose `tone` is `warning` once it is missing); the
  composer's commands (`startCommands`) and draft key
  (`newSessionDraftKey`); and a chat handed to a new session, read with the
  API's `useChatHandoff`: the composer's `placeholder`, the `notice` above it
  naming the chat or why it did not load (whose `tone` is then `warning`),
  and its first prompt
  (`chatHandoffStart`, `chatHandoffPrompt`).
- The panel a page shows, one at a time, and the panel a bare command typed
  in the composer opens in place of being sent (`usePanelHost`): the model
  picker for `/model`, the Claude Code accounts for `/claude-code`, a
  session's changes for `/diff`, and the prompt for its name for `/rename`.
  Each page says which panels it offers, and how each renders is the host's to
  decide. A page that starts a session passes `{ starting: true }`, so
  `/status`, `/usage` and `/cost` open the accounts, whose usage needs no
  session.
- The models a session can run (`isClaudeModel`, `runsClaude`,
  `runsAntigravity`, `canRunModel`, `modelLabel`), and the model picker: the
  platform's models by provider and the machine's Claude and Antigravity ones
  (`useModelPicker`, `modelGroups`, `platformModelStatus`, `providerIssueOf`,
  `useModelCatalog`). For `/model` alone, `picker.completeCommand(draft)`
  gives the same `matches`, `loading` and `submitTyped` (Enter sends the
  draft unless the reader moved to a match). Pass `toolsDisabled` for
  chat-only sessions so their suggestions can include models that don't
  support tools. For a host with no chat of its own to take them from,
  `usePlatformDefaults` gives the platform model and allocation a chat would
  select.
- The allocations a model bills (`useModelAllocations`, `billsAllocation`),
  and the rules behind them (`aiAllocations`, `allocationsForType`,
  `allocationProblem`, `allocationChoice`, `allocationUsage`).

### Claude Code accounts

- A machine's accounts as a panel lists them, leaving a signed-out `default`,
  the machine's own login, out unless it is the selected account, with
  adding, signing in, removing and choosing one (`useClaudeAccountPanel`,
  given the `machineName` its words name the machine by). It words each view
  in the reader's language: its title and description, why Claude Code can't
  run on the machine, where signing in happens, the question a removal asks,
  and the line under each account's name, its email or how to sign it in on
  the machine (`detail`, a `ClaudeAccountDetail`). It also says which of the
  list's controls show and the row the list starts on, and
  `useClaudeAccountStartRow` moves the host's highlight there, and back
  whenever the selected or first enabled row changes, such as when the
  accounts' sign-in states arrive. Its setter must keep its identity, as a
  `useState` setter does: a new one moves the highlight back too.
  Given `waitingAtLimit`, the session screen's, it asks for another account
  to continue on (`handoff`) and offers to take the other sessions on the
  account it leaves along (`others`, `moveOthers`, `setMoveOthers`), under
  the label `moveOthersLabel`, null when the option doesn't show.
  `onMovedOthers` is handed the words that say how many moved.
- The sign-in itself, run in the host's terminal (`useClaudeSignIn`, also
  given `machineName`), with the sign-in page to offer opening, what to do,
  a note when earlier output was dropped, the label that leaves it, and,
  once signed in, the host's `onUse` to offer (`use`).
  `canOpenSignInLink` says whether a link in its output may be opened: web
  addresses only, never a script or a local file.
- The steps of a removal and of naming a new account
  (`useClaudeAccountRemoval`, `useClaudeAccountName`, `claudeAccountName`),
  an account's usage limits (`useClaudeAccountUsage`), and the refusal that
  asks for a sign-in first (`claudeSignInRequired`).

### Antigravity accounts

- The hooks above also serve the Google accounts a machine keeps for its
  Antigravity CLI. Pass them `api.antigravityAccounts`, whose calls have the
  same names, and `cli: 'antigravity'`, which words the panel and the sign-in
  for it. `antigravityOnMachine` says whether a machine lists its accounts and
  what can be done with them from here.
- `useAiAccountsPanel` lists them after the reader's connections and the
  machine's Claude Code accounts, given `antigravity`: what
  `antigravityOnMachine` returned, and the session's or start's
  `antigravityAccount` setting. `clis` groups the machine's accounts, and
  `step` is the CLI whose sign-in, naming or removal shows in place of the
  list. `useAntigravityAccountLimits` gives an account's limits, each with the
  `models` it covers, and `useAiAccountChip` the one the model in use draws on.

### Preferences

Each choice a client keeps for the reader, under the key and fallback every
client uses (`startModePreference`, `startEffortPreference`,
`startMachinePreference`, `startFoldersPreference`, `startAccountPreference`,
`startAntigravityAccountPreference`, `lastModelPreference`,
`chatModelPreference`, `foldedGroupsPreference`, `sessionGroupsPreference`,
`showHiddenPreference`), and the rules for keeping it
(`useStartModePreference`, `useStartEffortPreference`,
`useStartMachinePreference`, `useStartFoldersPreference`,
`useStartAccountPreference`, `useLastModelPreference`). Each rule takes the
preference as a `[value, set]` pair, from `usePreference` or the host's own
store.
`useStartDefaultsFromSession` takes the start mode, effort and account
preferences and returns the callbacks for `useSessionSettings` that make a
pick in an open session where new sessions start.

### Words

- The messages a session is shown in, in English, Spanish, Japanese, Korean
  and Chinese (`loadPwCodeMessages`, `pwCodeLocales`, `isPwCodeLocale`), and
  the words built from them: a session's label and status (`sessionLabel`,
  `sessionStateText`, `sessionStatusText`), why a machine can't be reached
  (`machineHint`), what the composer says while it is locked
  (`composerState`), and the transcript's own lines (`useTranscriptWords`,
  `useGoalNotice`, `useCompactionNotice`, `useRecapNotice`, `useResumeTime`,
  `turnDuration`, `useToolStrings`).
- Every word of `@parallelworks/ui/ai`'s chat a session's screens show, by
  `ChatStrings` section (`usePwCodeChatStrings`), for a host to pass as its
  chat config's `strings`.
- For a host that draws a session's screens with its own components:
  `@parallelworks/ui`'s own words those screens show, such as Copy, Close
  and Show less, worded as the web words them, to give `UIStringsProvider`
  (`usePwCodeUIStrings`), and the words of the controls such a host draws
  itself, such as a reply's Select text, markdown's "Image not available"
  and the composer's Attach image, by where they show
  (`usePwCodeHostStrings`).
- How long ago something happened, as "5m", for labels passed as strings
  (`useCompactAgo`). It reads the `agents` messages and re-reads every 30
  seconds on the ui package's clock, unless it is passed `false` while
  nothing shows it.

## Messages

The messages are use-intl catalogs, keyed by namespace (`agents`,
`agentTranscript`). Load them for the reader's language and merge them into the
host's own, wherever its `IntlProvider` takes messages:

```tsx
import { loadPwCodeMessages, pwCodeLocales } from '@parallelworks/piko'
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
`@parallelworks/piko/locales/<lang>/<namespace>.json`.

The functions that word a session take a translator over the `agents`
namespace. `usePwCodeTranslations('agents')` gives one typed from these
catalogs, whatever the host declares to use-intl; outside React, use-intl's
`createTranslator` makes one:

```ts
import { createTranslator } from 'use-intl'
import { loadPwCodeMessages, sessionStatusText } from '@parallelworks/piko'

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
import { createPwCodeApi } from '@parallelworks/piko'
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
revalidates the other. The legacy `usePwCodeEnabled` hook instead keys its read
by the path alone (`'/api/previews'`), as a host reading previews with plain
SWR does. `useSessionDetail` gives up a read still on its way once it no longer
shows that session, so the connection goes to the one the reader moved on to.

Its other options:

- `hidden`, when given, says the app is out of sight, where animation frames
  do not run. There a reply streaming into a session is applied about once a
  second, and every other feed frame as it arrives.
- `whenShown` calls the function it is given each time the app comes back
  into sight, until the call it returns, so what streamed while the app was
  hidden is drawn at once.
- `onPreferenceError` hears a preference that failed to save; it shows its
  saved value again.
- `previewsByRef` reads a transcript with each image's preview left to its
  ref, to be loaded when it is drawn. Set it only where the host loads an
  image from its URL on the platform's API signed in as the API client is, as
  a browser on the platform's origin does.
- `transcriptEndFirst` reads a session's transcript end first and draws the
  end of the conversation while the rest arrives, which over a slow
  connection is most of the wait. Set it only where the client's `fetch` hands
  over a response's body as it arrives (`response.body`), as a browser's does
  and React Native's own does not. Until the whole transcript is there the
  composer is disabled and nothing that waits on the reader is drawn.
- `subagentEndFirst` reads a subagent's transcript from its end, and while the
  subagent runs reads only what is recent again. Set it only where the host
  gives its transcript view the `earlier` that `usePwCodeSubagent` returns, as
  it does the main conversation's: that reads what came before the end as the
  reader scrolls up or finds. Its composer then takes `typed` for its history
  and `imageSeq` for its image numbers. A machine that predates it still sends
  the subagent whole.
- `transcriptsKept` is how many sessions keep their transcript once read, those
  opened most recently: 10 unless given. A session shown, or whose feed is
  open, keeps it too. Any other is forgotten, with the history read above its
  end and its subagents' transcripts, and is read again when it is next
  opened, as the first time; the listing and everything else read of it
  stay. A transcript is the largest thing read, and a reader who clicks
  through sessions would otherwise hold every one they opened.
- `sessions` is a listing `createPwCodeSessions` built over the same client,
  which the API reads instead of building its own.

A host that shows the listing or the waiting count on every page can build
them alone, so those pages load none of the rest of the API. Handed to
`createPwCodeApi` as `sessions`, the two hold one socket and one poll between
them:

```ts
import { createPwCodeApi, createPwCodeSessions } from '@parallelworks/piko'

// Read on every page. It takes `openSocket` and `hidden` as the API does.
export const pwCodeSessions = createPwCodeSessions(client, { openSocket })

// Loaded with the pages that show a session.
export const pwCode = createPwCodeApi(client, {
  openSocket,
  sessions: pwCodeSessions,
})
```

A panel's calls are built from the API in the module that draws the panel, so
only a page that opens it loads them. Build each once, at module level, and
hand it to the panel's hook:

```ts
import { createPwCodeHooksApi, useHooksPanel } from '@parallelworks/piko'

// Loaded with the hooks panel.
const hooksApi = createPwCodeHooksApi(pwCode)

// In the panel's component.
const panel = useHooksPanel(hooksApi, { machine, sessionId, open })
```

The package carries the types of the routes it calls (`PwCodePaths`), generated
from the platform's OpenAPI spec. A client whose own API types lack one of
those routes, or type one differently, is refused at compile time, naming the
routes it lacks; regenerate the host's types from a newer spec.

On current ACTIVATE platforms, signed-in users can open piko without a
feature preview. Offer it directly and handle errors from the piko API as
usual. Older platforms may require the `agents` preview and return 404 without
it.

`PW_CODE_PREVIEW`, `pwCodeEnabled(previews)` and `pwCode.usePwCodeEnabled()`
remain for hosts targeting platforms from before general availability. They
check only whether the legacy preview is enabled; the hook returns `undefined`
until the preview list loads. Do not use these APIs to decide whether to show
piko on current platforms: availability no longer depends on whether an
`agents` entry is present.

## An open session

```tsx
import {
  isSession,
  sessionSettingsOptions,
  useGoalNotice,
  usePwCodeComposer,
  usePwCodeConversation,
  usePwCodeSessionScreen,
  useStaleFor,
} from '@parallelworks/piko'
import { pwCode } from './pwCode'

function useOpenSession(machine: string, sessionId: string, host: Host) {
  const sessions = pwCode.useSessions()
  const listed = sessions.data?.sessions?.find(s =>
    isSession(s, machine, sessionId)
  )
  const read = pwCode.useSessionDetail(machine, sessionId, listed)
  const machineRead = pwCode.useMachine(machine)
  const conversation = usePwCodeConversation({
    api: pwCode,
    machine,
    sessionId,
    sessions,
    detail: read,
    describeError: host.describeError,
    notify: host.toast,
    onCleared: id => host.openSession(machine, id),
    onMoved: copy => host.openSession(copy.machineId, copy.id),
    // Without it, a goal's progress takes no line in the transcript.
    goalNotice: useGoalNotice(),
  })
  // Resumed from the cursor once this visit has read the session itself: a
  // copy cached by an earlier visit trails the feed.
  const feed = pwCode.useSessionEvents(
    machine,
    sessionId,
    read.fresh ? conversation.cursor : undefined,
    conversation.onEvent
  )
  // Given the machine, its clock runs only while the machine doesn't answer, when the screen shows it.
  const staleFor = useStaleFor(read.data, feed.connected, {
    machine: machineRead.machine,
  })
  const composer = usePwCodeComposer({
    api: pwCode,
    machine,
    sessionId,
    conversation,
    machineInfo: machineRead.machine,
    feed,
    staleFor,
    notify: host.toast,
    onCleared: id => host.openSession(machine, id),
    onArchived: host.showList,
  })
  const settings = pwCode.useSessionSettings({
    ...sessionSettingsOptions(machine, conversation, composer),
    onPatched: () => void read.mutate(),
    onError: conversation.showError,
  })
  const screen = usePwCodeSessionScreen({
    conversation,
    composer,
    read,
    machine: machineRead,
    staleFor,
    settings,
    images: [],
    describeError: host.describeError,
  })
  return { conversation, composer, settings, screen }
}
```

Call it from a component mounted once per session, keyed by machine and
session as the web's session page is. Its reads and its transcript keep what
they learned of the session they first showed, so a screen that moves to
another session in place shows that session's copy cached by an earlier
visit, if it is one of those `transcriptsKept` keeps, resumes its feed from
that copy, and carries over messages still on their way to the old one.

`preloadSessionDetail(machine, id)` starts reading a session's transcript as
the reader opens it, such as when the host's router matches the session's
page, before that page has loaded: the `useSessionDetail` that shows the
session next takes the read over rather than reading it again. It reads
nothing for a session already shown, and gives up a read it started for
another session that nothing took. Call it only for a session being opened,
not for one a link is only pointed at: `useSessionPeek` reads that one, one at
a time and only once the pointer stays on its row, and
`preloadSessionDetail` takes that read over.

`preloadSubagentDetail(machine, id, subId)` does the same for a session opened
on one of its subagents, such as by a link that names it: it starts the
session's read and the subagent's, for `useSubagentDetail` to take over, and
reads the subagent again if its read is older than the session's, since the
session's feed resumes after the session's read. A host need not call
`preloadSessionDetail` as well, though doing so reads the session only once.
In a session already shown it reads
nothing and gives up a subagent read that nothing took, since the subagent's
view reads it once it follows the session's feed. A host that calls it passes
`conversation.subagentCursor` to `usePwCodeSubagent` as `subagentCursor`: the
subagent's view then reads it again if the read it takes is older than a frame
for that subagent the feed handed out before the view followed it. Without
`subagentCursor` such a frame is missing from its view until the next one
that has it read again.

`conversation.all` is what the transcript draws: its messages, the one
streaming, then those queued behind the turn. A host that passes
`replyApart` hands its view `conversation.streamingStore` for the reply, since
`streaming` and `all` then keep it as the last frame that changed more than
what it says. `composer.send` sends what was
typed, and `screen` says what goes around them. A host that wants only the
transcript runs `usePwCodeTranscript` over the same detail and feed, with its
own `send` and `steer`, `withdraw` and `withdrawDirection` to take back a
queued or a steered message by the `turnId` its `send` or the `id` its `steer`
resolved to, and an `onEffect` that does what a frame asks:
`refetch`, `cleared`, `state` or `notice`. `goalNotice`, `compactionNotice`,
`recapNotice` and `words` supply the transcript's own lines in the reader's
language, from `useGoalNotice()`, `useCompactionNotice()`, `useRecapNotice()`
and `useTranscriptWords()`; without them those lines are missing or in
English. `imageUrl` turns an
image's `ref` into the URL it loads from, as
`ref => sessionImageUrl(machine, sessionId, ref)` does; without it an image
opens only at its preview's size, and one read with `previewsByRef` does not
show.

On the web, `SessionView` from `@parallelworks/ui/ai` draws these messages. A
host with its own components renders `ChatMessage` and its parts itself.

## On React Native

The package runs on the Hermes that React Native 0.88 ships, once four
FormatJS polyfills have loaded. Load them before anything imports
`@parallelworks/ui` or `@parallelworks/piko`, in this order: each needs the
ones above it, and `@parallelworks/ui` builds formatters when it loads. The
last three carry the data of the five languages the messages come in. In an
Expo Router app, that is an entry file, named as `main` in the app's
`package.json`, that imports them and then `expo-router/entry`:

```js
import '@formatjs/intl-locale/polyfill.js'
import '@formatjs/intl-pluralrules/polyfill-force.js'
import '@formatjs/intl-pluralrules/locale-data/en.js'
import '@formatjs/intl-pluralrules/locale-data/es.js'
import '@formatjs/intl-pluralrules/locale-data/ja.js'
import '@formatjs/intl-pluralrules/locale-data/ko.js'
import '@formatjs/intl-pluralrules/locale-data/zh.js'
import '@formatjs/intl-numberformat/polyfill-force.js'
import '@formatjs/intl-numberformat/locale-data/en.js'
import '@formatjs/intl-numberformat/locale-data/es.js'
import '@formatjs/intl-numberformat/locale-data/ja.js'
import '@formatjs/intl-numberformat/locale-data/ko.js'
import '@formatjs/intl-numberformat/locale-data/zh.js'
import '@formatjs/intl-listformat/polyfill-force.js'
import '@formatjs/intl-listformat/locale-data/en.js'
import '@formatjs/intl-listformat/locale-data/es.js'
import '@formatjs/intl-listformat/locale-data/ja.js'
import '@formatjs/intl-listformat/locale-data/ko.js'
import '@formatjs/intl-listformat/locale-data/zh.js'
import 'expo-router/entry'
```

These versions were checked: `@formatjs/intl-locale` 5.4.3,
`@formatjs/intl-pluralrules` 7.0.4, `@formatjs/intl-numberformat` 10.0.4 and
`@formatjs/intl-listformat` 9.0.3. NumberFormat is forced because Hermes' own
ignores compact notation and unit display: a token count reads "12,345" for
"12.3K", and a reset "360 sec" for "6m".

Dates follow the device's own formatter by design, with no polyfill, so they
read as the phone writes them, which differs slightly from the web. On iOS,
English puts a narrow no-break space before AM and PM and "at" between the
date and the time ("Nov 14, 2026 at 3:30 PM" where the web writes "Nov 14,
2026, 3:30 PM"), Japanese puts the weekday before the time, and Japanese and
Chinese put a space beside the weekday. Android's formatter is not checked,
and can differ in other ways.

The package opens no socket, keeps nothing on the device, encodes no image
and navigates nowhere. The host supplies each:

- The event feed's socket, as `createPwCodeApi`'s `openSocket`. The platform
  takes its credential only from an `Authorization` header or its session
  cookie, never from a query parameter, so open it with the header React
  Native's `WebSocket` takes in its third argument:

  ```ts
  openSocket: async path =>
    new WebSocket(`wss://activate.example.com${path}`, undefined, {
      headers: { Authorization: `Bearer ${await accessToken()}` },
    }),
  ```

- Whether the app is out of sight, as `hidden` and `whenShown`, and whether
  the reader is away from a session, as `useAwayRecap`'s `presence` (`away`,
  and `watch`, which calls `leave` and `back` as that changes), all read from
  the app's state.
- Images: `useComposerImages`' `encode`, which writes a picked image as base64
  within `IMAGE_MAX_BYTES` and `IMAGE_MAX_SIDE` and throws
  `PwCodeImageTooLarge` for one it cannot fit (`fitImageWith` works out the
  sizes over the host's own `write`), and its `preview` and `release`. A
  transcript names a full-size image by its path on the platform's API
  (`sessionImageUrl`, and `markdownImageSources` for a GitHub attachment),
  which the host loads from the platform's address, signed in as its API
  client is.
- Preferences:
  `pwCode.usePreference(startModePreference.key, startModePreference.fallback)`
  keeps a choice in the reader's account, as every client does; a host that
  keeps them itself passes its own `[value, set]` pair to the rules, to
  `useSessionGroups`, and to `useSessionList` as `folded`, whose `set` takes
  an update function.
- Navigation, through callbacks: `useStartSession`'s `onStarted`,
  `useSessionActions`' `showStart` and `showSession`,
  `usePwCodeConversation`'s `onCleared` and `onMoved`, `usePwCodeComposer`'s
  `onCleared`, `onArchived` and `startAgain`, `useSessionLink`'s `open`, `useSessionList`'s
  `newSession`, `useModelPicker`'s `onAccounts`,
  `useClaudeAccountPanel`'s `onClose` and `useDismissSubagent`'s `showMain`.
  Of these, `useStartSession`'s `onStarted`, `useSessionActions`'
  `showStart` and `showSession`, `usePwCodeComposer`'s `onCleared`,
  `onArchived` and `startAgain` and `useDismissSubagent`'s `showMain` are not called once the
  screen that asked has closed, and `showStart` and `showSession` not once
  the reader has moved to another session or the start either, so an answer
  that comes late leaves the reader where they went.
- What the reader is told and asked: `describeError`, `notify`,
  `useClaudeAccountPanel`'s `onMovedOthers`, and
  `useSessionActions`' `confirm`; Claude Code's sign-in runs in the host's
  terminal, `useClaudeSignIn`'s `terminal`.

The package is checked on the Hermes React Native 0.88.1 ships for iOS, with
this setup: it loads before any polyfill does, and once they have loaded its
functions, hooks and messages print what they print on the web, but for the
date differences above.

## No DOM

The build imports `react`, `luxon`, `swr`, `use-intl`,
`@parallelworks/ui/ai/headless`, `@parallelworks/ui/headless` and
`@parallelworks/problem`, and its declarations `openapi-fetch` too, and nothing
else, so it loads where there is no DOM: a React Native bundle, a server, a
test. Nor does it use what Hermes lacks, such as `URL.canParse`,
`structuredClone` or `Intl.Segmenter`. It opens sockets only through the
host's `openSocket`. The reducers need no React at all.

The terminal and this package use the same emoji shortcodes in session names.
Run `go generate ./internal/tui` from the repository root to regenerate both tables.

## Versions

The wire types follow the piko daemon. Before 1.0 a minor release can
change them.

### Breaking changes since 0.3.0

- `createPwCodeApi` no longer returns the calls of the skills, MCP and
  permissions panels (`useSessionSkills`, `useSessionMcpServers`,
  `reconnectMcpServer`, `setMcpServerEnabled`, `useSessionPermissionRules`,
  `useSessionReviewDenials` and `approveReviewDenial`), so a page without
  those panels loads none of them. Build them from the API with
  `createPwCodeSkillsApi`, `createPwCodeMcpApi` and
  `createPwCodePermissionsApi`, and hand each to its panel's hook in place of
  the API.
- `useStartSession` takes `runSlashAction` and `useSessionMutations` from the
  API as well, reads piko's messages as the composer does, and returns
  `blocked`, why a start was not tried, such as a `/goal` sent with images,
  for the host to show where it shows `error`. A start that fails once its
  session exists deletes that session, rather than keeping it for a retry.
- `usePwCodeSubagent` takes `listed`, the subagent's switcher row
  (`switcherAgent`), and `usage`, its tokens as the session's feed last
  counted them, and no longer takes `name`: it names the subagent itself and
  returns it as `agent`.
- `useSessionList`'s `folded` setter is handed an update function,
  `(previous) => string[]`, in place of the new keys, so a store that has not
  loaded them yet applies it to them rather than to its fallback. A
  `[value, set]` pair from `useState` or `usePreference` takes it as it is.
- `useSessionList`'s `dropSession` leaves an archived session where it was,
  and its `renameGroup` saves the name without the spaces around it, and
  nothing for a blank one. The API's `useSessionPullRequestStates` takes the
  links a session lists and returns the states of only the pull and merge
  requests among them, leaving any other link out.
- `useClaudeAccountPanel` and `useClaudeSignIn` require a `machineName`
  option, the machine's name as the reader knows it, which their words name
  the machine by.
- `usePwCodeComposer`'s `images` option requires `restore` beside `take`
  and `taking`, to put back the images of a message taken back.
  `useComposerImages` returns it, so a host passing what that returns
  changes nothing; one passing its own `{ take, taking }` adds it.
- Peer dependencies: `@parallelworks/problem` (`>=0.6.1 <1`) is new, and
  `@parallelworks/ui` needs 0.148.0 or newer, up from 0.132.0, so its
  composer calls `recall.placed`. A host drawing its own composer calls
  `placed` too, or a failed message it takes back comes without its images.
- `@parallelworks/ui` 0.152.0 added the `createTakeBack` that
  `usePwCodeTakeBack` returns. The minimum is now 0.160.0 for
  `SessionView`'s `streamingStore`.
- The host's API types must include eight more routes, which
  `createPwCodeApi` now calls: `/api/allocations`, `/api/openai/v1/models`,
  `/api/previews`, `/api/user/preferences`,
  `/api/aichat/conversations/{id}`,
  `/api/code/machines/{machine}/directories`,
  `/api/code/machines/{machine}/sessions/{id}/direction/withdraw` and
  `/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/direction/withdraw`.
- `sessionSections`, `listGroups` and `inFlightFirst` take sessions with an
  `id`, and list live sessions newest begun first (`createdAt`) rather than
  newest updated, so a row holds still while its session works.
- `useCompactAgo` words its ages from the `agents` messages, not from
  `@parallelworks/ui`'s `time` strings, and counts days past a year ("400d",
  not "1y").
- `answerApproval` resolves to what was thrown when the request failed,
  rather than rejecting.
- `useSessionMutations`' `pinSession`, `groupSession` and `restoreSession`
  show the change in the list before the machine answers, and take it back if
  it refuses.
- The main conversation's author has `kind: 'agent'`, so it is drawn as an
  agent rather than a person.
- The approval messages in `agentTranscript` now read as ACTIVATE's AI chat
  words them. In English and Spanish: `transcript.denyWithFeedback` ("No, and
  tell the assistant why"), `transcript.feedbackPlaceholder`,
  `transcript.feedbackLabel`, `transcript.allowedBy` ("{name} approved"),
  `transcript.deniedBy` ("{name} denied"), `transcript.allowedByReviewer`
  ("Auto-reviewer approved"), `transcript.deniedByReviewer`,
  `transcript.reviewTimedOut` ("Auto-review timed out") and
  `transcript.reviewFailed`. In Japanese, Korean and Chinese:
  `transcript.denyWithFeedback`, `transcript.feedbackPlaceholder`,
  `transcript.feedbackLabel`, `transcript.reviewTimedOut` and
  `transcript.reviewFailed`, and also `transcript.allowCall`,
  `transcript.denyCall`, `transcript.allowed`, `transcript.approvalLabel`,
  `transcript.approvalAllowed`, `transcript.approvalDenied` and
  `transcript.approvalWaitingOn` in Japanese, `transcript.allowCall`,
  `transcript.denyCall`, `transcript.approvalDenied` and
  `transcript.approvalWaitingOn` in Korean, and `transcript.approvalLabel` and
  `transcript.approvalWaitingOn` in Chinese.
- `start.otherPath` is gone from the `agents` messages in every language,
  since the start screen's path field now lists a machine's directories.
  So are `claude.current`, `claude.fiveHour`, `claude.week`,
  `sidebar.groupRunning`, `sidebar.groupWaiting`, `sidebar.moreOptions` and
  `detail.loading`, which nothing in the package said.
