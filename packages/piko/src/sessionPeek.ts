import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useFormatter } from 'use-intl'
import { useCompactAgo } from './ago'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { isMachineDown, type PwCodeMachine } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { sessionImageUrl } from './images'
import {
  useCompactionNotice,
  useGoalNotice,
  useRecapNotice,
  useResumeClock,
  useTranscriptWords,
} from './notices'
import { lastExchange, peekCode, peekText } from './peekText'
import type { PwCodePointedRead } from './pointedReads'
import { isSession, pathBasename, sessionClock, sessionKey } from './session'
import type { OpenSessionRef } from './sessionActions'
import { sessionRowState } from './sessionList'
import { cachedCopyCurrent } from './sessionsApi'
import { initialTranscript } from './transcript'
import { transcriptMessages } from './useConversation'
import { machineHint, sessionLabel } from './wording'

type Session = Schemas['AgentSession']
type SessionDetail = Schemas['AgentSessionDetail']
type Translate = PwCodeTranslator<'agents'>

/** How long the pointer stays on a row before its session is read: a machine
 *  finishes a read it started even when the reader has moved on. */
export const PEEK_READ_MS = 200
/** How long it stays before the peek opens. The list is also how a reader gets
 *  about, and the peek covers what they are reading. */
export const PEEK_OPEN_MS = 500
/** How long a peek outlasts the pointer, which crosses from the row to it. */
export const PEEK_CLOSE_MS = 200
/** How long a pointer that was on its way to the peek stays on another row
 *  before the peek moves to that row. */
export const PEEK_CROSS_MS = 300

/** A few lines of a peek under a name for them. */
export interface PwCodePeekLines {
  label: string
  text: string
  /** A command or a call rather than prose. */
  code: boolean
}

/** What a peek at a session says. */
export interface PwCodeSessionPeekView {
  title: string
  state: string
  /** Its row carries its mark (`sessionMark`), as the peek then does. */
  live: boolean
  tone: ReturnType<typeof sessionRowState>['tone']
  /** How long its turn has run or since it last changed, abbreviated. */
  updated: string
  machine: string | undefined
  /** The branch it works on. */
  branch: string | undefined
  /** The folder it works in, when it is on no branch. */
  directory: string | undefined
  /** What it waits on the reader for, with how many more wait behind it. */
  waiting: (PwCodePeekLines & { more: string | undefined }) | undefined
  prompt: PwCodePeekLines | undefined
  /** The last reply, or while it runs the last thing it said or did, and when
   *  that was read where the session may have moved on since. */
  latest: (PwCodePeekLines & { asOf: string | undefined }) | undefined
  /** Why its last turn failed. */
  failure: PwCodePeekLines | undefined
  /** The conversation is on its way, under this name. */
  loading: string | undefined
  /** Why there is no conversation to show. */
  note: string | undefined
  /** Why the conversation could not be read, for the host to word. */
  error: unknown
}

function waitingLines(
  { approvals }: Session,
  t: Translate
): PwCodeSessionPeekView['waiting'] {
  const [first, ...rest] = approvals ?? []
  if (!first) {
    return undefined
  }
  const more = rest.length
    ? t('peek.moreWaiting', { count: rest.length })
    : undefined
  if (first.kind === 'ask') {
    const question = first.questions?.[0]?.question
    return question
      ? { label: t('peek.asks'), text: peekText(question), code: false, more }
      : undefined
  }
  if (first.kind === 'plan') {
    return first.plan
      ? { label: t('peek.plan'), text: peekText(first.plan), code: false, more }
      : undefined
  }
  const command = first.command || first.tool
  return command
    ? {
        label: t('peek.wantsApproval'),
        text: peekCode(command),
        code: true,
        more,
      }
    : undefined
}

/** What a peek shows: what the list knows at once, then the last exchange
 *  once the session is read. */
export function sessionPeekView({
  session,
  machine,
  read,
  messages,
  t,
  compact,
  resumeClock,
  timeOfDay,
}: {
  session: Session
  machine: PwCodeMachine | undefined
  read: Pick<PwCodePointedRead, 'detail' | 'error' | 'readAt'>
  /** The conversation the read holds, undefined while it has none: one can
   *  hold what neither the last prompt nor reply says, such as an image alone. */
  messages: readonly ChatMessage[] | undefined
  t: Translate
  compact: (iso: string | undefined) => string
  resumeClock: (at: string) => string
  timeOfDay: (at: number) => string
}): PwCodeSessionPeekView {
  const { stateText, tone, live } = sessionRowState(
    session,
    machine,
    t,
    resumeClock
  )
  const { error, readAt } = read
  // What an earlier read answered is no longer where the session stands.
  const detail = error ? undefined : read.detail
  const down = isMachineDown(machine)
  const waiting = down ? undefined : waitingLines(session, t)
  const running = session.status === 'running'
  const { prompt, reply, step } = detail
    ? lastExchange(detail)
    : { prompt: undefined, reply: undefined, step: undefined }
  const latest = running ? (step ?? reply) : reply
  const folder = session.worktree || session.workspace
  const unread = !detail && !error && !down
  return {
    title: sessionLabel(session, t),
    state: stateText,
    live,
    tone,
    updated: sessionClock(session, compact),
    machine: machine?.name,
    branch: session.branch || undefined,
    directory: session.branch || !folder ? undefined : pathBasename(folder),
    waiting,
    prompt: prompt
      ? { label: t('peek.you'), text: prompt, code: false }
      : undefined,
    // What it said on the way to asking is behind what it asks.
    latest:
      latest && !waiting
        ? {
            label: running ? t('peek.latest') : t('peek.reply'),
            text: latest,
            code: running && step !== undefined,
            asOf:
              readAt !== undefined &&
              detail &&
              !cachedCopyCurrent(session, detail)
                ? t('peek.asOf', { time: timeOfDay(readAt) })
                : undefined,
          }
        : undefined,
    failure:
      session.lastError && !running
        ? {
            label: t('peek.failed'),
            text: peekText(session.lastError),
            code: false,
          }
        : undefined,
    loading: unread ? t('peek.loading') : undefined,
    note: down
      ? machineHint(machine, t)?.text
      : detail && !messages && !waiting
        ? t('peek.empty')
        : undefined,
    error: down ? undefined : error,
  }
}

function markWaitingCalls(
  messages: ChatMessage[],
  approvals: SessionDetail['approvals']
): ChatMessage[] {
  const waiting = new Set(approvals?.flatMap(a => a.callId ?? []))
  if (!waiting.size) {
    return messages
  }
  return messages.map(message =>
    message.parts
      ? {
          ...message,
          parts: message.parts.map(part =>
            part.kind === 'tool_call' &&
            part.status === 'running' &&
            waiting.has(part.id)
              ? { ...part, status: 'waiting' as const }
              : part
          ),
        }
      : message
  )
}

/** The conversation as a peek draws it, as far as it was read. What waits on the
 *  reader is left out: an answer given in a peek would settle nothing on the
 *  session's page, and `waiting` says what it is. Its call is marked waiting,
 *  as with no approval under it, it would read as running. */
function usePeekMessages(
  session: Session | undefined,
  detail: SessionDetail | undefined
): ChatMessage[] | undefined {
  const goalNotice = useGoalNotice()
  const compactionNotice = useCompactionNotice()
  const recapNotice = useRecapNotice()
  const words = useTranscriptWords()
  const { machineId, id } = session ?? {}
  return useMemo(() => {
    if (!detail || !machineId || !id) {
      return undefined
    }
    const { all } = transcriptMessages(
      initialTranscript(
        { ...detail, approvals: [] },
        {
          goalNotice,
          compactionNotice,
          recapNotice,
          words,
          imageUrl: ref => sessionImageUrl(machineId, id, ref),
        }
      )
    )
    return all.length ? markWaitingCalls(all, detail.approvals) : undefined
  }, [detail, machineId, id, goalNotice, compactionNotice, recapNotice, words])
}

export interface SessionPeekOptions {
  api: Pick<PwCodeApi, 'usePointedSession'>
  /** The sessions as the list shows them, those of a machine it lost among them. */
  sessions: readonly Session[]
  machineById: ReadonlyMap<string, PwCodeMachine>
  /** The session the reader has open, which there is no peek at. */
  open: OpenSessionRef
  /** Whether the reader asked to save data: a session is then read once its
   *  peek opens rather than while the pointer waits for it. */
  saveData?: (() => boolean) | undefined
}

/** A peek at a session from its row, and what opens and closes it. */
export interface SessionPeek<R> {
  /** The peek to show, at the row it was opened from. */
  shown:
    | {
        session: Session
        row: R
        view: PwCodeSessionPeekView
        /** The conversation itself, for a host that draws it as the session's
         *  page does; undefined until it is read, and while it has none. */
        messages: ChatMessage[] | undefined
        /** The reader asked for it with its key or from the menu, rather than
         *  pointing at the row, so a host says it to a screen reader. */
        asked: boolean
      }
    | undefined
  /** The pointer is over a session's row. The peek opens once it stays, and
   *  moves at once while one is open, unless the pointer is `towardPeek`: on
   *  its way to the open one, as the host tells from where it moves. */
  point: (session: Session, row: R, towardPeek?: boolean) => void
  /** The pointer left the rows or the peek. */
  leave: () => void
  /** The pointer moves toward the peek, which stays open for as long as it does. */
  approach: () => void
  /** The pointer is over the peek, which stays open. */
  hold: () => void
  /** The pointer pressed a row, so its session is about to open. */
  press: (session: Session) => void
  /** Opens the peek at once, or closes the one open at this session. */
  toggle: (session: Session, row: R) => void
  /** Focus moved to a row: a peek already open moves with it. */
  focus: (session: Session, row: R) => void
  /** Focus left the row: a peek the reader asked for goes with it, unless
   *  focus lands on another row. */
  blur: () => void
  close: () => void
}

type Timer = ReturnType<typeof setTimeout> | undefined

/** Lets the reader see where a session stands from its row, without leaving
 *  the one they have open, and has its conversation read by the time they open it. */
export function useSessionPeek<R>({
  api,
  sessions,
  machineById,
  open,
  saveData,
}: SessionPeekOptions): SessionPeek<R> {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const resumeClock = useResumeClock()
  const [at, setAt] = useState<{ key: string; row: R; asked: boolean } | null>(
    null
  )
  const reading = useRef<Timer>(undefined)
  const opening = useRef<Timer>(undefined)
  const closing = useRef<Timer>(undefined)
  // The row the pointer waits on, and the one whose peek it closed without leaving.
  const waiting = useRef<string | undefined>(undefined)
  const dismissed = useRef<string | undefined>(undefined)
  const pointerOn = useRef<string | undefined>(undefined)
  const abandoning = useRef<Timer>(undefined)
  // The peek moved here at once, before its session was read.
  const unread = useRef<string | undefined>(undefined)

  const isOpen = (s: Session) => isSession(s, open.machine, open.sessionId)
  const session = at
    ? sessions.find(s => sessionKey(s) === at.key && !isOpen(s))
    : undefined
  const machine = session && machineById.get(session.machineId)
  const {
    point: read,
    leave: giveUp,
    ...pointed
  } = api.usePointedSession(session)
  const { detail, error, readAt, reading: beingRead } = pointed
  const { compact } = useCompactAgo(!!session)

  // A timer set before the list changed reads the session as it is listed now.
  const listed = useRef({ sessions, machineById, open })
  listed.current = { sessions, machineById, open }
  const readSession = (pointedAt: Session) => {
    clearTimeout(reading.current)
    clearTimeout(abandoning.current)
    unread.current = undefined
    const now = listed.current
    const s =
      now.sessions.find(row => sessionKey(row) === sessionKey(pointedAt)) ??
      pointedAt
    if (
      !isSession(s, now.open.machine, now.open.sessionId) &&
      !isMachineDown(now.machineById.get(s.machineId))
    ) {
      read(s)
    }
  }
  const stopClosing = useCallback(() => {
    clearTimeout(closing.current)
    closing.current = undefined
  }, [])
  const stopWaiting = useCallback(() => {
    clearTimeout(reading.current)
    clearTimeout(opening.current)
    stopClosing()
    waiting.current = undefined
  }, [stopClosing])
  const close = () => {
    stopWaiting()
    setAt(null)
    giveUp()
  }
  const closeSoon = () => {
    stopClosing()
    closing.current = setTimeout(close, PEEK_CLOSE_MS)
  }
  const show = (s: Session, row: R, asked = false) => {
    stopClosing()
    dismissed.current = undefined
    setAt({ key: sessionKey(s), row, asked })
  }
  const openIn = (ms: number, s: Session, row: R) => {
    clearTimeout(opening.current)
    opening.current = setTimeout(() => {
      show(s, row)
      readSession(s)
    }, ms)
  }
  const leave = () => {
    stopWaiting()
    dismissed.current = undefined
    pointerOn.current = undefined
    if (at) {
      closeSoon()
    } else {
      giveUp()
    }
  }
  const moveTo = (
    s: Session,
    row: R,
    { towardPeek = false, asked = false } = {}
  ) => {
    const key = sessionKey(s)
    const crossing = !!at && at.key !== key && towardPeek
    if (key === waiting.current || key === dismissed.current) {
      if (crossing && !isOpen(s) && key === waiting.current) {
        openIn(PEEK_CROSS_MS, s, row)
      }
      return
    }
    if (isOpen(s)) {
      leave()
      waiting.current = key
      return
    }
    dismissed.current = undefined
    stopWaiting()
    waiting.current = key
    if (at?.key === key) {
      // A session that changed section is listed on another row.
      if (at.row !== row) {
        show(s, row, at.asked)
      }
    } else {
      if (at && !crossing) {
        show(s, row, asked)
        unread.current = key
      } else {
        openIn(crossing ? PEEK_CROSS_MS : PEEK_OPEN_MS, s, row)
      }
    }
    if (!crossing && (at || !saveData?.())) {
      reading.current = setTimeout(() => readSession(s), PEEK_READ_MS)
    }
  }

  const gone = at !== null && !session
  const closeRef = useRef(close)
  closeRef.current = close
  useEffect(() => {
    if (gone) {
      closeRef.current()
    }
  }, [gone])
  // What its row says of where it stands. The row of a session at work, here
  // or in another process, moves with every step, and is not read for each.
  const standing =
    session &&
    [
      isMachineDown(machine),
      session.status,
      ...(session.status === 'running' || session.status === 'live_elsewhere'
        ? []
        : [session.messages, session.updatedAt]),
    ].join(' ')
  const seen = useRef<{ key?: string | undefined; standing?: typeof standing }>(
    {}
  )
  // Such as a copy its row moved past.
  const nothingToShow = !!session && !detail && !error && !beingRead
  const outdated = useRef(false)
  const readShown = useRef(() => {})
  readShown.current = () => {
    if (session) {
      readSession(session)
    }
  }
  const key = at?.key
  useEffect(() => {
    const before = seen.current
    seen.current = { key, standing }
    if (before.key !== key) {
      outdated.current = false
      return
    }
    outdated.current ||=
      before.standing !== standing || (nothingToShow && unread.current !== key)
    // A read on its way may have been answered before the change.
    if (outdated.current && !beingRead) {
      outdated.current = false
      readShown.current()
    }
  }, [key, standing, beingRead, nothingToShow])
  useEffect(
    () => () => {
      stopWaiting()
      clearTimeout(abandoning.current)
      giveUp()
    },
    [stopWaiting, giveUp]
  )

  const messages = usePeekMessages(session, error ? undefined : detail)
  const view = useMemo(
    () =>
      session &&
      sessionPeekView({
        session,
        machine,
        read: { detail, error, readAt },
        messages,
        t,
        compact,
        resumeClock,
        timeOfDay: ms => format.dateTime(ms, { timeStyle: 'short' }),
      }),
    [
      session,
      machine,
      detail,
      error,
      readAt,
      messages,
      t,
      compact,
      resumeClock,
      format,
    ]
  )

  return {
    shown:
      at && session && view
        ? { session, row: at.row, view, messages, asked: at.asked }
        : undefined,
    point: (s, row, towardPeek) => {
      pointerOn.current = sessionKey(s)
      moveTo(s, row, { towardPeek })
    },
    leave,
    approach: () => {
      if (closing.current !== undefined) {
        closeSoon()
      }
    },
    hold: () => {
      stopWaiting()
      pointerOn.current = undefined
      if (session && unread.current === at?.key) {
        readSession(session)
      }
    },
    press: s => {
      if (sessionKey(s) !== at?.key) {
        clearTimeout(opening.current)
      }
      readSession(s)
    },
    toggle: (s, row) => {
      const key = sessionKey(s)
      if (at?.key === key) {
        close()
        dismissed.current = pointerOn.current
        return
      }
      if (!isOpen(s)) {
        stopWaiting()
        show(s, row, true)
        readSession(s)
      }
    },
    focus: (s, row) => {
      if (at && at.key !== sessionKey(s)) {
        moveTo(s, row, { asked: at.asked })
      }
    },
    blur: () => {
      if (at?.asked) {
        leave()
      }
    },
    close: () => {
      dismissed.current = pointerOn.current
      stopWaiting()
      setAt(null)
      // The press that closes a peek may be on its row, which goes on to open
      // the session with this read.
      clearTimeout(abandoning.current)
      abandoning.current = setTimeout(giveUp, 0)
    },
  }
}
