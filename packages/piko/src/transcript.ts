// Maps what a pw code daemon serves, its replayed history and its live event
// stream, onto chat messages and parts. Pure: the host owns the socket and the
// fetch, and usePwCodeTranscript holds the React state these reduce into.
import {
  applyPartDelta,
  type ApprovalAnswerValue,
  type ApprovalPart,
  type ApprovalQuestion,
  type ApprovalQuestionAnswer,
  type ApprovalSubject,
  type AttachmentRef,
  askQuestionsFromArgs,
  type ChatMessage,
  type CommandAnswer,
  classifyPseudoUserMessage,
  finalizeParts,
  firstNonEmptyLine,
  hiddenTranscriptTool,
  INTERRUPTED_NOTICE,
  interruptionNotice,
  type MessagePart,
  type MessagePaste,
  parseSubagentNotice,
  planFromArgs,
  resultFailed,
  type SubagentNotice,
  subagentDeliveryLine,
  taskCallFromArgs,
  type TodoItem,
  type ToolDecision,
} from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { invocationName } from './command'
import { runsInBackgroundTool } from './commandsApi'
import { sessionImagePreviewUrl } from './images'
import { pinnedTodos, todosFromHistory } from './todos'
import type {
  PwCodeAllowedDirectory,
  PwCodeApprovalAnswer,
  PwCodeApprovalRequest,
  PwCodeAskQuestion,
  PwCodeGoalStatus,
  PwCodeHistoryItem,
  PwCodeImage,
  PwCodeSessionDetail,
  PwCodeSessionState,
  PwCodeSessionStatus,
  PwCodeGoalProgress,
  PwCodeScheduledRun,
  PwCodeStreamEvent,
  PwCodeSubagentDetail,
  PwCodeToolDecision,
  PwCodeTurnEnd,
} from './types'
import type { PwCodeComposerImage } from './useComposerImages'

type TranscriptMessage = ChatMessage & {
  // Last absolute history item represented here. Live messages get a position on the next read.
  historyIndex?: number
  // What it was sent as, which its row keeps once the machine names the message.
  rowId?: string
  // Opens a command the machine has no record of anyone typing.
  untyped?: boolean
}

/** `untyped` comes from a platform that passes it on. */
type MarkedItem = PwCodeHistoryItem & { untyped?: boolean }

export interface TranscriptState {
  messages: TranscriptMessage[]
  historyTotal?: number
  historyRevision?: string | undefined
  streaming: ChatMessage | null
  cursor: number
  // Until a turn is seen to end, the fetched status is the only word on liveness.
  turnEnded: boolean
  // Own messages the daemon holds as turns of their own; each joins the
  // transcript when the turn it runs as starts.
  queued: ChatMessage[]
  // Own messages steered into the running turn that the model has not been
  // handed yet.
  steered: ChatMessage[]
  // Steered messages the model has been handed; they join the transcript where
  // it next speaks, so the reply in flight is not split mid-sentence.
  notes: ChatMessage[]
  // When the running turn began: the fetch's word for a turn already in flight,
  // otherwise the frame that opened it. Null while nothing runs or nobody knows.
  turnStartedAt: string | null
  // The own message sent while nothing ran, whose turn runs from the send until
  // a frame says otherwise; refused, it leaves nothing running.
  opening?: string | null
  // The running turn is sending nothing until a usage limit resets.
  waitingForUsageLimit?: boolean
  // When it resets, if the daemon said.
  usageLimitResumeAt?: string | null
  // The feed position the fetch reported; frames at or before it happened
  // before this transcript was loaded.
  seededSeq?: number
  // A recorded terminal part may precede its closing frame in the feed.
  seededTerminal?: { part: MessagePart; turnId: string } | null
  // When the model step under way began: the turn opening, a call ending, or
  // the last thought ending. A thought is timed from there, as the terminal does.
  stepStartedAt?: string | null
  // When the thought streaming now began, until something else arrives.
  thoughtStartedAt?: string | null
  // Calls the auto-reviewer is deciding on, by who asked: '' for the main
  // conversation, otherwise the subagent's id.
  reviews?: Record<string, string[]>
  // Calls it has decided on lately: a review's start can reach the page after its verdict.
  decided?: string[]
  // The feed position of the last frame this transcript saw end a main turn
  // with its line; a turn that ended before it was loaded leaves it unset.
  turnEndSeq?: number
  // The task list pinned above the composer, as the terminal pins it in place
  // of drawing it in the transcript; empty once every task is done.
  todos?: TodoItem[]
  // Where in the session's whole history the messages begin, when read from
  // its end: pages before it are prepended as the reader scrolls up.
  start?: number
  // How many messages at the front came from those pages.
  paged?: number
  // Where a turn that went on the reply before it begins its parts: it writes and takes back only after them.
  turnPartsFrom?: number | undefined
  // The reply the feed named last, which a frame naming none is drawn in.
  feedReply?: string | undefined
  // What the echoes of own messages renamed them, by the id each was sent under.
  echoed?: Readonly<Record<string, string>>
}

/** A part of a session's history reduced on its own, from `start`: its
 *  messages, and whether a reply is still open where it ends. */
export interface HistoryPageMessages {
  start: number
  messages: TranscriptMessage[]
  open: boolean
}

export type StreamEffect =
  | { type: 'refetch' }
  | { type: 'cleared'; newId: string }
  | { type: 'state'; state: PwCodeSessionState }
  | { type: 'notice'; text: string; warn: boolean }

function mainConversationAuthor(
  words: TranscriptWords | undefined
): ChatMessage['author'] {
  return {
    id: 'main',
    username: 'main session',
    name: words?.mainConversation ?? 'Main conversation',
    kind: 'agent',
  }
}

/** Where the host serves the full-size image a preview's ref names. */
export type ImageUrl = (ref: string) => string

let synthCounter = 0
function synthId(prefix: string): string {
  synthCounter += 1
  return `${prefix}-${synthCounter}`
}

/** A prompt or note the daemon named is called by its messageId, and a reply by its replyId, however they reach the page. */
function named(
  role: 'u' | 'a',
  messageId: string | undefined
): string | undefined {
  return messageId ? `${role}:${messageId}` : undefined
}

function namedId(
  role: 'u' | 'a',
  messageId: string | undefined,
  taken: (id: string) => boolean
): string | undefined {
  const id = named(role, messageId)
  return id && !taken(id) ? id : undefined
}

/** What a read can call the person's message at `index` of the history: its messageId's name, or with that taken, its place. */
export function historyUserIds(
  item: PwCodeHistoryItem,
  index: number
): string[] {
  const id = named('u', item.messageId)
  return id ? [id, `h-u-${index}`] : [`h-u-${index}`]
}

function heldMessages(state: TranscriptState): ChatMessage[] {
  return [
    ...state.messages,
    ...(state.streaming ? [state.streaming] : []),
    ...pendingMessages(state),
  ]
}

function holds(state: TranscriptState, id: string): boolean {
  return heldMessages(state).some(m => m.id === id)
}

function liveId(
  state: TranscriptState,
  role: 'u' | 'a',
  messageId: string | undefined
): string | undefined {
  return namedId(role, messageId, id => holds(state, id))
}

const ECHOED_KEPT = 50

function withEchoed(
  state: TranscriptState,
  local: string,
  name: string
): Readonly<Record<string, string>> {
  return Object.fromEntries(
    [...Object.entries(state.echoed ?? {}), [local, name] as const].slice(
      -ECHOED_KEPT
    )
  )
}

const unsplit = (id: string) => id.replace(/~+$/, '')

/** How many halves of each split reply `below` holds, by the name they share. */
function halvesOf(below: ReadonlySet<string>): Map<string, number> {
  const halves = new Map<string, number>()
  for (const id of below) {
    halves.set(unsplit(id), (halves.get(unsplit(id)) ?? 0) + 1)
  }
  return halves
}

function apart(m: ChatMessage, under: number): ChatMessage {
  return { ...m, id: `${m.id}${'~'.repeat(under)}` }
}

/** A split reply keeps its name in its lowest half; each half above takes one ~ per half below, so any join order names them alike. */
function renamedApart(
  above: ChatMessage[],
  below: ReadonlySet<string>
): ChatMessage[] {
  const halves = halvesOf(below)
  if (!above.some(m => halves.has(unsplit(m.id)))) {
    return above
  }
  return above.map(m => {
    const under = halves.get(unsplit(m.id))
    return under ? apart(m, under) : m
  })
}

function idsOf(state: TranscriptState): Set<string> {
  return new Set(heldMessages(state).map(m => m.id))
}

function userMessage(
  text: string,
  author: ChatMessage['author'],
  id?: string,
  pastes?: MessagePaste[] | null,
  images?: PwCodeImage[] | null,
  imageUrl?: ImageUrl
): ChatMessage {
  const pseudo = classifyPseudoUserMessage('user', text)
  const attachments = imageAttachments(images, imageUrl)
  return {
    id: id ?? synthId('u'),
    role: 'user',
    content: text,
    ...(pseudo ? { pseudo } : {}),
    ...(author ? { author } : {}),
    ...(pastes?.length ? { pastes } : {}),
    ...(attachments.length ? { attachments } : {}),
  }
}

/** The daemon sends a preview of each image inline; one whose original it
 *  names opens at full size from the host, any other from its preview. */
/** The preview's size, which holds its place in the page until it has loaded. */
function previewBox(image: PwCodeImage) {
  return image.width && image.height
    ? { previewWidth: image.width, previewHeight: image.height }
    : {}
}

/** A composer's images as a message draws them, each under its key there, by which its upload is known. */
export function composerAttachments(
  images: readonly Pick<
    PwCodeComposerImage,
    'key' | 'previewUrl' | 'mime' | 'width' | 'height'
  >[]
): AttachmentRef[] {
  return images.map(({ key, previewUrl, mime, width, height }) => ({
    id: key,
    previewUrl,
    filename: '',
    contentType: mime,
    size: 0,
    uploadedAt: '',
    ...(width && height ? { previewWidth: width, previewHeight: height } : {}),
  }))
}

function imageAttachments(
  images?: PwCodeImage[] | null,
  imageUrl?: ImageUrl
): AttachmentRef[] {
  return (images ?? [])
    .filter(image => image.mime.startsWith('image/'))
    .flatMap(image => {
      const original = image.ref && imageUrl ? imageUrl(image.ref) : undefined
      // A transcript read with its previews left to their refs has no data for
      // an image that has one: the page loads the preview as it draws it.
      const preview = image.data
        ? `data:${image.mime};base64,${image.data}`
        : original && sessionImagePreviewUrl(original)
      if (!preview) {
        return []
      }
      const previewSize =
        Math.floor((image.data.length * 3) / 4) -
        (image.data.match(/=*$/)?.[0].length ?? 0)
      return [
        {
          id: original ?? preview,
          previewUrl: preview,
          filename: '',
          contentType: (original && image.originalMime) || image.mime,
          size: original ? (image.originalSize ?? 0) : previewSize,
          uploadedAt: '',
          ...previewBox(image),
        },
      ]
    })
}

function assistantMessage(parts: MessagePart[] = [], id?: string): ChatMessage {
  return { id: id ?? synthId('a'), role: 'assistant', parts }
}

// The output is last and can itself contain the closing tag, so it runs to the final one.
const SHELL_RECORD =
  /^<shell-input>([\s\S]*?)<\/shell-input>\s*<shell-stdout>([\s\S]*)<\/shell-stdout>\s*$/

/** A `!` command and what it printed, from the user message the daemon records them as. */
function parseShellRecord(
  text: string
): { command: string; output: string } | null {
  const match = SHELL_RECORD.exec(text.trim())
  if (!match) {
    return null
  }
  return { command: (match[1] ?? '').trim(), output: match[2] ?? '' }
}

function fenced(text: string): string {
  const longest = (text.match(/`+/g) ?? []).reduce(
    (max, run) => Math.max(max, run.length),
    0
  )
  const fence = '`'.repeat(Math.max(3, longest + 1))
  return `${fence}\n${text}\n${fence}`
}

/** A `!` run as the terminal shows it: the command, then its output. */
function shellRunPart(command: string, output: string): MessagePart {
  // Only blank lines go from the front: the first line's indentation is output.
  const shown = output.replace(/^\s*\n/, '').trimEnd()
  return {
    kind: 'notice',
    text: `! ${command}`,
    ...(shown ? { detail: fenced(shown), open: true } : {}),
  }
}

/** A `!` run has no frame, so the page that ran it draws it, first in its reply, whose frames may come before the run's answer. */
export function appendShellRun(
  state: TranscriptState,
  command: string,
  output: string,
  replyId?: string
): TranscriptState {
  const run = shellRunPart(command, output)
  const row = replyId ? replyRow(state, replyId) : null
  const lead = (m: ChatMessage) => ({ ...m, parts: [run, ...(m.parts ?? [])] })
  if (row === 'streaming' && state.streaming) {
    return { ...state, streaming: lead(state.streaming) }
  }
  if (typeof row === 'number') {
    return {
      ...state,
      messages: state.messages.map((m, i) =>
        i === row ? grown(m, [run, ...(m.parts ?? [])]) : m
      ),
    }
  }
  // A run waits for the turn before it, so a reply still streaming is one a read carried over, as it does the last
  // while a subagent's request waits: the run's row goes below it.
  if (replyId && state.streaming) {
    return beginReply(state, replyId, [run])
  }
  return {
    ...state,
    messages: [...state.messages, assistantMessage([run], named('a', replyId))],
  }
}

// The reasons are serverapi.OutsideFileConfirmReason and permissions.KernelConfirmReason; older daemons send no tool.
function approvalSubject(req: PwCodeApprovalRequest): ApprovalSubject {
  if (req.reason === 'file is outside the workspace') {
    return 'path'
  }
  if (
    req.tool === 'NotebookRun' ||
    req.reason === 'code in the notebook kernel'
  ) {
    return 'code'
  }
  if (req.tool !== undefined && req.tool !== 'Bash' && req.tool !== 'Monitor') {
    return 'call'
  }
  return 'command'
}

export function approvalToPart(
  req: PwCodeApprovalRequest,
  words?: Pick<TranscriptWords, 'allowDirectory'>
): ApprovalPart {
  const subject = req.kind === 'confirm' ? approvalSubject(req) : undefined
  const canAllowDirectory = subject === 'path'
  return {
    kind: 'approval',
    id: req.id,
    approvalKind: req.kind,
    ...(subject !== undefined ? { subject } : {}),
    ...(req.tool !== undefined ? { toolName: req.tool } : {}),
    ...(req.command !== undefined ? { command: req.command } : {}),
    ...(req.reason !== undefined ? { reason: req.reason } : {}),
    ...(req.agent !== undefined ? { agent: req.agent } : {}),
    ...(req.mode !== undefined ? { mode: req.mode } : {}),
    // An older pw code asks without questions, which the card leaves to the terminal.
    ...(req.kind === 'ask' ? { questions: askQuestions(req.questions) } : {}),
    ...(req.callId !== undefined ? { toolCallId: req.callId } : {}),
    ...(req.plan !== undefined ? { plan: req.plan } : {}),
    canAllowDirectory,
    ...(canAllowDirectory && req.allowDir && words
      ? { allowDirectoryLabel: words.allowDirectory(req.allowDir) }
      : {}),
  }
}

function askQuestions(
  questions: PwCodeAskQuestion[] | null | undefined
): ApprovalQuestion[] {
  return (questions ?? []).map(q => ({
    question: q.question,
    ...(q.header ? { header: q.header } : {}),
    ...(q.multiSelect ? { multiSelect: true } : {}),
    ...(q.options?.length
      ? {
          options: q.options.map(o => ({
            label: o.label,
            ...(o.description !== undefined
              ? { description: o.description }
              : {}),
            ...(o.preview !== undefined ? { preview: o.preview } : {}),
          })),
        }
      : {}),
  }))
}

export function approvalAnswerBody(
  answer: ApprovalAnswerValue
): PwCodeApprovalAnswer {
  if (answer.kind === 'confirm') {
    return {
      allowed: answer.allowed,
      ...(answer.allowed && answer.allowDir ? { allowDir: true } : {}),
      ...(answer.denyMessage !== undefined
        ? { denyMessage: answer.denyMessage }
        : {}),
    }
  }
  return {
    answers: answer.answers,
    ...(answer.chat !== undefined ? { chat: answer.chat } : {}),
  }
}

/** What a recorded ask gave each question; denied is the reader choosing to chat about them instead. */
function askOutcome(d: PwCodeToolDecision): {
  answers: ApprovalQuestionAnswer[]
  chat?: boolean
} {
  const answers = (d.answers ?? []).map(a => ({
    ...(a.picked?.length ? { picked: a.picked } : {}),
    ...(a.text ? { text: a.text } : {}),
    ...(a.notes ? { notes: a.notes } : {}),
  }))
  return d.status === 'denied' ? { answers, chat: true } : { answers }
}

/** A review still under way, or one the turn cut short, settled nothing. */
export function toolDecision(d: PwCodeToolDecision): ToolDecision | null {
  if (d.status === 'reviewing' || d.status === 'aborted') {
    return null
  }
  return {
    status: d.status,
    by: d.by,
    at: d.at,
    ...(d.username ? { name: d.username } : {}),
    ...(d.note ? { note: d.note } : {}),
    ...(d.rationale ? { reason: d.rationale } : {}),
    ...(d.action ? { action: d.action } : {}),
  }
}

interface HistoryReadOptions {
  finalizeOpen?: boolean
  historyStart?: number | undefined
  /** Where pages of the history start after historyStart: a reply open there
   *  closes, and the message after it continues it. */
  boundaries?: readonly number[] | undefined
  /** Whether a reply is open just before historyStart; unknown, it is taken to
   *  be, so a reply the history starts partway through waits to be copied whole. */
  openBefore?: boolean | undefined
  /** A turn after this part of the history ended with no background agents
   *  running, so none here still waits on them. */
  settledLater?: boolean | undefined
  goalNotice?: GoalNotice | undefined
  compactionNotice?: CompactionNotice | undefined
  recapNotice?: RecapNotice | undefined
  words?: TranscriptWords | undefined
  imageUrl?: ImageUrl | undefined
  /** The turn in flight, whose items at the end of the history are the reply it still streams. */
  streamingTurn?: string | undefined
}

// The kinds of item a reply still streaming is read as.
const STREAMED_KINDS = new Set([
  'thinking',
  'assistant',
  'tool_call',
  'tool_result',
])

/** Whether a turn in `history` ended with no background agents running. */
export function settlesTurns(history: readonly PwCodeHistoryItem[]): boolean {
  return history.some(
    item => item.kind === 'turn_end' && !item.turnEnd?.pendingAgents
  )
}

/** Rows the daemon named keep the feed's names; the rest are named by their place in the whole history. */
export function historyToMessages(
  history: PwCodeHistoryItem[],
  options: HistoryReadOptions = {}
): TranscriptMessage[] {
  return reduceHistory(history, options).messages
}

/** A page of history, as it is prepended to the messages after it. */
export function reduceHistoryPage(
  history: PwCodeHistoryItem[],
  options: Omit<HistoryReadOptions, 'finalizeOpen' | 'boundaries'>
): Omit<HistoryPageMessages, 'start'> {
  const { messages, open } = reduceHistory(history, options)
  return { messages, open }
}

interface HistoryRead extends Omit<HistoryPageMessages, 'start'> {
  /** Where the last message's parts from the reply still streaming begin. */
  streamFrom?: number
  /** The message each reply opened by a message of the person's begins after, should it draw a row. */
  openedBy: ReadonlyMap<string, string>
}

function reduceHistory(
  history: PwCodeHistoryItem[],
  options: HistoryReadOptions
): HistoryRead {
  const finalizeOpen = options.finalizeOpen ?? true
  const start = options.historyStart ?? 0
  const { words } = options
  const boundaries = new Set(options.boundaries)
  const named = new Set<string>()
  const claim = (role: 'u' | 'a', messageId: string | undefined) => {
    const id = namedId(role, messageId, taken => named.has(taken))
    if (id) {
      named.add(id)
    }
    return id
  }
  // A turn left background agents running reads as waiting on them until a later turn ends with none.
  const lastSettledTurnEnd = options.settledLater
    ? history.length
    : history.findLastIndex(
        item => item.kind === 'turn_end' && !item.turnEnd?.pendingAgents
      )
  const messages: TranscriptMessage[] = []
  let current: TranscriptMessage | null = null
  // The open message's replyId, or the one a page start closed; undefined when unnamed, null where the read begins.
  let reply: string | undefined | null = null
  // The open reply's parts are built in place: a long turn is one reply, and copying them for each part is quadratic in it.
  let parts: MessagePart[] = []
  // Where the open reply's calls still running are, oldest first, and its subagent blocks and ask cards by id.
  const running: number[] = []
  const cards = new Map<string, number>()
  // The next reply opened continues one a page start closed, until something else is drawn first.
  let continuing = options.openBefore ?? start > 0
  // Where the messages of the page being read begin: a skill's line never hangs under a message above it.
  let pageStart = 0
  let streamed = false
  let streamFrom: number | undefined
  const openedBy = new Map<string, string>()
  const person = (message: TranscriptMessage, replyId: string | undefined) => {
    messages.push(message)
    if (replyId) {
      openedBy.set(replyId, message.id)
    }
  }
  const flush = (finalize: boolean) => {
    continuing = false
    if (current) {
      messages.push({
        ...current,
        parts: finalize ? finalizeParts(parts) : parts,
      })
      current = null
    }
  }
  // An item another reply names closes the open message; one the history names no reply for goes on it.
  const open = (index: number, replyId: string | undefined) => {
    if (current && replyId && replyId !== reply) {
      flush(true)
    }
    if (!current) {
      let id = claim('a', replyId)
      // The half below a page start keeps the reply's name, as when the page above is read on its own.
      if (!id && continuing && replyId && replyId === reply) {
        id = `a:${replyId}`
        messages.splice(
          0,
          messages.length,
          ...renamedApart(messages, new Set([id]))
        )
      }
      current = assistantMessage([], id ?? `h-a-${index}`)
      // A page start splits only the reply it falls in.
      if (
        continuing &&
        (reply === null || replyId === undefined || replyId === reply)
      ) {
        current.continues = true
      }
      reply = replyId
      continuing = false
      parts = []
      running.length = 0
      cards.clear()
      streamFrom = undefined
    }
    current.historyIndex = index
  }
  const append = (
    part: MessagePart,
    index: number,
    replyId: string | undefined
  ) => {
    open(index, replyId)
    if (streamed) {
      streamFrom ??= parts.length
    }
    return parts.push(part) - 1
  }
  // What the user ran is their message, with its answer hung under it as the
  // terminal draws it; an automatic compaction has no command, and its line
  // joins the reply.
  const ranCommand = (
    command: string | undefined,
    index: number,
    replyId: string | undefined,
    answer: CommandAnswer
  ) => {
    if (!command) {
      append(
        answer.document
          ? { kind: 'text', text: answer.document }
          : {
              kind: 'notice',
              text: answer.text,
              ...(answer.detail ? { detail: answer.detail } : {}),
            },
        index,
        replyId
      )
      return
    }
    flush(true)
    person(
      {
        ...userMessage(command, undefined, `h-u-${index}`),
        historyIndex: index,
        commandAnswer: answer,
      },
      replyId
    )
  }

  // Results pair by call id; one without, from an older daemon, pairs in order, so every call takes a slot.
  const pending: PendingCall[] = []
  const settle = (
    call: PendingCall,
    result: string,
    index: number,
    replyId: string | undefined,
    byId: boolean
  ) => {
    open(index, replyId)
    const at =
      call.kind === 'tool'
        ? toolSlot(call, parts, running, byId)
        : call.kind === 'hidden'
          ? undefined
          : cards.get(call.id)
    const part = at === undefined ? undefined : parts[at]
    if (at !== undefined && part) {
      parts[at] = settledPart(part, result)
    }
  }

  // A question with no result yet is still waiting, and its pending approval draws it rather than a card from history.
  const dropWaitingAsks = () => {
    const waiting = new Set(
      pending.flatMap(call => (call.kind === 'ask' ? [call.id] : []))
    )
    if (current && waiting.size > 0) {
      parts = parts.filter(p => !(p.kind === 'approval' && waiting.has(p.id)))
    }
  }

  history.forEach((item, at) => {
    const index = start + at
    const { replyId } = item
    streamed =
      !!options.streamingTurn &&
      item.turnId === options.streamingTurn &&
      STREAMED_KINDS.has(item.kind)
    if (at > 0 && boundaries.has(index)) {
      // A reply a page start closes is continued after it; with none open, a
      // page that drew nothing leaves the one above it to say.
      if (current) {
        flush(true)
        continuing = true
      }
      pageStart = messages.length
    }
    switch (item.kind) {
      case 'user': {
        flush(true)
        if (item.scheduled) {
          append(
            scheduledRunPart(item.scheduled, item.text ?? '', words),
            index,
            replyId
          )
          return
        }
        const shell = parseShellRecord(item.text ?? '')
        if (shell) {
          append(shellRunPart(shell.command, shell.output), index, replyId)
          return
        }
        person(
          {
            ...userMessage(
              item.text ?? '',
              item.fromMain ? mainConversationAuthor(words) : undefined,
              claim('u', item.messageId) ?? `h-u-${index}`,
              item.pastes,
              item.images,
              options.imageUrl
            ),
            historyIndex: index,
            ...((item as MarkedItem).untyped ? { untyped: true } : {}),
          },
          replyId
        )
        return
      }
      case 'assistant': {
        const interrupted = interruptionNotice(item.text ?? '')
        append(
          interrupted
            ? { kind: 'notice', text: interrupted }
            : { kind: 'text', text: item.text ?? '' },
          index,
          replyId
        )
        return
      }
      case 'thinking':
        append(
          {
            kind: 'reasoning',
            text: item.text ?? '',
            ...(item.durationMs ? { durationMs: item.durationMs } : {}),
          },
          index,
          replyId
        )
        return
      case 'tool_call': {
        const name = item.toolName ?? ''
        const args = item.toolArgs ?? ''
        const id = `h-${index}`
        if (name === 'Task') {
          const { description, agentType } = taskCallFromArgs(args)
          const card: DrawnSubagent = {
            kind: 'subagent',
            id,
            status: 'running',
            description,
            ...(agentType ? { agentType } : {}),
            ...(item.callId ? { callId: item.callId } : {}),
          }
          cards.set(id, append(card, index, replyId))
          pending.push({ kind: 'subagent', id, callId: item.callId })
          return
        }
        if (name === 'AskUserQuestion') {
          const [card, call] = askCard(id, args, item.decision)
          cards.set(id, append(card, index, replyId))
          pending.push({ ...call, callId: item.callId })
          return
        }
        if (name === 'ExitPlanMode') {
          append({ kind: 'text', text: planFromArgs(args) }, index, replyId)
          pending.push({ kind: 'hidden', callId: item.callId })
          return
        }
        if (hiddenTranscriptTool(name)) {
          pending.push({ kind: 'hidden', callId: item.callId })
          return
        }
        const decision = item.decision && toolDecision(item.decision)
        const at = append(
          {
            kind: 'tool_call',
            // Keyed like a live tool_start, so a turn joined mid-flight can end the calls history drew.
            id: item.callId || id,
            name,
            args,
            status: 'running',
            ...(item.startLine ? { startLine: item.startLine } : {}),
            ...(planFileEdit(name, args) ? { foldDiff: true } : {}),
            ...(decision ? { decision } : {}),
          },
          index,
          replyId
        )
        running.push(at)
        pending.push({ kind: 'tool', at, parts, callId: item.callId })
        return
      }
      case 'tool_result': {
        const byId = item.callId
          ? pending.findIndex(call => call.callId === item.callId)
          : -1
        const [call] = pending.splice(Math.max(byId, 0), 1)
        if (call) {
          settle(call, item.text ?? '', index, replyId, byId >= 0)
        }
        const images = imageAttachments(item.images, options.imageUrl)
        if (images.length) {
          append({ kind: 'image', images }, index, replyId)
        }
        return
      }
      case 'plan_view': {
        // The record names the file; its body is the plan as the file reads now, if it is still there.
        const path = item.text ?? ''
        ranCommand(item.toolName, index, replyId, {
          text: words
            ? words.planAnswer(path, item.toolName === '/plan open')
            : path,
          ...(item.planBody ? { document: item.planBody } : {}),
        })
        return
      }
      case 'notice': {
        const text = item.text ?? ''
        const answered = answeredSkillPrompt(
          messages.length > pageStart ? messages.at(-1) : undefined,
          text,
          words
        )
        if (answered) {
          messages[messages.length - 1] = answered
          return
        }
        const delivery = readDelivery(text)
        if (delivery?.silent) {
          return
        }
        const detail = delivery ? deliveryDetail(delivery) : undefined
        append(
          delivery
            ? {
                kind: 'notice',
                text: deliveryLine(delivery, words),
                ...(detail ? { detail } : {}),
              }
            : { kind: 'notice', text: text.trim() },
          index,
          replyId
        )
        return
      }
      case 'warning':
        append({ kind: 'warning', text: item.text ?? '' }, index, replyId)
        return
      case 'error':
        append({ kind: 'error', text: item.text ?? '' }, index, replyId)
        return
      case 'goal_view':
        ranCommand(item.toolName, index, replyId, { text: item.text ?? '' })
        return
      case 'compaction': {
        const notice = options.compactionNotice
        if (!notice && item.toolName) {
          // A typed /compact still stands between the reply before it and the one after, drawn or not.
          flush(true)
        }
        if (notice) {
          ranCommand(item.toolName, index, replyId, {
            text: item.toolName ? notice.command : notice.automatic,
            ...(item.text ? { detail: item.text } : {}),
          })
        }
        return
      }
      case 'goal_progress': {
        const progress = parseGoalProgress(item.text)
        const text = goalText(progress, options.goalNotice)
        const detail = goalDetail(progress, words)
        if (text) {
          append(
            { kind: 'notice', text, ...(detail ? { detail } : {}) },
            index,
            replyId
          )
        }
        return
      }
      case 'turn_end': {
        const te = item.turnEnd
        if (te && words) {
          const waiting = at > lastSettledTurnEnd && (te.pendingAgents ?? 0) > 0
          append(
            turnEndLine(
              words.turnEnd(te, turnVerb(te.endedAt), waiting),
              waiting
            ),
            index,
            replyId
          )
        }
        return
      }
      case 'recap': {
        const text = recapText(item.text, options.recapNotice)
        if (text) {
          append({ kind: 'notice', text }, index, replyId)
        }
        return
      }
      default:
        return
    }
  })
  dropWaitingAsks()
  const openAtEnd = current !== null || continuing
  const replying = current !== null
  flush(finalizeOpen)
  return {
    messages,
    open: openAtEnd,
    openedBy,
    ...(replying && streamFrom !== undefined ? { streamFrom } : {}),
  }
}

/** The message a page's start was taken to continue no longer does once the
 *  page above it says no reply was open there, or that the one open, `last`, was another reply. */
function settleGuess(
  first: ChatMessage | null | undefined,
  open: boolean,
  last: ChatMessage | undefined
): ChatMessage | null | undefined {
  if (!first?.continues || (open && sameReply(last, first))) {
    return first
  }
  const { continues: _, ...rest } = first
  return rest
}

/** A message no reply names goes on whatever reply was open, as a read of the whole history draws it. */
function sameReply(last: ChatMessage | undefined, first: ChatMessage): boolean {
  return (
    !last ||
    !first.id.startsWith('a:') ||
    unsplit(last.id) === unsplit(first.id)
  )
}

/** Pages of history, oldest first and each meeting the next, as one. */
export function joinHistoryPages(
  pages: readonly HistoryPageMessages[]
): HistoryPageMessages | undefined {
  const [top, ...lower] = pages
  if (!top || lower.length === 0) {
    return top
  }
  const messages: ChatMessage[] = []
  // Where each reply's halves are so far, by the name they share: a page renames only those of a reply it continues,
  // as a pass over every message above it for each page is quadratic in a long session.
  const placed = new Map<string, number[]>()
  const add = (added: readonly ChatMessage[]) => {
    for (const m of added) {
      const name = unsplit(m.id)
      const at = placed.get(name)
      if (at) {
        at.push(messages.length)
      } else {
        placed.set(name, [messages.length])
      }
      messages.push(m)
    }
  }
  add(top.messages)
  let open = top.open
  for (const page of lower) {
    const [first, ...rest] = page.messages
    const settled = settleGuess(first, open, messages.at(-1))
    const below = settled ? [settled, ...rest] : []
    for (const [name, under] of halvesOf(new Set(below.map(m => m.id)))) {
      for (const at of placed.get(name) ?? []) {
        const m = messages[at]
        if (m) {
          messages[at] = apart(m, under)
        }
      }
    }
    add(below)
    open = page.messages.length > 0 ? page.open : page.open && open
  }
  return { start: top.start, messages, open }
}

/** The transcript with the page of history before its start drawn above it.
 *  A page it already holds leaves it as it is. */
export function prependHistory(
  state: TranscriptState,
  page: HistoryPageMessages
): TranscriptState {
  if (state.start === undefined || page.start >= state.start) {
    return state
  }
  const [first, ...rest] = state.messages
  const last = page.messages.at(-1)
  const settled = settleGuess(first, page.open, last)
  const above = renamedApart(page.messages, idsOf(state))
  return {
    ...state,
    messages: settled ? [...above, settled, ...rest] : above,
    streaming: first
      ? state.streaming
      : (settleGuess(state.streaming, page.open, last) ?? null),
    start: page.start,
    paged: (state.paged ?? 0) + page.messages.length,
  }
}

/** Where a tool result lands: the block its id names, else the oldest call still running. */
function toolSlot(
  call: { at: number; parts: MessagePart[] },
  parts: MessagePart[],
  running: number[],
  byId: boolean
): number | undefined {
  if (!byId) {
    return running.shift()
  }
  if (call.parts !== parts) {
    return undefined
  }
  const still = running.indexOf(call.at)
  if (still >= 0) {
    running.splice(still, 1)
  }
  return call.at
}

/** A call waiting for its result, with the id the result names it by and, for a block, where it was drawn. */
type PendingCall = { callId?: string | undefined } & (
  | { kind: 'tool'; at: number; parts: MessagePart[] }
  | { kind: 'hidden' }
  | { kind: 'subagent'; id: string }
  | { kind: 'ask'; id: string }
)

/** An ask's card, settled from its record when it has one, or else by the result that follows. */
function askCard(
  id: string,
  args: string,
  d: PwCodeToolDecision | undefined
): [ApprovalPart, PendingCall] {
  const card: ApprovalPart = {
    kind: 'approval',
    id,
    approvalKind: 'ask',
    questions: askQuestionsFromArgs(args),
    canAllowDirectory: false,
  }
  if (!d?.answers?.length) {
    return [card, { kind: 'ask', id }]
  }
  // The record holds every answer; its result still takes its slot, so later results pair.
  return [{ ...card, resolved: true, ...askOutcome(d) }, { kind: 'hidden' }]
}

/** A card drawn from history, which names the call but not the subagent it started: a launch's result does, and until a result, live frames naming the call do. */
type DrawnSubagent = Extract<MessagePart, { kind: 'subagent' }> & {
  callId?: string
  launched?: string
}

/** How the result of a call whose subagent runs on in the background begins: one started there, or moved there by Send now. */
const BACKGROUND_PREFIXES = [
  'Started background subagent ',
  'The user sent a message while subagent ',
]

/** The block a call drew, as its result leaves it. */
function settledPart(part: MessagePart, result: string): MessagePart {
  switch (part.kind) {
    case 'tool_call':
      return {
        ...part,
        status: resultFailed(part.name, result) ? 'error' : 'ok',
        result,
      }
    case 'subagent': {
      const { callId, ...card }: DrawnSubagent = part
      // A launch says nothing of how the child will end; its report arrives on a line of its own.
      const prefix = BACKGROUND_PREFIXES.find(p => result.startsWith(p))
      if (prefix) {
        const [launched] = result.slice(prefix.length).split(' ', 1)
        const launch: DrawnSubagent = {
          ...card,
          background: true,
          ...(callId && launched ? { callId, launched } : {}),
        }
        return launch
      }
      return {
        ...card,
        status: resultFailed('Task', result) ? 'failed' : 'done',
        summary: firstNonEmptyLine(result, 60),
      }
    }
    case 'approval':
      return { ...part, resolved: true, answer: result.trim() }
    default:
      return part
  }
}

/** When the thought a running turn's history ends with began: the detail sends how long it has run. */
function streamingThoughtStart(
  message: ChatMessage,
  now: () => string
): string | null {
  const thought = message.parts?.at(-1)
  return thought?.kind === 'reasoning'
    ? DateTime.fromISO(now())
        .minus({ milliseconds: thought.durationMs ?? 0 })
        .toISO()
    : null
}

/** A session with no history resumes from the start: the daemon stamps a seq
 *  before the agent records it, so a prompt sent with `create` falls in that
 *  window, and replaying a session that seeded nothing can duplicate nothing. */
export function resumeCursor(detail: PwCodeSessionDetail): number {
  return detail.history?.length ? (detail.lastSeq ?? 0) : 0
}

export function initialTranscript(
  detail: PwCodeSessionDetail,
  options: {
    goalNotice?: GoalNotice | undefined
    compactionNotice?: CompactionNotice | undefined
    recapNotice?: RecapNotice | undefined
    words?: TranscriptWords | undefined
    imageUrl?: ImageUrl | undefined
    /** Pages of history read before the detail's, ending where it starts. */
    above?: HistoryPageMessages | undefined
    /** The clock a thought the detail ends partway through is timed against. */
    now?: (() => string) | undefined
  } = {}
): TranscriptState {
  // Only a turn the detail names is in flight: the status also reads running
  // between goal turns, and just after a done this snapshot already covers.
  const asking = detail.status === 'awaiting_approval'
  const { above, now = nowIso, ...read } = options
  const {
    messages: drawn,
    streamFrom,
    openedBy,
  } = reduceHistory(detail.history ?? [], {
    ...read,
    historyStart: detail.historyStart,
    openBefore: above?.open,
    finalizeOpen: !asking && !detail.turnId,
    streamingTurn: detail.turnId,
  })
  const [first, ...rest] = drawn
  const settled = above
    ? settleGuess(first, above.open, above.messages.at(-1))
    : first
  const end = settled ? [settled, ...rest] : []
  const messages = above
    ? [...renamedApart(above.messages, new Set(end.map(m => m.id))), ...end]
    : end
  let streaming: ChatMessage | null = null
  let thoughtStartedAt: string | null = null
  let turnPartsFrom: number | undefined
  // A turn in flight keeps its history-seeded parts so open calls can complete.
  const last = messages[messages.length - 1]
  // With none named, the requests waiting are a subagent's, each in the reply it was asked in: a reply since is finished.
  const running =
    !!detail.turnId ||
    (asking &&
      (!detail.approvals?.length ||
        detail.approvals.some(
          req => !req.replyId || named('a', req.replyId) === last?.id
        )))
  if (!running && asking && last?.role === 'assistant') {
    messages[messages.length - 1] = {
      ...last,
      parts: finalizeParts(last.parts ?? []),
    }
  }
  if (running && last && last.role === 'assistant') {
    streaming = last
    messages.pop()
    thoughtStartedAt = streamingThoughtStart(last, now)
    // In a reply the daemon named, the turn writes and takes back only what still streams: what the history records is
    // whole, though it ends with words, as the reply before a wake can.
    if (last.id.startsWith('a:')) {
      const length = last.parts?.length ?? 0
      turnPartsFrom = Math.min(streamFrom ?? length, length)
    }
  }
  for (const req of detail.approvals ?? []) {
    const part = approvalToPart(req, options.words)
    // A request waits in the reply its approval_request named. A daemon that doesn't say leaves it in the reply
    // streaming, or with none, in the reply the feed named last; drawn there or not.
    const id = named('a', req.replyId)
    if (streaming && (!id || streaming.id === id)) {
      // A subagent's, asked before the words streaming now, goes ahead of them, so the words that follow join them. A
      // daemon that names no reply doesn't say which words still stream: those it recorded before the request stay above.
      streaming = {
        ...streaming,
        parts:
          req.subagentId && turnPartsFrom !== undefined
            ? aboveWords(streaming.parts ?? [], turnPartsFrom, part)
            : [...(streaming.parts ?? []), part],
      }
      continue
    }
    const replyId = req.replyId ?? (streaming ? undefined : detail.replyId)
    const reply = named('a', replyId)
    const row = reply ? messages.findLastIndex(m => m.id === reply) : -1
    const held = messages[row]
    // With no row of its own, it begins after the message that opened its reply, as it did when it was asked.
    const opener = replyId ? openedBy.get(replyId) : undefined
    const after = opener ? messages.findIndex(m => m.id === opener) : -1
    if (held) {
      messages[row] = withPart(held, part)
    } else if (after !== -1 && (streaming || after < messages.length - 1)) {
      messages.splice(after + 1, 0, assistantMessage([part], reply))
    } else if (streaming && reply && replyId === detail.replyId) {
      // The reply the feed named last, opened by nothing a read draws, as a goal step's is, begins below as it did live.
      messages.push(streaming)
      streaming = assistantMessage([part], reply)
      turnPartsFrom = undefined
      thoughtStartedAt = null
    } else {
      streaming = streaming
        ? withPart(streaming, part)
        : assistantMessage([part], reply)
    }
  }
  const terminal = (streaming ?? messages.at(-1))?.parts?.at(-1)
  const seededTerminalTurnId = detail.history?.findLast(
    item => item.kind !== 'turn_end'
  )?.turnId
  return {
    messages,
    historyTotal: (detail.historyStart ?? 0) + (detail.history?.length ?? 0),
    historyRevision: detail.historyRevision,
    streaming,
    seededTerminal:
      seededTerminalTurnId &&
      (terminal?.kind === 'error' || terminal?.kind === 'notice')
        ? { part: terminal, turnId: seededTerminalTurnId }
        : null,
    cursor: resumeCursor(detail),
    turnEnded: !running,
    queued: [],
    steered: [],
    notes: [],
    turnStartedAt: running ? (detail.turnStartedAt ?? null) : null,
    waitingForUsageLimit: running && !!detail.waitingForUsageLimit,
    usageLimitResumeAt:
      running && detail.waitingForUsageLimit
        ? (detail.usageLimitResumeAt ?? null)
        : null,
    seededSeq: detail.lastSeq ?? 0,
    feedReply: detail.replyId,
    turnPartsFrom,
    thoughtStartedAt,
    todos: todosFromHistory(detail.history ?? [], detail.earlier?.todoArgs),
    ...(detail.historyStart !== undefined || above
      ? { start: above?.start ?? detail.historyStart }
      : {}),
    ...(above ? { paged: above.messages.length } : {}),
  }
}

/** A subagent's detail as the session detail its transcript seeds from. Its run
 *  has no turn id on the wire, so its own id names the one in flight. */
export function subagentSessionDetail(
  sub: PwCodeSubagentDetail
): PwCodeSessionDetail {
  const running = sub.status === 'running'
  return {
    status: sub.approvals?.length
      ? 'awaiting_approval'
      : running
        ? 'running'
        : 'idle',
    history: sub.history ?? [],
    ...(sub.historyStart !== undefined && { historyStart: sub.historyStart }),
    ...(sub.historyPrefix !== undefined && {
      historyPrefix: sub.historyPrefix,
    }),
    ...(sub.earlier && { earlier: sub.earlier }),
    ...(sub.withdrawnNoteIds && { withdrawnNoteIds: sub.withdrawnNoteIds }),
    // They name the main conversation's reply, which this view doesn't draw.
    approvals: (sub.approvals ?? []).map(({ replyId: _main, ...own }) => own),
    lastSeq: sub.lastSeq ?? 0,
    ...(running ? { turnId: sub.id } : {}),
    ...(running && sub.startedAt ? { turnStartedAt: sub.startedAt } : {}),
  }
}

/** A session frame as one subagent's transcript reads it. A turn someone
 *  prompted on the subagent streams under its id, and a note it was handed
 *  arrives as its own event; the task it was given streams nothing, so a frame
 *  that only says it moved on is `refetch`. Null is a frame for someone else. */
export function subagentFrame(
  ev: PwCodeStreamEvent,
  id: string
): PwCodeStreamEvent | 'refetch' | null {
  if (ev.type === 'replay_truncated' || ev.type === 'approval_resolved') {
    return ev
  }
  if (ev.type === 'approval_request') {
    if (ev.approval?.subagentId !== id) {
      return null
    }
    // It names the main conversation's reply, which this view doesn't draw.
    const { replyId: _main, ...own } = ev
    return own
  }
  if (ev.id !== id || ev.seq === 0) {
    return null
  }
  const { id: _, ...frame } = ev
  if (ev.type === 'subagent_user_note') {
    return { ...frame, type: 'user_note' }
  }
  return ev.type.startsWith('subagent_') ? 'refetch' : frame
}

/** Whose view `subagentFrame` hands `ev` to: a subagent's id, `''` for every
 *  subagent's, or undefined for none. `asked` keeps who asked each approval
 *  until it is answered, `''` for the main conversation. */
export function subagentOfFrame(
  ev: PwCodeStreamEvent,
  asked: Map<string, string>
): string | undefined {
  if (ev.type === 'replay_truncated') {
    return ''
  }
  if (ev.type === 'approval_request') {
    const by = ev.approval?.subagentId ?? ''
    if (ev.approval?.id) {
      asked.set(ev.approval.id, by)
    }
    return by || undefined
  }
  if (ev.type === 'approval_resolved') {
    const by = ev.approvalId ? asked.get(ev.approvalId) : undefined
    if (ev.approvalId) {
      asked.delete(ev.approvalId)
    }
    // One asked before the feed was followed could be any subagent's.
    return by === undefined ? '' : by || undefined
  }
  return ev.id && ev.seq !== 0 ? ev.id : undefined
}

/** Approvals still waiting: on the streaming reply, and a subagent's in the reply it was asked in. */
export function pendingApprovals(transcript: TranscriptState): ApprovalPart[] {
  const waiting = (p: MessagePart): p is ApprovalPart =>
    p.kind === 'approval' && !p.resolved
  // A turn's own requests end with it; a subagent's can outlive it, in the reply it was asked in, which messages,
  // commands and turns since can follow, one still running among them.
  return [
    ...transcript.messages.flatMap(m =>
      (m.parts ?? []).filter((p): p is ApprovalPart => waiting(p) && !!p.agent)
    ),
    ...(transcript.streaming?.parts ?? []).filter(waiting),
  ]
}

/** Status as the live feed shows it; `detail.status` is only the fetch moment. */
export function liveSessionStatus(
  status: PwCodeSessionStatus,
  transcript: TranscriptState | null,
  goal?: PwCodeGoalStatus
): PwCodeSessionStatus {
  if (status === 'live_elsewhere' || !transcript) {
    return status
  }
  if (pendingApprovals(transcript).length > 0) {
    return 'awaiting_approval'
  }
  if (turnRunning(transcript) || goal?.checking) {
    return 'running'
  }
  return transcript.turnEnded ? 'idle' : status
}

/** A recorded ask settles its card with each question's answer, whether they were given here or in the terminal. */
function answeredAsk(
  parts: MessagePart[],
  d: PwCodeToolDecision
): MessagePart[] {
  const card = parts.find(
    (p): p is ApprovalPart => p.kind === 'approval' && p.toolCallId === d.callId
  )
  return card
    ? applyPartDelta(parts, {
        type: 'approval_resolved',
        id: card.id,
        ...askOutcome(d),
      })
    : parts
}

/** The running call an event names; a daemon older than tool_end's callId names none, so the newest call of its name stands in. */
function runningToolId(
  parts: MessagePart[],
  callId: string | undefined,
  name: string | undefined
): string | null {
  for (let i = parts.length - 1; i >= 0; i -= 1) {
    const p = parts[i]
    if (
      p !== undefined &&
      p.kind === 'tool_call' &&
      p.status === 'running' &&
      (callId ? p.id === callId : name === undefined || p.name === name)
    ) {
      return p.id
    }
  }
  return null
}

export function resolveApprovalEverywhere(
  state: TranscriptState,
  id: string
): TranscriptState {
  const resolve = (m: ChatMessage): ChatMessage =>
    m.parts?.some(p => p.kind === 'approval' && p.id === id)
      ? {
          ...m,
          parts: applyPartDelta(m.parts ?? [], {
            type: 'approval_resolved',
            id,
          }),
        }
      : m
  return {
    ...state,
    messages: state.messages.map(resolve),
    streaming: state.streaming ? resolve(state.streaming) : null,
  }
}

/** The daemon queues a message sent mid-turn rather than cutting the turn
 *  short, so the page must not close the turn either: its open tool calls
 *  would read as interrupted while they are still running. */
export function appendOwnMessage(
  state: TranscriptState,
  text: string,
  id?: string,
  pastes?: MessagePaste[],
  previews?: PwCodeImage[]
): TranscriptState {
  if (turnRunning(state)) {
    return queueOwnMessage(state, text, id, pastes, previews)
  }
  const message = userMessage(text, undefined, id, pastes, previews)
  // Running before the machine echoes it, so the turn can be stopped from the send on, as in the terminal.
  return {
    ...state,
    messages: [...state.messages, message],
    seededTerminal: null,
    turnEnded: false,
    turnStartedAt: nowIso(),
    opening: message.id,
  }
}

/** A message still in this window while its images go up, drawn with the
 *  composer's own previews: where it will stand once sent, or with what waits
 *  on the turn. It starts no turn, as the machine has none of it yet. */
export function appendUnsentMessage(
  state: TranscriptState,
  unsent: {
    text: string
    pastes?: MessagePaste[] | undefined
    images: readonly PwCodeComposerImage[]
    steered?: boolean | undefined
    /** Another message goes before it. */
    behind?: boolean | undefined
  },
  id: string
): TranscriptState {
  const message: ChatMessage = {
    ...userMessage(unsent.text, undefined, id, unsent.pastes),
    attachments: composerAttachments(unsent.images),
  }
  if (unsent.steered && turnRunning(state)) {
    return { ...state, steered: [...state.steered, message] }
  }
  return placeUnsent(state, message, unsent.behind)
}

function placeUnsent(
  state: TranscriptState,
  message: ChatMessage,
  behind = false
): TranscriptState {
  return behind || turnRunning(state) || pendingMessages(state).length > 0
    ? { ...state, queued: [...state.queued, message] }
    : { ...state, messages: [...state.messages, message] }
}

/** A message no answer came for, which starts no turn until the session shows it. */
export function appendLostMessage(
  state: TranscriptState,
  lost: {
    text: string
    pastes?: MessagePaste[] | undefined
    previews?: PwCodeImage[] | undefined
  },
  id: string
): TranscriptState {
  const { text, pastes, previews } = lost
  return placeUnsent(state, userMessage(text, undefined, id, pastes, previews))
}

/** Waits for its own turn, which its echo begins. */
export function queueOwnMessage(
  state: TranscriptState,
  text: string,
  id?: string,
  pastes?: MessagePaste[],
  previews?: PwCodeImage[]
): TranscriptState {
  const message = userMessage(text, undefined, id, pastes, previews)
  return { ...state, queued: [...state.queued, message] }
}

/** A subagent runs one turn at a time, so a message sent to it starts its next:
 *  a turn the transcript still shows running has ended. */
export function appendTurnMessage(
  state: TranscriptState,
  text: string,
  id?: string,
  pastes?: MessagePaste[],
  previews?: PwCodeImage[]
): TranscriptState {
  return appendOwnMessage(finishTurn(state), text, id, pastes, previews)
}

/** An own message takes the pastes and images its echo says the model received. */
function withSentPastesAndImages(
  messages: ChatMessage[],
  ev: PwCodeStreamEvent,
  id: string | undefined,
  imageUrl: ImageUrl | undefined
): ChatMessage[] {
  const pastes = ev.pastes?.length ? ev.pastes : null
  const attachments = imageAttachments(ev.images, imageUrl)
  const idx = messages.findLastIndex(m =>
    id ? m.id === id : m.role === 'user' && m.content === ev.content
  )
  const message = messages[idx]
  if (!message || (!pastes && !message.pastes?.length && !attachments.length)) {
    return messages
  }
  const sent: ChatMessage = {
    ...message,
    pastes,
    ...(attachments.length ? { attachments } : {}),
  }
  return messages.map((m, i) => (i === idx ? sent : m))
}

/** Held apart until the daemon reports the model was handed it. */
export function appendSteeredMessage(
  state: TranscriptState,
  text: string,
  id?: string,
  pastes?: MessagePaste[],
  previews?: PwCodeImage[]
): TranscriptState {
  return {
    ...state,
    steered: [
      ...state.steered,
      userMessage(text, undefined, id, pastes, previews),
    ],
  }
}

/** A command the machine is running, as it was typed; it opens no turn. */
export function appendCommand(
  state: TranscriptState,
  command: string,
  id: string
): TranscriptState {
  return {
    ...state,
    messages: [...state.messages, userMessage(command, undefined, id)],
  }
}

/** The daemon queued a message this page had shown as sent, because the turn
 *  ahead of it had not reached the page yet. */
export function markQueued(
  state: TranscriptState,
  id: string
): TranscriptState {
  const message = state.messages.find(m => m.id === id)
  if (!message) {
    return state
  }
  return {
    ...state,
    messages: state.messages.filter(m => m.id !== id),
    queued: [...state.queued, message],
    ...(state.opening === id ? { opening: null } : {}),
  }
}

/** Left in place, a message the machine refused reads as one the session received; `echoed` finds one its echo renamed. */
export function dropMessage(
  state: TranscriptState,
  id: string
): TranscriptState {
  const echoed = state.echoed?.[id]
  const kept = (m: ChatMessage) => m.id !== id && m.id !== echoed
  const dropped = {
    ...state,
    messages: state.messages.filter(kept),
    queued: state.queued.filter(kept),
    steered: state.steered.filter(kept),
  }
  return state.opening === id
    ? { ...dropped, opening: null, turnEnded: true, turnStartedAt: null }
    : dropped
}

/** Everything sent that the transcript has not placed yet, in the order it
 *  will be read: handed to the model, then steered, then turns of their own. */
export function pendingMessages(state: TranscriptState): ChatMessage[] {
  return [...state.notes, ...state.steered, ...state.queued]
}

/** A turn runs before it streams anything, and after it is handed a note. */
export function turnRunning(state: TranscriptState | null): boolean {
  return (
    !!state &&
    (!!state.streaming ||
      (!state.turnEnded &&
        (state.turnStartedAt !== null || state.notes.length > 0)))
  )
}

/** Whether the turn waits on a Bash call, which the machine can move to the background. */
export function bashRunning(state: TranscriptState | null): boolean {
  return (state?.streaming?.parts ?? []).some(
    p => p.kind === 'tool_call' && runsInBackgroundTool(p)
  )
}

/** Daemons before the interrupted flag close a stopped turn with the
 *  cancelled context's error. */
export function stoppedTurn(ev: PwCodeStreamEvent): boolean {
  return !!ev.interrupted || /context canceled$/.test(ev.content ?? '')
}

/** What the agent records for a call a stop cut off (serverapi.UserInterruptedTool), so a stopped call reads live as it replays. */
export function userInterruptedTool(name: string): string {
  return `The user interrupted ${name} before it finished.`
}

function interruptRunningCalls(parts: MessagePart[]): MessagePart[] {
  return parts.reduce<MessagePart[]>(
    (settled, p) =>
      p.kind === 'tool_call' && p.status === 'running'
        ? applyPartDelta(settled, {
            type: 'tool_end',
            id: p.id,
            result: userInterruptedTool(p.name),
            isError: false,
          })
        : settled,
    parts
  )
}

function applyPartEvent(
  parts: MessagePart[],
  ev: PwCodeStreamEvent,
  imageUrl?: ImageUrl,
  words?: TranscriptWords,
  now: () => string = nowIso
): MessagePart[] | null {
  switch (ev.type) {
    case 'chunk':
      return applyPartDelta(parts, { type: 'text', text: ev.content ?? '' })
    case 'reasoning':
      return applyPartDelta(parts, {
        type: 'reasoning',
        text: ev.content ?? '',
      })
    case 'retract':
      // Mirrors the TUI: the in-flight text and thinking go.
      return applyPartDelta(parts, { type: 'retract' })
    case 'tool_start': {
      if (hiddenTranscriptTool(ev.name ?? '')) {
        return parts
      }
      const id = ev.callId || String(ev.seq)
      const started = applyPartDelta(parts, {
        type: 'tool_start',
        id,
        name: ev.name ?? '',
        args: ev.args ?? '',
        ...(ev.startLine !== undefined ? { startLine: ev.startLine } : {}),
        startedAt: ev.at ?? now(),
      })
      return planFileEdit(ev.name ?? '', ev.args ?? '')
        ? started.map(p =>
            p.kind === 'tool_call' && p.id === id ? { ...p, foldDiff: true } : p
          )
        : started
    }
    case 'tool_update': {
      const id = runningToolId(parts, ev.callId, ev.name)
      // A hook rewrote the call: the daemon sends its whole new arguments, not a fragment to append.
      return id === null
        ? parts
        : parts.map(p =>
            p.kind === 'tool_call' && p.id === id
              ? { ...p, args: ev.args ?? p.args, argsRewritten: true }
              : p
          )
    }
    case 'tool_end': {
      const id = runningToolId(parts, ev.callId, ev.name)
      const call = parts.find(p => p.kind === 'tool_call' && p.id === id)
      if (id === null || call?.kind !== 'tool_call') {
        return parts
      }
      const result = ev.result ?? ''
      // Bash, WebFetch and GrepSearch fail in-band, which replay already reads from the text.
      return applyPartDelta(parts, {
        type: 'tool_end',
        id,
        result,
        isError: !!ev.isError || resultFailed(call.name, result),
      })
    }
    // What a call returned besides its text, such as a screenshot it read.
    case 'images': {
      const images = imageAttachments(ev.images, imageUrl)
      return images.length ? [...parts, { kind: 'image', images }] : parts
    }
    case 'subagent_start': {
      const id = ev.id ?? String(ev.seq)
      const started = applyPartDelta(parts, {
        type: 'subagent_start',
        id,
        ...(ev.agentType !== undefined ? { agentType: ev.agentType } : {}),
        ...(ev.color !== undefined ? { color: ev.color } : {}),
        ...(ev.background !== undefined ? { background: ev.background } : {}),
        ...(ev.name !== undefined ? { description: ev.name } : {}),
      })
      // No turn started it, as with a background agent's own subagent, so no turn's boundary ends it.
      return ev.turnId
        ? started
        : started.map(p =>
            p.kind === 'subagent' && p.id === id ? { ...p, detached: true } : p
          )
    }
    case 'subagent_action':
      return applyPartDelta(parts, {
        type: 'subagent_action',
        id: ev.id ?? '',
        action: ev.content ?? '',
      })
    // A delivery is the child's report entering the main conversation, an
    // interim message included; it never says how the child ended.
    case 'subagent_end':
      return applyPartDelta(parts, {
        type: 'subagent_end',
        id: ev.id ?? '',
        ok: !ev.isError,
        ...(ev.result !== undefined ? { summary: ev.result } : {}),
        ...(ev.interrupted ? { interrupted: true } : {}),
      })
    case 'notice':
    case 'warning':
      return ev.recorded && !ev.turnId
        ? null
        : applyPartDelta(parts, {
            type: ev.type,
            text: (ev.content ?? '').trim(),
          })
    case 'error':
      return stoppedTurn(ev)
        ? [
            ...interruptRunningCalls(parts),
            { kind: 'notice', text: INTERRUPTED_NOTICE },
          ]
        : [...parts, { kind: 'error', text: ev.content ?? '' }]
    case 'decision': {
      if (ev.decision?.answers?.length) {
        return answeredAsk(parts, ev.decision)
      }
      const decision = ev.decision && toolDecision(ev.decision)
      return decision && ev.decision
        ? applyPartDelta(parts, {
            type: 'tool_decision',
            id: ev.decision.callId,
            decision,
          })
        : parts
    }
    case 'approval_request':
      return ev.approval
        ? holdCall(
            applyPartDelta(parts, {
              type: 'approval_request',
              approval: approvalToPart(ev.approval, words),
            }),
            ev.approval.callId
          )
        : parts
    default:
      return null
  }
}

function controlEffects(ev: PwCodeStreamEvent): StreamEffect[] {
  switch (ev.type) {
    case 'state':
      return ev.state ? [{ type: 'state', state: ev.state }] : []
    case 'cleared':
      return ev.newId ? [{ type: 'cleared', newId: ev.newId }] : []
    case 'history_changed':
      return [{ type: 'refetch' }]
    default:
      return []
  }
}

function parseGoalProgress(
  text: string | undefined
): PwCodeGoalProgress | null {
  try {
    return JSON.parse(text ?? '') as PwCodeGoalProgress
  } catch {
    return null
  }
}

/** How a /goal loop step reads, in the reader's language. */
export type GoalNotice = (progress: PwCodeGoalProgress) => string

/** How a compaction's line reads, in the reader's language; its summary opens under it. */
export interface CompactionNotice {
  command: string
  automatic: string
}

/** How the recap written while the reader was away reads, in their language. */
export type RecapNotice = (recap: string) => string

// The terminal names a finished turn with one of these, picked by when it ended.
export const TURN_VERBS = [
  'baked',
  'brewed',
  'churned',
  'cogitated',
  'cooked',
  'crunched',
  'sauteed',
  'worked',
] as const
export type TurnVerb = (typeof TURN_VERBS)[number]

/** The rest of a session's lines in the reader's language. */
export interface TranscriptWords {
  /** What a continuing /goal step opens to: its goal and why it isn't met; null when it has no reason. */
  goalDetail: (progress: PwCodeGoalProgress) => string | null
  /** The line a turn nobody stopped ends with; `waiting` while it waits on background agents. */
  turnEnd: (turnEnd: PwCodeTurnEnd, verb: TurnVerb, waiting: boolean) => string
  /** The plan file a /plan showed, under the command; `opened` when /plan open put it in an editor. */
  planAnswer: (path: string, opened: boolean) => string
  /** The line a background subagent's or command's report enters the conversation with. */
  deliveryLine: (notice: SubagentNotice) => string
  /** An approval's option that opens the directory it names for the session. */
  allowDirectory: (dir: PwCodeAllowedDirectory) => string
  /** Who wrote a subagent's prompt: the conversation that started it. */
  mainConversation: string
  /** What a skill's /name answers, under the person's message. */
  skillActivated: (activation: SkillActivation) => string
  /** The line a turn a scheduled task started opens with, in place of the person's message. */
  scheduledRun: (run: PwCodeScheduledRun) => string
}

/** A skill the person started with /name, as the session announces it. */
export interface SkillActivation {
  name: string
  /** Where the skill was found; null when the session couldn't say. */
  source: 'project' | 'user' | 'built-in' | null
  /** Its shell commands and allowed tools stay off until /skills trust. */
  untrusted: boolean
  /** The line as the session wrote it. */
  line: string
}

// The line skillActivationFeedback in internal/piko/skill_invocation.go writes.
const SKILL_ACTIVATION =
  /^⚡ activated skill \/(\S+) · (?:(project|user|built-in) skill|unknown source)( · shell and grants disabled until trusted \(\/skills trust \S+\))?$/

function parseSkillActivation(text: string): SkillActivation | null {
  const line = text.trim()
  const match = SKILL_ACTIVATION.exec(line)
  if (!match?.[1]) {
    return null
  }
  return {
    name: match[1],
    source: (match[2] as SkillActivation['source'] | undefined) ?? null,
    untrusted: !!match[3],
    line,
  }
}

/** The /name message a skill's line answers, with the line hung under it; null for any other line. */
function answeredSkillPrompt(
  prompt: ChatMessage | undefined,
  notice: string,
  words: TranscriptWords | undefined
): ChatMessage | null {
  const skill = parseSkillActivation(notice)
  if (
    !skill ||
    prompt?.role !== 'user' ||
    prompt.commandAnswer ||
    invocationName(prompt.content ?? '') !== skill.name
  ) {
    return null
  }
  return {
    ...prompt,
    commandAnswer: {
      text: words ? words.skillActivated(skill) : skill.line,
    },
  }
}

/** A scheduled task's turn opens with a line naming the task, its prompt behind it, not as the person's message. */
function scheduledRunPart(
  run: PwCodeScheduledRun,
  prompt: string,
  words: TranscriptWords | undefined
): MessagePart {
  const detail = prompt.trim()
  return {
    kind: 'notice',
    text:
      words?.scheduledRun(run) ??
      (run.taskId
        ? `✻ Started by scheduled task ${run.taskId}`
        : '✻ Started by a /loop wakeup'),
    ...(detail ? { detail } : {}),
  }
}

function deliveryLine(
  n: SubagentNotice,
  words: TranscriptWords | undefined
): string {
  return words ? words.deliveryLine(n) : subagentDeliveryLine(n)
}

// The daemon's scanner heads a report or a monitor's lines with this when they hold instruction-shaped text (serverapi.ReportScanHeaderPrefix).
const REPORT_SCAN_HEADER = '[pw code: subagent report matched'

/** A delivered notice, with a monitor event's line taken from what its script printed rather than the scanner's header above it. */
function readDelivery(text: string): SubagentNotice | null {
  const n = parseSubagentNotice(text)
  if (!n?.monitor || !n.body.startsWith(REPORT_SCAN_HEADER)) {
    return n
  }
  const nl = n.body.indexOf('\n')
  return {
    ...n,
    preview: nl === -1 ? '' : firstNonEmptyLine(n.body.slice(nl + 1), 100),
  }
}

/** What a delivery's line opens to. A monitor's lines are a script's output, which Markdown would run together, so they go in a code block. */
function deliveryDetail(n: SubagentNotice): string | undefined {
  if (!n.body) {
    return undefined
  }
  if (!n.monitor) {
    return n.body
  }
  const longest = Math.max(
    0,
    ...(n.body.match(/`+/g) ?? []).map(run => run.length)
  )
  const fence = '`'.repeat(Math.max(3, longest + 1))
  return `${fence}\n${n.body}\n${fence}`
}

// The harness's plan file, as permissions.IsPlanFile reads a path.
function isPlanFile(path: string): boolean {
  const slashed = path.replaceAll('\\', '/')
  const base = slashed.slice(slashed.lastIndexOf('/') + 1).toLowerCase()
  if (base === 'plan.md') {
    return true
  }
  return (
    base.endsWith('.md') &&
    (slashed.startsWith('plans/') || slashed.includes('/plans/'))
  )
}

/** An edit to the plan file, whose diff the plan shows anyway, so it stays behind its row as in the terminal. */
function planFileEdit(name: string, argsJSON: string): boolean {
  if (name !== 'EditFile' && name !== 'WriteFile') {
    return false
  }
  try {
    const args: unknown = JSON.parse(argsJSON)
    const path =
      args && typeof args === 'object'
        ? (args as Record<string, unknown>)['path']
        : undefined
    return typeof path === 'string' && isPlanFile(path)
  } catch {
    return false
  }
}

/** The verb the terminal picks for a turn, so the same turn reads the same in both. */
export function turnVerb(endedAt: string): TurnVerb {
  return TURN_VERBS[fnv32a(goUtcTime(endedAt)) % TURN_VERBS.length] ?? 'worked'
}

// The time as Go's RFC3339Nano writes it in UTC, which is what the terminal hashes;
// the wire has the same fraction, in the daemon's own zone.
function goUtcTime(wire: string): string {
  const m = /^(.*?:\d{2})(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.exec(wire)
  if (!m) {
    return wire
  }
  const utc = DateTime.fromISO(`${m[1]}${m[3]}`, { setZone: true }).toUTC()
  const fraction = (m[2] ?? '').replace(/0+$/, '').replace(/\.$/, '')
  return `${utc.toFormat("yyyy-MM-dd'T'HH:mm:ss")}${fraction}Z`
}

function fnv32a(text: string): number {
  let hash = 0x811c9dc5
  for (const byte of new TextEncoder().encode(text)) {
    hash ^= byte
    hash = Math.imul(hash, 0x01000193) >>> 0
  }
  return hash
}

/** A loop stopped with nothing to report files nothing in the terminal, and
 *  nothing here. */
function goalText(
  p: PwCodeGoalProgress | null | undefined,
  goalNotice: GoalNotice | undefined
): string | null {
  if (!p || !goalNotice || (!p.err && p.outcome === 'stopped')) {
    return null
  }
  return goalNotice(p)
}

function recapText(
  recap: string | undefined,
  recapNotice: RecapNotice | undefined
): string | null {
  return recap && recapNotice ? recapNotice(recap) : null
}

// The turn's own frames, which always name a reply, and leave it out when it is the one the feed named last.
const ELIDES_REPLY = new Set([
  'chunk',
  'reasoning',
  'retract',
  'tool_start',
  'tool_end',
])

function inFeedReply(
  state: TranscriptState,
  frame: PwCodeStreamEvent
): PwCodeStreamEvent {
  return !frame.id &&
    !frame.replyId &&
    state.feedReply &&
    ELIDES_REPLY.has(frame.type)
    ? { ...frame, replyId: state.feedReply }
    : frame
}

/** Where reply `replyId` is drawn: the streaming row, a finished row's index, or null for none yet; no id means streaming. */
function replyRow(
  state: TranscriptState,
  replyId: string | undefined
): 'streaming' | number | null {
  const id = named('a', replyId)
  if (!id || state.streaming?.id === id) {
    return 'streaming'
  }
  const at = state.messages.findLastIndex(m => m.id === id)
  return at === -1 ? null : at
}

function withPart(message: ChatMessage, part: MessagePart): ChatMessage {
  return { ...message, parts: [...(message.parts ?? []), part] }
}

/** A row a frame adds to holds more of the history than the read that placed it, so it has no place there until the next read. */
function grown(
  message: TranscriptMessage,
  parts: MessagePart[]
): TranscriptMessage {
  const { historyIndex: _, ...rest } = message
  return { ...rest, parts }
}

/** A reply no row holds yet begins below everything drawn so far, the reply streaming and the notes handed over included. */
function beginReply(
  state: TranscriptState,
  replyId: string | undefined,
  parts: MessagePart[]
): TranscriptState {
  return {
    ...placeNotes(state),
    streaming: assistantMessage(parts, named('a', replyId)),
    turnPartsFrom: undefined,
  }
}

/** A line goes on its reply's row, opening one if none holds it yet; with no reply named it joins the reply drawn last. */
function appendNotice(
  state: TranscriptState,
  replyId: string | undefined,
  notice: MessagePart
): TranscriptState {
  const row = replyRow(state, replyId)
  if (row === null) {
    const begun = beginReply(state, replyId, [notice])
    return state.turnEnded ? placeNotes(begun) : begun
  }
  if (typeof row === 'number') {
    return {
      ...state,
      messages: state.messages.map((m, i) =>
        i === row ? grown(m, [...(m.parts ?? []), notice]) : m
      ),
    }
  }
  if (state.streaming) {
    return { ...state, streaming: withPart(state.streaming, notice) }
  }
  const last = state.messages.at(-1)
  return last?.role === 'assistant'
    ? {
        ...state,
        messages: [
          ...state.messages.slice(0, -1),
          grown(last, [...(last.parts ?? []), notice]),
        ],
      }
    : { ...state, messages: [...state.messages, assistantMessage([notice])] }
}

type NoticePart = Extract<MessagePart, { kind: 'notice' | 'warning' | 'error' }>

/** The line a turn ends with. One that waits on no agent is marked, so the
 *  background commands still running can be noted on it. */
function turnEndLine(text: string, waiting: boolean): MessagePart {
  const line: NoticePart & { turnEnd?: true } = { kind: 'notice', text }
  if (!waiting) {
    line.turnEnd = true
  }
  return line
}

/** The conversation's messages, with `note` applied to the last turn's line
 *  while nothing came after it; the same array when there is nothing to note. */
export function noteOnLastTurnEnd(
  messages: ChatMessage[],
  note: ((line: string) => string) | null
): ChatMessage[] {
  const last = messages.at(-1)
  const parts = last?.parts ?? []
  const line = parts.at(-1)
  if (
    !note ||
    !last ||
    last.role !== 'assistant' ||
    line?.kind !== 'notice' ||
    !('turnEnd' in line)
  ) {
    return messages
  }
  return [
    ...messages.slice(0, -1),
    {
      ...last,
      parts: [...parts.slice(0, -1), { ...line, text: note(line.text) }],
    },
  ]
}

/** The session files its notice above the reply still streaming, which reaches the history when it ends. One the turn
 *  has written nothing after is no part of it, so a stop that hands the turn's prompt back leaves it, as the machine does. */
function placeSessionNotice(
  state: TranscriptState,
  replyId: string | undefined,
  text: string,
  kind: 'notice' | 'warning'
): TranscriptState {
  const line: MessagePart = { kind, text }
  const row = replyRow(state, replyId)
  if (row === null && !state.turnEnded) {
    return { ...beginReply(state, replyId, [line]), turnPartsFrom: 1 }
  }
  if (!state.streaming || row !== 'streaming') {
    return appendNotice(state, replyId, line)
  }
  const parts = state.streaming.parts ?? []
  const from = state.turnPartsFrom ?? 0
  return {
    ...state,
    streaming: {
      ...state.streaming,
      parts: aboveWords(parts, from, line),
    },
    ...(parts.length === from ? { turnPartsFrom: from + 1 } : {}),
  }
}

/** `part` goes ahead of the words and thought still streaming from `from` on, which the history records after it. */
function aboveWords(
  parts: MessagePart[],
  from: number | undefined,
  part: MessagePart
): MessagePart[] {
  let at = parts.length
  while (
    at > (from ?? 0) &&
    ['text', 'reasoning'].includes(parts[at - 1]?.kind ?? '')
  ) {
    at--
  }
  return [...parts.slice(0, at), part, ...parts.slice(at)]
}

/** A continuing step opens to its goal and why it isn't met, as the terminal's does; other steps say all there is. */
function goalDetail(
  p: PwCodeGoalProgress | null | undefined,
  words: TranscriptWords | undefined
): string | null {
  if (
    !p ||
    !words ||
    p.outcome === 'achieved' ||
    p.err ||
    p.resumeAt ||
    !p.reason?.trim()
  ) {
    return null
  }
  return words.goalDetail(p)
}

const SUBAGENT_EVENTS = new Set([
  'subagent_start',
  'subagent_action',
  'subagent_end',
])

const DECIDED_KEPT = 200

/** Keeps the auto-reviewer's reviews under way for whoever asked: a review
 *  start adds its call, and a verdict, or a review the turn cut short, takes
 *  it away. */
function trackReview(
  state: TranscriptState,
  ev: PwCodeStreamEvent
): TranscriptState {
  const d = ev.decision
  if (
    !d?.callId ||
    (ev.type !== 'decision' && ev.type !== 'subagent_decision')
  ) {
    return state
  }
  const scope = ev.type === 'subagent_decision' ? (ev.id ?? '') : ''
  const reviews = state.reviews ?? {}
  const under = reviews[scope] ?? []
  const decided = state.decided ?? []
  if (d.status === 'reviewing') {
    // A subagent's verdict goes out at once, while its start can wait in the turn's buffer.
    if (decided.includes(d.callId) || under.includes(d.callId)) {
      return state
    }
    return { ...state, reviews: { ...reviews, [scope]: [...under, d.callId] } }
  }
  return {
    ...state,
    reviews: { ...reviews, [scope]: under.filter(id => id !== d.callId) },
    decided: [...decided, d.callId].slice(-DECIDED_KEPT),
  }
}

/** How many of the main conversation's calls the auto-reviewer is deciding on. */
export function reviewingCount(state: TranscriptState | null): number {
  return state?.reviews?.['']?.length ?? 0
}

/** Shows a subagent's reviews on its card, wherever its turn left it. */
function showReviews(state: TranscriptState, id: string): TranscriptState {
  const count = state.reviews?.[id]?.length ?? 0
  const update = (m: ChatMessage): ChatMessage =>
    m.parts?.some(p => p.kind === 'subagent' && p.id === id)
      ? {
          ...m,
          parts: applyPartDelta(m.parts ?? [], {
            type: 'subagent_reviewing',
            id,
            count,
          }),
        }
      : m
  return {
    ...state,
    messages: state.messages.map(update),
    streaming: state.streaming ? update(state.streaming) : null,
  }
}

/** Whether history drew the launch `ev`'s run began with. */
function launchDrawn(state: TranscriptState, ev: PwCodeStreamEvent): boolean {
  const launch = (p: MessagePart) => {
    if (p.kind !== 'subagent') {
      return false
    }
    const { callId, launched }: DrawnSubagent = p
    return !!launched && launched === ev.id && callId === ev.callId
  }
  return (
    !!state.streaming?.parts?.some(launch) ||
    state.messages.some(m => m.parts?.some(launch))
  )
}

/** The first live frame naming the call of a card drawn from history gives the card its subagent's id. */
function nameDrawnSubagent(
  state: TranscriptState,
  ev: PwCodeStreamEvent
): TranscriptState {
  const { id, callId } = ev
  if (!SUBAGENT_EVENTS.has(ev.type) || !id || !callId) {
    return state
  }
  const waits = (p: MessagePart) =>
    p.kind === 'subagent' &&
    p.status === 'running' &&
    !p.background &&
    (p as DrawnSubagent).callId === callId
  const name = (m: ChatMessage): ChatMessage => {
    const parts = m.parts ?? []
    const at = parts.findLastIndex(waits)
    return {
      ...m,
      parts: parts.map((p, i) => {
        if (i !== at || p.kind !== 'subagent') {
          return p
        }
        const { callId: _named, ...card }: DrawnSubagent = p
        return { ...card, id }
      }),
    }
  }
  if (state.streaming?.parts?.some(waits)) {
    return { ...state, streaming: name(state.streaming) }
  }
  const row = state.messages.findLastIndex(m => m.parts?.some(waits))
  return row === -1
    ? state
    : {
        ...state,
        messages: state.messages.map((m, i) => (i === row ? name(m) : m)),
      }
}

/** Moved to the background, a running subagent starts again under the same id: its card becomes the launch a read of
 *  the history draws. Any other start leaves the card as it is. */
function startedAgain(
  parts: MessagePart[],
  ev: PwCodeStreamEvent
): MessagePart[] {
  return parts.map(p =>
    ev.background &&
    p.kind === 'subagent' &&
    p.id === ev.id &&
    p.status === 'running'
      ? { ...p, background: true }
      : p
  )
}

/** A subagent can outlive the turn that started it, and its later frames
 *  update its card where that turn left it rather than open a new turn. */
function applyToSettledSubagent(
  state: TranscriptState,
  ev: PwCodeStreamEvent
): TranscriptState | null {
  if (!SUBAGENT_EVENTS.has(ev.type) || !ev.id) {
    return null
  }
  const showsAgent = (m: ChatMessage) =>
    !!m.parts?.some(p => p.kind === 'subagent' && p.id === ev.id)
  const starts = ev.type === 'subagent_start'
  if (state.streaming && showsAgent(state.streaming)) {
    if (!starts) {
      return null
    }
    const parts = startedAgain(state.streaming.parts ?? [], ev)
    return { ...state, streaming: { ...state.streaming, parts } }
  }
  const idx = state.messages.findLastIndex(showsAgent)
  const message = state.messages[idx]
  if (!message) {
    return null
  }
  const parts = starts
    ? startedAgain(message.parts ?? [], ev)
    : applyPartEvent(message.parts ?? [], ev)
  return parts
    ? {
        ...state,
        messages: state.messages.map((m, i) =>
          i === idx ? { ...m, parts } : m
        ),
      }
    : null
}

// Frames that end a thought by putting something else in the transcript.
const ENDS_THOUGHT = new Set([
  'chunk',
  'tool_start',
  'subagent_start',
  'approval_request',
  'notice',
  'warning',
  'error',
  'done',
  'user_message',
  'turn_start',
])

/** Times a thought from when its model step began until something else arrives, as the terminal does. */
function timeThought(
  state: TranscriptState,
  ev: PwCodeStreamEvent,
  now: () => string
): TranscriptState {
  const last = state.streaming?.parts?.at(-1)
  if (ev.type === 'reasoning') {
    return last?.kind === 'reasoning'
      ? state
      : { ...state, thoughtStartedAt: state.stepStartedAt ?? now() }
  }
  if (ev.type === 'tool_end') {
    return { ...state, stepStartedAt: now() }
  }
  if (!ENDS_THOUGHT.has(ev.type)) {
    return state
  }
  const at = now()
  const opensStep = ev.type === 'user_message' || ev.type === 'turn_start'
  if (
    !state.streaming ||
    last?.kind !== 'reasoning' ||
    !state.thoughtStartedAt
  ) {
    return opensStep
      ? { ...state, stepStartedAt: at, thoughtStartedAt: null }
      : state
  }
  const durationMs = Math.max(
    0,
    DateTime.fromISO(at)
      .diff(DateTime.fromISO(state.thoughtStartedAt))
      .as('milliseconds')
  )
  return {
    ...state,
    streaming: {
      ...state.streaming,
      parts: [
        ...(state.streaming.parts ?? []).slice(0, -1),
        { ...last, durationMs },
      ],
    },
    thoughtStartedAt: null,
    stepStartedAt: at,
  }
}

/** When a turn the machine says is starting began: at the send, for one this
 *  window already shows running with nothing said since, or now. */
function turnBegan(state: TranscriptState, now: () => string): string {
  const waiting =
    !state.turnEnded &&
    !state.streaming &&
    state.messages.at(-1)?.role === 'user'
  return (waiting && state.turnStartedAt) || now()
}

function finishTurn(state: TranscriptState): TranscriptState {
  const done = state.streaming
    ? {
        ...state,
        streaming: {
          ...state.streaming,
          parts: finalizeParts(state.streaming.parts ?? []),
        },
      }
    : state
  const { '': _ended, ...children } = state.reviews ?? {}
  return {
    ...placeNotes(done),
    turnEnded: true,
    turnStartedAt: null,
    opening: null,
    waitingForUsageLimit: false,
    usageLimitResumeAt: null,
    // The turn's reviews end with it; a background subagent's go on.
    reviews: children,
    turnPartsFrom: undefined,
  }
}

/** Where the model speaks after being handed a note, the note joins the
 *  transcript ahead of what it says. */
function placeNotes(state: TranscriptState): TranscriptState {
  return {
    ...state,
    messages: [
      ...state.messages,
      ...(state.streaming ? [state.streaming] : []),
      ...state.notes,
    ],
    notes: [],
    streaming: null,
    turnPartsFrom: undefined,
  }
}

/** A call a person's answer holds hasn't begun to run, so its run's line shows no time for it, as the terminal's doesn't. */
function holdCall(
  parts: MessagePart[],
  callId: string | undefined
): MessagePart[] {
  return parts.map(p => {
    if (p.kind !== 'tool_call' || !callId || p.id !== callId) {
      return p
    }
    const { startedAt: _held, ...call } = p
    return call
  })
}

/** Answered, the call it held runs from when the answer came. */
function restartHeldCall(
  state: TranscriptState,
  approvalId: string,
  at: string
): TranscriptState {
  const parts = state.streaming?.parts ?? []
  const callId = parts.find(
    (p): p is ApprovalPart => p.kind === 'approval' && p.id === approvalId
  )?.toolCallId
  if (!state.streaming || !callId) {
    return state
  }
  return {
    ...state,
    streaming: {
      ...state.streaming,
      parts: parts.map(p =>
        p.kind === 'tool_call' && p.id === callId && p.status === 'running'
          ? { ...p, startedAt: at }
          : p
      ),
    },
  }
}

function onlyAnsweredApprovals(message: ChatMessage | null): boolean {
  const parts = message?.parts ?? []
  return (
    parts.length > 0 && parts.every(p => p.kind === 'approval' && p.resolved)
  )
}

const OUTPUT_EVENTS = new Set(['chunk', 'reasoning', 'approval_request'])

// Frames a running turn draws in its reply; the reply drawn last streams again for them.
const TURN_CONTENT = new Set([
  'chunk',
  'reasoning',
  'retract',
  'tool_start',
  'tool_end',
  'subagent_start',
  'error',
  'done',
])

/** The reply drawn last streams again, its parts so far kept from what the turn writes and takes back. */
function streamAgain(state: TranscriptState): TranscriptState {
  const last = state.messages.at(-1)
  return last
    ? {
        ...state,
        messages: state.messages.slice(0, -1),
        streaming: grown(last, last.parts ?? []),
        turnPartsFrom: last.parts?.length ?? 0,
      }
    : state
}

/** A hidden tool draws nothing, so a note placed there leaves the turn idle. */
function speaks(ev: PwCodeStreamEvent): boolean {
  if (ev.type === 'tool_start') {
    return !hiddenTranscriptTool(ev.name ?? '')
  }
  return OUTPUT_EVENTS.has(ev.type)
}

// The daemon's word, when an interrupt drops the turns waiting behind it.
const DISCARDED_QUEUE = /^interrupted: discarded \d+ queued message/

/** By id when the send is known: the daemon echoes an MCP prompt expanded. */
function takeOwn(
  list: ChatMessage[],
  id: string | undefined,
  text: string
): [ChatMessage | undefined, ChatMessage[]] {
  const idx = list.findIndex(m => (id ? m.id === id : m.content === text))
  return idx === -1
    ? [undefined, list]
    : [list[idx], list.filter((_, i) => i !== idx)]
}

/** An own message's echo stands in for the copy held until its turn began. */
function takeQueued(
  state: TranscriptState,
  id: string | undefined,
  text: string
): TranscriptState {
  const [message, queued] = takeOwn(state.queued, id, text)
  return message
    ? { ...state, messages: [...state.messages, message], queued }
    : state
}

/** A read that already holds the echoed message keeps its own copy. */
function nameOwn(
  state: TranscriptState,
  list: 'messages' | 'notes',
  local: string,
  messageId: string | undefined
): TranscriptState {
  const name = named('u', messageId)
  // A new session's first prompt is echoed onto the row a read drew of it, already under its name.
  if (!name || name === local || !state[list].some(m => m.id === local)) {
    return state
  }
  const held = holds(state, name)
  return withSentRows(
    {
      ...state,
      [list]: held
        ? state[list].filter(m => m.id !== local)
        : state[list].map(m => (m.id === local ? { ...m, id: name } : m)),
    },
    withEchoed(state, local, name)
  )
}

/** Has each message this window sent keep the row it was sent in, under
 *  whatever name an echo or a read holds it by now. */
export function withSentRows(
  state: TranscriptState,
  echoed: NonNullable<TranscriptState['echoed']>
): TranscriptState {
  const sentAs = new Map(
    Object.entries(echoed).map(([local, name]) => [name, local])
  )
  const kept = <M extends TranscriptMessage>(messages: M[]): M[] =>
    messages.some(m => sentAs.has(m.id) && !m.rowId)
      ? messages.map(m => {
          const rowId = sentAs.get(m.id)
          return rowId && !m.rowId ? { ...m, rowId } : m
        })
      : messages
  return {
    ...state,
    messages: kept(state.messages),
    notes: kept(state.notes),
    echoed,
  }
}

/** The echo also says how each of the message's pastes was sent. */
function takeEcho(
  state: TranscriptState,
  id: string | undefined,
  ev: PwCodeStreamEvent,
  imageUrl: ImageUrl | undefined
): TranscriptState {
  const placed = takeQueued(state, id, ev.content ?? '')
  const sent = {
    ...placed,
    messages: withSentPastesAndImages(placed.messages, ev, id, imageUrl),
  }
  return id ? nameOwn(sent, 'messages', id, ev.messageId) : sent
}

/** A handed-over note leaves the steered list, or arrives from another window. */
function noteHandedOver(
  state: TranscriptState,
  id: string | undefined,
  ev: PwCodeStreamEvent,
  imageUrl: ImageUrl | undefined
): TranscriptState {
  const text = ev.content ?? ''
  const [note, steered] =
    ev.noteId && !id
      ? [undefined, state.steered]
      : takeOwn(state.steered, id, text)
  if (note) {
    const handed = {
      ...state,
      steered,
      notes: withSentPastesAndImages(
        [...state.notes, note],
        ev,
        note.id,
        imageUrl
      ),
    }
    return nameOwn(handed, 'notes', note.id, ev.messageId)
  }
  const name = named('u', ev.messageId)
  // A read taken after the note was handed over already holds it.
  if (name && holds(state, name)) {
    return { ...state, steered }
  }
  return {
    ...state,
    steered,
    notes: [
      ...state.notes,
      userMessage(text, undefined, name, ev.pastes, ev.images, imageUrl),
    ],
  }
}

/** Where prompt `before` is drawn; what the session records ahead of it goes above, though its echo came first. */
function promptAt(state: TranscriptState, before: string): number {
  const prompt = state.messages.findIndex(m => m.id === named('u', before))
  if (prompt !== -1) {
    return prompt
  }
  return state.streaming?.id === named('a', before) ? state.messages.length : -1
}

function leadOff(
  state: TranscriptState,
  from: number,
  before: string
): TranscriptState {
  const leading = state.notes.slice(from)
  const at = promptAt(state, before)
  if (leading.length === 0 || at === -1) {
    return state
  }
  return {
    ...state,
    notes: state.notes.slice(0, from),
    messages: [
      ...state.messages.slice(0, at),
      ...leading,
      ...state.messages.slice(at),
    ],
  }
}

/** A reply no row holds yet, recorded ahead of a prompt already drawn, goes above it; null with the prompt not drawn. */
function replyBefore(
  state: TranscriptState,
  replyId: string | undefined,
  before: string,
  parts: MessagePart[]
): TranscriptState | null {
  const at = promptAt(state, before)
  return at === -1
    ? null
    : {
        ...state,
        messages: [
          ...state.messages.slice(0, at),
          assistantMessage(parts, named('a', replyId)),
          ...state.messages.slice(at),
        ],
      }
}

/** A reply recorded ahead of a prompt already drawn goes above it, unless its row is drawn already. */
function leadReply(
  state: TranscriptState,
  replyId: string | undefined,
  before: string,
  notice: MessagePart
): TranscriptState {
  return (
    (replyRow(state, replyId) === null &&
      replyBefore(state, replyId, before, [notice])) ||
    appendNotice(state, replyId, notice)
  )
}

function nowIso(): string {
  return DateTime.now().toISO()
}

/** Out-of-band frames are classified before seq dedupe, as the TUI does. */
export function applyStreamEvent(
  state: TranscriptState,
  frame: PwCodeStreamEvent,
  options: {
    ownTurnIds?: ReadonlySet<string>
    ownTexts?: ReadonlySet<string>
    /** The clock a turn opened by a frame is dated with. */
    now?: () => string
    /** The session this transcript shows, to tell its own start in the feed. */
    sessionId?: string | undefined
    /** The own message this user_message or user_note echoes, when known. */
    echoOf?: string | undefined
    goalNotice?: GoalNotice | undefined
    recapNotice?: RecapNotice | undefined
    words?: TranscriptWords | undefined
    imageUrl?: ImageUrl | undefined
  } = {}
): { state: TranscriptState; effects: StreamEffect[] } {
  const ev = inFeedReply(state, frame)
  const now = options.now ?? nowIso
  // A cleared session's feed carries the conversation it replaced, up to the
  // frame that names this session; the transcript starts there.
  if (
    ev.type === 'cleared' &&
    options.sessionId &&
    ev.newId === options.sessionId &&
    ev.seq > state.cursor
  ) {
    return {
      state: {
        ...state,
        messages: [],
        streaming: null,
        seededTerminal: null,
        turnEnded: true,
        turnStartedAt: null,
        waitingForUsageLimit: false,
        usageLimitResumeAt: null,
        cursor: ev.seq,
        todos: [],
        turnPartsFrom: undefined,
      },
      effects: [],
    }
  }
  if (ev.type === 'replay_truncated') {
    return {
      state: { ...state, cursor: Math.max(state.cursor, ev.seq) },
      effects: [{ type: 'refetch' }],
    }
  }
  // An older clear replayed ahead of this session's start points at a
  // conversation already left behind; following it would bounce the page back.
  if (
    ev.type === 'cleared' &&
    ev.seq <= (state.seededSeq ?? 0) &&
    ev.newId !== options.sessionId
  ) {
    return {
      state: { ...state, cursor: Math.max(state.cursor, ev.seq) },
      effects: [],
    }
  }
  if (ev.seq === 0) {
    const transient =
      ev.type === 'notice' || ev.type === 'warning'
        ? [
            {
              type: 'notice' as const,
              text: ev.content ?? '',
              warn: ev.type === 'warning',
            },
          ]
        : []
    return { state, effects: transient }
  }
  if (ev.seq <= state.cursor) {
    return { state, effects: [] }
  }
  // Another window is driving a subagent; the page shows only the main conversation.
  if (ev.id && !ev.type.startsWith('subagent_')) {
    return { state: { ...state, cursor: ev.seq }, effects: [] }
  }
  // The args carry the whole list, so it need not wait for the call's result.
  const todos =
    ev.type === 'tool_start' && ev.name === 'TodoWrite'
      ? pinnedTodos(ev.args ?? '')
      : null
  let next: TranscriptState = {
    ...state,
    cursor: ev.seq,
    feedReply: ev.id ? state.feedReply : (ev.replyId ?? state.feedReply),
    ...(ev.turnEnd ? { turnEndSeq: ev.seq } : {}),
    ...(todos ? { todos } : {}),
  }
  if (next.notes.length > 0 && speaks(ev)) {
    next = placeNotes(next)
  }
  if (ev.type === 'notice' && DISCARDED_QUEUE.test(ev.content ?? '')) {
    next = { ...next, queued: [] }
  }

  // The snapshot can include the recorded failure before the feed stamps its closing error.
  const lastMessage = next.streaming ?? next.messages.at(-1)
  const lastPart = lastMessage?.parts?.at(-1)
  if (
    ev.type === 'error' &&
    next.seededTerminal &&
    ev.turnId === next.seededTerminal.turnId &&
    lastPart === next.seededTerminal.part &&
    next.notes.length === 0 &&
    lastMessage?.role === 'assistant' &&
    (stoppedTurn(ev)
      ? lastPart?.kind === 'notice' && lastPart.text === INTERRUPTED_NOTICE
      : lastPart?.kind === 'error' && lastPart.text === (ev.content ?? ''))
  ) {
    return {
      state: {
        ...finishTurn(next),
        seededTerminal: null,
        turnEnded: true,
        turnStartedAt: null,
      },
      effects: [],
    }
  }
  if (
    ev.type === 'error' ||
    ev.type === 'done' ||
    ev.type === 'user_message' ||
    ev.type === 'user_note' ||
    ev.type === 'tool_start' ||
    ev.type === 'subagent_start' ||
    speaks(ev)
  ) {
    next = { ...next, seededTerminal: null }
  }

  next = trackReview(next, ev)
  if (ev.type === 'subagent_end' && ev.id && next.reviews?.[ev.id]) {
    const { [ev.id]: _ended, ...rest } = next.reviews
    next = { ...next, reviews: rest }
  }
  if (ev.type === 'subagent_decision') {
    return {
      state: showReviews(next, ev.id ?? ''),
      effects: [],
    }
  }
  // A launch drawn from history shows no more of its run than its name.
  if (SUBAGENT_EVENTS.has(ev.type) && ev.callId && launchDrawn(next, ev)) {
    return { state: next, effects: [] }
  }
  next = nameDrawnSubagent(next, ev)
  const settled = applyToSettledSubagent(next, ev)
  if (settled) {
    return { state: settled, effects: [] }
  }
  next = timeThought(next, ev, now)

  // A skill's line can follow its turn's first reply, which streams apart from the prompt it answers.
  if (ev.type === 'notice') {
    const answered = answeredSkillPrompt(
      next.messages.at(-1),
      ev.content ?? '',
      options.words
    )
    if (answered) {
      return {
        state: {
          ...next,
          messages: [...next.messages.slice(0, -1), answered],
        },
        effects: [],
      }
    }
  }

  let row = replyRow(next, ev.replyId)
  if (
    next.streaming === null &&
    row === next.messages.length - 1 &&
    !next.turnEnded &&
    TURN_CONTENT.has(ev.type)
  ) {
    next = streamAgain(next)
    row = 'streaming'
  }
  const into =
    row === 'streaming'
      ? next.streaming
      : row === null
        ? null
        : (next.messages[row] ?? null)
  const before = into?.parts ?? []
  const from =
    row === 'streaming' &&
    (ev.type === 'chunk' || ev.type === 'reasoning' || ev.type === 'retract')
      ? (next.turnPartsFrom ?? 0)
      : 0
  const own = applyPartEvent(
    before.slice(from),
    ev,
    options.imageUrl,
    options.words,
    now
  )
  const parts = own && [...before.slice(0, from), ...own]
  // A frame with nothing to pair to (a tool_end whose call is already closed, a
  // retract with nothing in flight) leaves the parts untouched; opening a turn
  // for it would draw an empty bubble and report an idle session as running.
  if (parts !== null && (into !== null || parts.length > 0)) {
    // A frame that opens a turn after the last one ended dates it; a frame
    // joining a turn the fetch already reported is not when it began.
    const opened = next.streaming === null && next.turnEnded
    if (typeof row === 'number') {
      next = {
        ...next,
        messages: next.messages.map((m, i) =>
          i === row ? grown(m, parts) : m
        ),
      }
    } else {
      // A compaction a turn's first request forced is recorded in the reply it cut, ahead of the turn's prompt.
      const led =
        row === null && ev.before
          ? replyBefore(next, ev.replyId, ev.before, parts)
          : null
      next = {
        ...(led ??
          (row === null
            ? beginReply(next, ev.replyId, parts)
            : {
                ...next,
                streaming: {
                  ...(next.streaming ?? assistantMessage()),
                  parts,
                },
              })),
        turnStartedAt: next.turnStartedAt ?? (opened ? now() : null),
      }
    }
    if (ev.type === 'error') {
      next = finishTurn(next)
    }
    return { state: next, effects: [] }
  }

  switch (ev.type) {
    case 'user_message': {
      // A read taken between a scheduled run's record and its echo already draws it as the turn under way.
      if (
        ev.scheduled &&
        next.streaming !== null &&
        next.streaming.id === named('a', ev.messageId)
      ) {
        next = { ...next, turnEnded: false }
        break
      }
      if (ev.scheduled) {
        const ended = finishTurn(next)
        next = {
          ...ended,
          streaming: assistantMessage(
            [scheduledRunPart(ev.scheduled, ev.content ?? '', options.words)],
            liveId(ended, 'a', ev.messageId)
          ),
          turnEnded: false,
          turnStartedAt: now(),
        }
        break
      }
      // The daemon echoes messages to every watcher, and the echo can beat the
      // response that names the turn, so our own text stands in for the id.
      const ownEcho =
        !!options.echoOf ||
        (!!ev.turnId && !!options.ownTurnIds?.has(ev.turnId)) ||
        (!!ev.content && !!options.ownTexts?.has(ev.content))
      const began = turnBegan(next, now)
      next = finishTurn(next)
      const name = named('u', ev.messageId)
      if (ownEcho) {
        next = takeEcho(next, options.echoOf, ev, options.imageUrl)
      } else if (!name || !holds(next, name)) {
        // A read taken between the prompt's record and its echo already holds it.
        next = {
          ...next,
          messages: [
            ...next.messages,
            userMessage(
              ev.content ?? '',
              undefined,
              name,
              ev.pastes,
              ev.images,
              options.imageUrl
            ),
          ],
        }
      }
      next = { ...next, turnEnded: false, turnStartedAt: began }
      break
    }
    case 'turn_start':
      next = {
        ...finishTurn(next),
        turnEnded: false,
        turnStartedAt: turnBegan(next, now),
      }
      break
    case 'user_note': {
      const handed = noteHandedOver(next, options.echoOf, ev, options.imageUrl)
      next = ev.before ? leadOff(handed, next.notes.length, ev.before) : handed
      break
    }
    case 'approval_resolved':
      if (ev.approvalId) {
        next = restartHeldCall(
          resolveApprovalEverywhere(next, ev.approvalId),
          ev.approvalId,
          ev.at ?? now()
        )
      }
      // A subagent's approval opens a message after this conversation's turn ended; answered, nothing here runs.
      if (next.turnEnded && onlyAnsweredApprovals(next.streaming)) {
        next = finishTurn(next)
      }
      break
    case 'usage_limit_wait':
      next = {
        ...next,
        waitingForUsageLimit: !!ev.content,
        usageLimitResumeAt: (ev.content && ev.resumeAt) || null,
      }
      break
    case 'subagent_delivered': {
      const delivery = readDelivery(ev.notice ?? '')
      if (delivery && !delivery.silent) {
        const detail = deliveryDetail(delivery)
        const notice: MessagePart = {
          kind: 'notice',
          text: deliveryLine(delivery, options.words),
          ...(detail ? { detail } : {}),
        }
        next = ev.before
          ? leadReply(next, ev.replyId, ev.before, notice)
          : appendNotice(next, ev.replyId, notice)
      }
      break
    }
    case 'done': {
      const waiting = (ev.turnEnd?.pendingAgents ?? 0) > 0
      const turnEnd =
        ev.turnEnd && options.words
          ? options.words.turnEnd(
              ev.turnEnd,
              turnVerb(ev.turnEnd.endedAt),
              waiting
            )
          : null
      // The line ends the turn it closes, as the terminal draws it.
      if (turnEnd) {
        next = appendNotice(next, ev.replyId, turnEndLine(turnEnd, waiting))
      }
      next = finishTurn(next)
      // Daemons before user_note took the text without saying where it
      // landed; by the turn's clean end it has been read.
      if (next.steered.length > 0) {
        next = {
          ...next,
          messages: [...next.messages, ...next.steered],
          steered: [],
        }
      }
      break
    }
    case 'goal': {
      const text = goalText(ev.goalProgress, options.goalNotice)
      const detail = goalDetail(ev.goalProgress, options.words)
      if (text) {
        next = appendNotice(next, ev.replyId, {
          kind: 'notice',
          text,
          ...(detail ? { detail } : {}),
        })
      }
      break
    }
    case 'recap': {
      const text = recapText(ev.content, options.recapNotice)
      if (text) {
        next = appendNotice(next, ev.replyId, { kind: 'notice', text })
      }
      break
    }
    case 'notice':
    case 'warning':
      if (ev.recorded) {
        next = placeSessionNotice(next, ev.replyId, ev.content ?? '', ev.type)
      }
      break
    default:
      break
  }
  return { state: next, effects: controlEffects(ev) }
}
