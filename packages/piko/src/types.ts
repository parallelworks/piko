// The wire a pw code daemon serves, as far as the transcript reads it. A host
// that types its API from a spec asserts its types extend these.

export type PwCodeSessionStatus =
  'idle' | 'running' | 'awaiting_approval' | 'live_elsewhere'

export type PwCodeHistoryKind =
  | 'user'
  | 'assistant'
  | 'thinking'
  | 'tool_call'
  | 'tool_result'
  | 'notice'
  | 'warning'
  | 'error'
  | 'plan_view'
  | 'goal_view'
  | 'goal_progress'
  | 'turn_end'
  | 'recap'
  | 'compaction'

export interface PwCodePasteView {
  placeholder: string
  id: number
  lines: number
  bytes: number
  inline?: boolean
  text?: string
}

/** How a call that needed an answer was settled, as pw code records it. */
export interface PwCodeToolDecision {
  callId: string
  by: 'user' | 'auto-reviewer'
  username?: string
  status:
    | 'reviewing'
    | 'approved'
    | 'denied'
    | 'timed_out'
    | 'failed'
    | 'aborted'
  note?: string
  rationale?: string
  /** What was decided on, such as the command, in the decider's words. */
  action?: string
  at: string
  answers?: PwCodeAskAnswer[] | null
}

/** One question's answer: the options picked, the user's own words, and their notes on a single-select question. */
export interface PwCodeAskAnswer {
  question?: string
  picked?: string[] | null
  text?: string
  notes?: string
}

export interface PwCodeHistoryItem {
  kind: PwCodeHistoryKind
  text?: string
  turnId?: string
  toolName?: string
  toolArgs?: string
  callId?: string
  decision?: PwCodeToolDecision
  planBody?: string
  fromMain?: boolean
  pastes?: PwCodePasteView[] | null
  images?: PwCodeImage[] | null
  turnEnd?: PwCodeTurnEnd
  /** On an EditFile call: the line its hunk begins on, as a live tool_start carries it. */
  startLine?: number
  /** On a thinking item: how long the thought took, when the session recorded it. */
  durationMs?: number
  /** On a prompt or a steered note: the id its user_message or user_note carried. */
  messageId?: string
  /** The reply the item is drawn in, as the live frames that drew it named it. */
  replyId?: string
  /** On a user item a scheduled task sent rather than a person. */
  scheduled?: PwCodeScheduledRun
}

/** The scheduled task that started a turn; a self-paced loop's wakeup has no taskId. */
export interface PwCodeScheduledRun {
  taskId?: string
}

/** A preview of an image a message carried, base64-encoded; ref names the
 *  full-size image when the daemon can serve it, and originalMime and
 *  originalSize describe that image. Data is empty where the transcript was
 *  read with its previews left to their refs. */
export interface PwCodeImage {
  mime: string
  data: string
  ref?: string
  originalMime?: string
  originalSize?: number
  /** The preview's size in pixels. */
  width?: number
  height?: number
}

/** An image the session saved, sent with the message that names its placeholder. */
export interface PwCodeImageRef {
  placeholder: string
  path: string
  mime: 'image/png' | 'image/jpeg' | 'image/gif' | 'image/webp'
}

export interface PwCodeAskOption {
  label: string
  description?: string
  preview?: string
}

export interface PwCodeAskQuestion {
  question: string
  header?: string
  multiSelect?: boolean
  options?: PwCodeAskOption[] | null
}

export interface PwCodeApprovalRequest {
  id: string
  kind: 'confirm' | 'ask' | 'plan'
  createdAt: string
  agent?: string
  callId?: string
  tool?: string
  command?: string
  mode?: string
  plan?: string
  planPath?: string
  questions?: PwCodeAskQuestion[] | null
  reason?: string
  subagentId?: string
  /** The main conversation's reply the request is drawn in, as its approval_request named it. */
  replyId?: string
  /** The directory "Yes, and allow this directory for the session" would open. */
  allowDir?: PwCodeAllowedDirectory
}

/** A directory open to the file tools besides the working directory; its
 *  scopes name the settings files listing it, none meaning this session only. */
export interface PwCodeAddedDirectory {
  path: string
  scopes?: string[] | null
}

/** A directory an approval opened for the session: only that directory
 *  without `subtree`, and for reading only without `edit`. */
export interface PwCodeAllowedDirectory {
  path: string
  subtree?: boolean
  edit?: boolean
}

/** The settings a session reports on its state frames, as far as a
 *  transcript's host reads them back. */
export interface PwCodeSessionState {
  name?: string
  autoName?: string
  claudeAccount?: string
  antigravityAccount?: string
  model: string
  /** The names to show in place of model IDs; an ID it leaves out has none. */
  modelNames?: Record<string, string>
  /** A level on pw code's scale; empty from a daemon that predates it. */
  effort?: string
  allocation?: string
  permissionMode?: string
  inputTokens?: number
  outputTokens?: number
  /** Pastes up to this size reach the model inline; unset from a daemon that
   *  cannot store pastes. */
  pasteInlineMaxBytes?: number
  goal?: PwCodeGoalStatus
  remoteControl?: boolean
  /** The directories open to the file tools besides the working directory. */
  addDirs?: PwCodeAddedDirectory[] | null
  /** The directories approvals opened for the session. */
  allowedDirs?: PwCodeAllowedDirectory[] | null
  /** The session's directory in the git worktree it moved into; unset while it works where it launched. */
  worktree?: string
  /** Each subagent's own tokens, by its id; one that has used none is left out. */
  subagentUsage?: Record<string, PwCodeSubagentUsage>
  /** How full the live context is; unset from a daemon that predates it. */
  context?: PwCodeContextUsage
}

export interface PwCodeContextUsage {
  tokens: number
  tokensEstimated?: boolean
  /** The window the context fills, the user's compaction cap when lower. */
  limit: number
  limitEstimated?: boolean
  /** The context size at which auto-compaction runs. */
  compactAt: number
}

export interface PwCodeSubagentUsage {
  inputTokens?: number
  outputTokens?: number
  /** Its latest request's input, cached tokens included. */
  latestInputTokens?: number
}

/** Where a session's /goal loop stands; unset when it has no goal. */
export interface PwCodeGoalStatus {
  active?: boolean
  paused?: boolean
  /** An evaluation is in flight, which spends tokens with no turn to show. */
  checking?: boolean
  /** Time spent working toward it when the snapshot was taken; a pause stops it. */
  elapsedMs?: number
}

/** One step of a /goal loop, as the daemon files and announces it. */
export interface PwCodeGoalProgress {
  turns?: number
  condition?: string
  reason?: string
  outcome?: string
  err?: string
  /** Set when the goal is checked again then: once a usage limit resets, or, with err, after an outage failed the check. */
  resumeAt?: string
  /** Set on a check-in: how long the check has waited on background work still running. */
  waitedMs?: number
  elapsedMs?: number
  tokens?: number
}

/** The line a main-conversation turn ends with. */
export interface PwCodeTurnEnd {
  durationMs: number
  endedAt: string
  pendingAgents?: number
}

export interface PwCodeStreamEvent {
  seq: number
  type: string
  agentType?: string
  goalProgress?: PwCodeGoalProgress
  /** On the frame that ends a main-conversation turn nobody stopped. */
  turnEnd?: PwCodeTurnEnd
  approval?: PwCodeApprovalRequest
  approvalId?: string
  args?: string
  callId?: string
  decision?: PwCodeToolDecision
  background?: boolean
  color?: string
  content?: string
  id?: string
  /** On the error that ends a turn someone stopped. */
  interrupted?: boolean
  /** On a notice or warning the session's history also holds. */
  recorded?: boolean
  isError?: boolean
  name?: string
  newId?: string
  result?: string
  startLine?: number
  state?: PwCodeSessionState
  turnId?: string
  /** On user_message and user_note: the id its history item carries too. */
  messageId?: string
  /** On a user_note, a subagent_delivered or an automatic compaction's notice as a turn begins: the messageId of the prompt it is recorded ahead of. */
  before?: string
  /** On a frame drawn in a reply, where it changes: the reply, as its history item names it. */
  replyId?: string
  pastes?: PwCodePasteView[] | null
  images?: PwCodeImage[] | null
  /** On a user_message a scheduled task sent rather than a person. */
  scheduled?: PwCodeScheduledRun
  /** On a user_note: the id steering named the direction by. */
  noteId?: string
  /** On a usage_limit_wait that starts a wait: when the limit resets. */
  resumeAt?: string
  /** On subagent_delivered: the line the main conversation was handed. */
  notice?: string
  /** On command_started: the request id the command was sent with. */
  client?: string
  /** On tool_start and approval_resolved: when the machine sent it, which a replayed frame keeps. */
  at?: string
}

/** A conversation's history, or only the end of it. */
interface PwCodeHistoryEnd {
  history?: PwCodeHistoryItem[] | null
  /** Where history begins in the conversation's whole history, when it is only the end of it. */
  historyStart?: number
  /** The name of the history before historyStart, for reading the pages before it. */
  historyPrefix?: string
  /** What the history before historyStart holds that a reader of the end shows. */
  earlier?:
    | {
        todoArgs?: string
        prompt?: string
        prompts?: string[] | null
        imageSeq?: number
        /** In a subagent's history, a message there is one the main session sent. */
        fromMain?: boolean
      }
    | undefined
}

export interface PwCodeSessionDetail extends PwCodeHistoryEnd {
  status: PwCodeSessionStatus
  historyRevision?: string
  approvals?: PwCodeApprovalRequest[] | null
  lastSeq?: number
  /** The reply the feed named last as of lastSeq; a frame after it that names none is drawn in that reply. */
  replyId?: string
  /** The turn in flight as of lastSeq, cleared with that turn's last frame. */
  turnId?: string
  /** When the running turn began; only the daemon knows for a turn that was
   *  already running when the session was opened. */
  turnStartedAt?: string
  /** The running turn is waiting for a usage limit to reset. */
  waitingForUsageLimit?: boolean
  /** When that usage limit resets. */
  usageLimitResumeAt?: string
  goal?: PwCodeGoalStatus
  addDirs?: PwCodeAddedDirectory[] | null
  allowedDirs?: PwCodeAllowedDirectory[] | null
  context?: PwCodeContextUsage
  /** Messages waiting for turns of their own, in the order they run. */
  queued?: PwCodePendingMessage[] | null
  /** Direction waiting for the running turn's next step. */
  steered?: PwCodePendingMessage[] | null
  withdrawnNoteIds?: string[] | null
}

/** A message the session holds that the model has not been handed yet, as its echo will show it. */
export interface PwCodePendingMessage {
  text: string
  pastes?: PwCodePasteView[] | null
  images?: PwCodeImage[] | null
  /** The uploads `images` show, alike in order, to send again once it is taken back. */
  imageRefs?: { placeholder: string; path: string; mime?: string }[] | null
  /** Takes back a queued message. */
  turnId?: string
  /** Takes back steered direction. */
  noteId?: string
}

/** A subagent's transcript, read at lastSeq of its session's feed. */
export interface PwCodeSubagentDetail extends PwCodeHistoryEnd {
  id: string
  status: 'running' | 'done' | 'failed' | 'stopped'
  /** When its latest run began: the task it was given, or a turn someone prompted on it. */
  startedAt?: string
  withdrawnNoteIds?: string[] | null
  /** The approvals it is waiting on. */
  approvals?: PwCodeApprovalRequest[] | null
  lastSeq?: number
}

/** The body the daemon accepts as the answer to an approval. */
export interface PwCodeApprovalAnswer {
  allowed?: boolean
  allowDir?: boolean
  denyMessage?: string
  /** One per question, its picks, text and notes only: the platform takes free text in just those fields. */
  answers?: Pick<PwCodeAskAnswer, 'picked' | 'text' | 'notes'>[]
  chat?: boolean
}
