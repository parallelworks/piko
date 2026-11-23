import { useCallback, useEffect, useRef, useState } from 'react'
import {
  appendCommand,
  appendOwnMessage,
  appendShellRun,
  appendSteeredMessage,
  appendTurnMessage,
  applyStreamEvent,
  dropMessage,
  initialTranscript,
  markQueued,
  pendingMessages,
  queueOwnMessage,
  resolveApprovalEverywhere,
  type CompactionNotice,
  type GoalNotice,
  type ImageUrl,
  type RecapNotice,
  type TranscriptWords,
  type StreamEffect,
  subagentFrame,
  type TranscriptState,
  turnRunning,
} from './transcript'
import type {
  PwCodeImage,
  PwCodeImageRef,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
} from './types'
import type { MessagePaste } from '@parallelworks/ui/ai/headless'

export type PwCodeSendResult =
  | { turnId?: string | undefined; queued?: boolean | undefined }
  | { error: string }

/** lost: no answer came, so the direction may have reached the turn. id takes
 *  a delivered direction back; older machines name none. */
export type PwCodeSteerResult =
  | { delivered: boolean; id?: string | undefined }
  | { error: string }
  | { lost: string }

export type PwCodeWithdrawResult = { error?: string }

/** A pending message taken back before the model read it, as it was sent. */
export interface PwCodeTakenBack {
  text: string
  pastes?: MessagePaste[] | undefined
  images?: PwCodeImageRef[] | undefined
  previews?: PwCodeImage[] | undefined
}

interface Unechoed {
  text: string
  typed?: string | undefined
  pastes?: MessagePaste[] | undefined
  images?: PwCodeImageRef[] | undefined
  previews?: PwCodeImage[] | undefined
  turnId?: string
  /** Steered into the running turn; its echo is the user_note, not a turn. */
  steered?: boolean
  /** The id the machine named a steered message by, which takes it back. */
  noteId?: string
  /** The first frame seen of the turn it started. */
  placedSeq?: number
}

// Bounds the frames kept for re-applying over a refetch; a turn's frames
// between two snapshots stay far below it.
const MAX_REPLAY_FRAMES = 5000

function keepForSeed(frames: PwCodeStreamEvent[], ev: PwCodeStreamEvent) {
  frames.push(ev)
  if (frames.length > MAX_REPLAY_FRAMES) {
    frames.shift()
  }
}

/** Matches the way the echo is recognised: by turn once the send has named it,
 *  by text before then. */
function echoedSend(
  unechoed: Map<string, Unechoed>,
  ev: PwCodeStreamEvent
): string | undefined {
  if (ev.type !== 'user_message' && ev.type !== 'user_note') {
    return undefined
  }
  const steered = ev.type === 'user_note'
  for (const [localId, sent] of unechoed) {
    if (!!sent.steered !== steered) {
      continue
    }
    const echoed = sent.turnId
      ? sent.turnId === ev.turnId
      : sent.text === ev.content
    if (echoed) {
      return localId
    }
  }
  return undefined
}

/** Discarded, or placed by an older daemon's turn end: no echo is coming. */
function forgetSettled(
  unechoed: Map<string, Unechoed>,
  before: TranscriptState,
  after: TranscriptState
) {
  const count = (s: TranscriptState) =>
    s.notes.length + s.steered.length + s.queued.length
  if (count(after) >= count(before)) {
    return
  }
  const still = new Set(pendingMessages(after).map(m => m.id))
  for (const m of pendingMessages(before)) {
    if (!still.has(m.id)) {
      unechoed.delete(m.id)
    }
  }
}

/** A turn prompted on a subagent echoes no user_message, so its history places
 *  the message: once it reaches the turn's first frame, or ends on the same words. */
function forgetPlaced(
  unechoed: Map<string, Unechoed>,
  detail: PwCodeSessionDetail
) {
  const last = detail.history?.findLast(
    h => h.kind === 'user' && !h.fromMain
  )?.text
  for (const [localId, sent] of unechoed) {
    const reached =
      sent.placedSeq !== undefined && (detail.lastSeq ?? 0) >= sent.placedSeq
    if (!sent.steered && (reached || sent.text === last)) {
      unechoed.delete(localId)
    }
  }
}

interface SendOptions {
  steer?: boolean
  /** What was typed, when the text is what a command resolved it to, such as /plan's prompt; taken back, it returns as typed. */
  typed?: string | undefined
  pastes?: MessagePaste[] | undefined
  images?: PwCodeImageRef[] | undefined
  /** Drawn on the message until its echo brings the daemon's; a note can wait a whole tool call for that. */
  previews?: PwCodeImage[] | undefined
}

/** Holds the live transcript for one session. The host still owns the socket
 *  and the fetch: it feeds events to `onEvent` and posts through `send`. */
export function usePwCodeTranscript({
  sessionId,
  subagent,
  detail,
  send,
  steer,
  withdraw,
  withdrawDirection,
  onEffect,
  goalNotice,
  compactionNotice,
  recapNotice,
  words,
  imageUrl,
}: {
  /** The session shown, so frames from the conversation it cleared are dropped. */
  sessionId?: string | undefined
  /** Shows this subagent's conversation instead of the main one: the frames
   *  are still the session's, and `detail`, `send` and `steer` are the subagent's. */
  subagent?: string | undefined
  detail: PwCodeSessionDetail | undefined
  send: (
    text: string,
    pastes?: MessagePaste[],
    images?: PwCodeImageRef[]
  ) => Promise<PwCodeSendResult>
  /** Hands text to the running turn, as typing into a busy terminal does. */
  steer?: (
    text: string,
    pastes?: MessagePaste[],
    images?: PwCodeImageRef[]
  ) => Promise<PwCodeSteerResult>
  /** Takes back a queued message, by the turn it was accepted as. */
  withdraw?: (turnId: string) => Promise<PwCodeWithdrawResult>
  /** Takes back a steered message by the id steering named it; refused once the model read it. */
  withdrawDirection?: (noteId: string) => Promise<PwCodeWithdrawResult>
  onEffect: (effect: StreamEffect) => void
  goalNotice?: GoalNotice
  compactionNotice?: CompactionNotice
  recapNotice?: RecapNotice
  words?: TranscriptWords
  imageUrl?: ImageUrl
}): {
  transcript: TranscriptState | null
  sending: boolean
  onEvent: (ev: PwCodeStreamEvent) => void
  /** Resolves to the refusal, or null once accepted; `steer: false` queues it. */
  sendMessage: (text: string, options?: SendOptions) => Promise<string | null>
  resolveApproval: (approvalId: string) => void
  noteShellRun: (command: string, output: string) => void
  /** Shows a command as typed while the machine runs it, until the call it
   *  returns: then, `filed`, the record the machine filed of it takes its
   *  place at the next read; otherwise it goes at once. */
  showCommand: (command: string) => (filed: boolean) => void
  /** Pending messages the daemon named a turn or note for can be taken back
   *  until they reach the model. */
  canRemoveQueued: (id: string) => boolean
  /** Resolves to the refusal, or null once the message is gone. */
  removeQueued: (id: string) => Promise<string | null>
  /** Takes back every pending message the machine still holds, with the first
   *  refusal; one the model read meanwhile stays sent. */
  takeBackPending: () => Promise<{
    taken: PwCodeTakenBack[]
    refusal: string | null
  }>
  /** Where a reconnect resumes from: the last seq applied, read outside render. */
  cursor: () => number
} {
  const [transcript, setTranscript] = useState<TranscriptState | null>(null)
  // The socket handler reads the ref outside React's render.
  const transcriptRef = useRef<TranscriptState | null>(null)
  const [sending, setSending] = useState(false)
  // The daemon echoes our own send back, and the echo can beat the response
  // that names the turn, so the text is remembered as well as the id.
  const ownTurnIds = useRef<Set<string>>(new Set())
  const ownTexts = useRef<Set<string>>(new Set())
  const ownSeq = useRef(0)
  // Sends the daemon has not echoed yet, and frames applied since the last
  // snapshot: a refetch answered mid-turn predates both, so seeding from it
  // alone would erase the message just sent and whatever streamed after it.
  const unechoed = useRef<Map<string, Unechoed>>(new Map())
  // Commands still running, which a read taken meanwhile has no record of. As
  // in the terminal, a message sent meanwhile waits for a turn of its own: no
  // model reads a command, so nothing can steer into one.
  const commands = useRef<Map<string, string>>(new Map())
  // The machine says it filed a command before it answers it, so a read the
  // feed asks for then would show the record beside the copy still shown.
  const heldRefetch = useRef(false)
  const appliedSinceSeed = useRef<PwCodeStreamEvent[]>([])
  const sendRef = useRef(send)
  const steerRef = useRef(steer)
  const withdrawRef = useRef(withdraw)
  const withdrawDirectionRef = useRef(withdrawDirection)
  const onEffectRef = useRef(onEffect)
  sendRef.current = send
  steerRef.current = steer
  withdrawRef.current = withdraw
  withdrawDirectionRef.current = withdrawDirection
  onEffectRef.current = onEffect
  const goalNoticeRef = useRef(goalNotice)
  goalNoticeRef.current = goalNotice
  const compactionNoticeRef = useRef(compactionNotice)
  compactionNoticeRef.current = compactionNotice
  const recapNoticeRef = useRef(recapNotice)
  recapNoticeRef.current = recapNotice
  const wordsRef = useRef(words)
  wordsRef.current = words
  const imageUrlRef = useRef(imageUrl)
  imageUrlRef.current = imageUrl

  useEffect(() => {
    if (!detail) {
      return
    }
    // A read from disk (no lastSeq) can predate the session a message adopted
    // since; seeding from it would erase the frames applied after, its echo too.
    const { lastSeq } = detail
    if (lastSeq === undefined && appliedSinceSeed.current.length > 0) {
      appliedSinceSeed.current = []
      onEffectRef.current({ type: 'refetch' })
      return
    }
    if (subagent) {
      forgetPlaced(unechoed.current, detail)
    }
    let next = initialTranscript(detail, {
      goalNotice: goalNoticeRef.current,
      compactionNotice: compactionNoticeRef.current,
      recapNotice: recapNoticeRef.current,
      words: wordsRef.current,
      imageUrl: imageUrlRef.current,
    })
    // No echo in the replay places a message sent to a subagent, so it goes in ahead of its turn's frames.
    if (subagent) {
      for (const [localId, sent] of unechoed.current) {
        if (!sent.steered) {
          const { text, pastes, previews } = sent
          next = appendTurnMessage(next, text, localId, pastes, previews)
        }
      }
    }
    const replay = appliedSinceSeed.current.filter(
      ev => ev.seq > (lastSeq ?? 0)
    )
    appliedSinceSeed.current = replay
    for (const ev of replay) {
      // Replayed without the own-message sets: the seed has no optimistic copy
      // for an echo to stand in for.
      next = applyStreamEvent(next, ev, {
        goalNotice: goalNoticeRef.current,
        recapNotice: recapNoticeRef.current,
        words: wordsRef.current,
        imageUrl: imageUrlRef.current,
      }).state
    }
    for (const [localId, sent] of unechoed.current) {
      const { text, pastes, previews, steered } = sent
      if (steered) {
        next = appendSteeredMessage(next, text, localId, pastes, previews)
      } else if (!subagent) {
        const append =
          commands.current.size > 0 ? queueOwnMessage : appendOwnMessage
        next = append(next, text, localId, pastes, previews)
      }
    }
    for (const [localId, command] of commands.current) {
      next = appendCommand(next, command, localId)
    }
    // A refetch can report a lastSeq behind frames already applied; resuming
    // from it would replay them.
    const cursor = Math.max(next.cursor, transcriptRef.current?.cursor ?? 0)
    next = cursor === next.cursor ? next : { ...next, cursor }
    transcriptRef.current = next
    setTranscript(next)
  }, [detail, subagent])

  const apply = useCallback(
    (change: (state: TranscriptState) => TranscriptState) => {
      const current = transcriptRef.current
      if (!current) {
        return
      }
      const next = change(current)
      transcriptRef.current = next
      setTranscript(next)
    },
    []
  )

  const onEvent = useCallback(
    (frame: PwCodeStreamEvent) => {
      const ev = subagent ? subagentFrame(frame, subagent) : frame
      if (ev === 'refetch') {
        onEffectRef.current({ type: 'refetch' })
        return
      }
      if (!ev) {
        return
      }
      const current = transcriptRef.current
      if (!current) {
        // The session's feed is already open when a subagent's page loads; the seed replays what it predates.
        if (subagent) {
          keepForSeed(appliedSinceSeed.current, ev)
        }
        return
      }
      if (subagent && ev.turnId) {
        for (const sent of unechoed.current.values()) {
          if (sent.turnId === ev.turnId) {
            sent.placedSeq ??= ev.seq
          }
        }
      }
      const echoOf = echoedSend(unechoed.current, ev)
      const { state, effects } = applyStreamEvent(current, ev, {
        ownTurnIds: ownTurnIds.current,
        ownTexts: ownTexts.current,
        sessionId,
        echoOf,
        goalNotice: goalNoticeRef.current,
        recapNotice: recapNoticeRef.current,
        words: wordsRef.current,
        imageUrl: imageUrlRef.current,
      })
      if (ev.type === 'replay_truncated') {
        appliedSinceSeed.current = []
      } else if (state.cursor > current.cursor) {
        keepForSeed(appliedSinceSeed.current, ev)
        if (echoOf) {
          unechoed.current.delete(echoOf)
        }
        forgetSettled(unechoed.current, current, state)
      }
      apply(() => state)
      for (const effect of effects) {
        if (effect.type === 'refetch' && commands.current.size > 0) {
          heldRefetch.current = true
        } else {
          onEffectRef.current(effect)
        }
      }
      // As in the terminal, its history draws a note it read: one from the main session is marked there, not here.
      if (subagent && frame.type === 'subagent_user_note') {
        onEffectRef.current({ type: 'refetch' })
      }
    },
    [apply, sessionId, subagent]
  )

  /** True once the running turn took the text, or the refusal if it may have.
   *  Commands and shell escapes change the next turn, so like the TUI they wait. */
  const trySteer = useCallback(
    async (text: string, { typed, pastes, images, previews }: SendOptions) => {
      const steerTo = steerRef.current
      if (
        !steerTo ||
        !turnRunning(transcriptRef.current) ||
        commands.current.size > 0 ||
        /^[/!]/.test(text.trimStart())
      ) {
        return false
      }
      ownSeq.current += 1
      const localId = `own-${ownSeq.current}`
      unechoed.current.set(localId, {
        text,
        typed,
        pastes,
        images,
        previews,
        steered: true,
      })
      apply(state =>
        appendSteeredMessage(state, text, localId, pastes, previews)
      )
      const result = await steerTo(text, pastes, images)
      if ('delivered' in result && result.delivered) {
        // An echo that beat this response already placed it, past taking back.
        const sent = unechoed.current.get(localId)
        if (sent && result.id) {
          sent.noteId = result.id
        }
        return true
      }
      // No turn took it (it ended, or the daemon predates steering): it runs
      // as a turn of its own instead.
      unechoed.current.delete(localId)
      apply(state => dropMessage(state, localId))
      // A turn of its own could run a direction that did land a second time.
      return 'lost' in result ? result.lost : false
    },
    [apply]
  )

  const sendMessage = useCallback(
    async (text: string, options: SendOptions = {}) => {
      const { typed, pastes, images, previews } = options
      setSending(true)
      const steered = options.steer !== false && (await trySteer(text, options))
      if (steered) {
        setSending(false)
        return steered === true ? null : steered
      }
      ownTexts.current.add(text)
      ownSeq.current += 1
      const localId = `own-${ownSeq.current}`
      unechoed.current.set(localId, { text, typed, pastes, images, previews })
      const append = subagent
        ? appendTurnMessage
        : commands.current.size > 0
          ? queueOwnMessage
          : appendOwnMessage
      apply(state => append(state, text, localId, pastes, previews))
      const result = await sendRef.current(text, pastes, images)
      setSending(false)
      if ('error' in result) {
        // No echo is coming, and the text left in the set would swallow the
        // echo of the same words typed later in the terminal.
        ownTexts.current.delete(text)
        unechoed.current.delete(localId)
        apply(state => dropMessage(state, localId))
        // The subagent may be running a turn the message closed on the page.
        if (subagent) {
          onEffectRef.current({ type: 'refetch' })
        }
        return result.error
      }
      // An echo that beat this response already placed the message.
      if (result.queued && unechoed.current.has(localId)) {
        apply(state => markQueued(state, localId))
      }
      if (result.turnId) {
        ownTurnIds.current.add(result.turnId)
        ownTexts.current.delete(text)
        const pending = unechoed.current.get(localId)
        if (pending) {
          pending.turnId = result.turnId
        }
      }
      return null
    },
    [apply, trySteer, subagent]
  )

  const resolveApproval = useCallback(
    (approvalId: string) =>
      apply(state => resolveApprovalEverywhere(state, approvalId)),
    [apply]
  )

  const noteShellRun = useCallback(
    (command: string, output: string) =>
      apply(state => appendShellRun(state, command, output)),
    [apply]
  )

  const showCommand = useCallback(
    (command: string) => {
      ownSeq.current += 1
      const localId = `own-${ownSeq.current}`
      commands.current.set(localId, command)
      apply(state => appendCommand(state, command, localId))
      return (filed: boolean) => {
        commands.current.delete(localId)
        if (!filed) {
          apply(state => dropMessage(state, localId))
        }
        if (heldRefetch.current && commands.current.size === 0) {
          heldRefetch.current = false
          onEffectRef.current({ type: 'refetch' })
        }
      }
    },
    [apply]
  )

  /** Takes back a message queued as a turn of its own, or one steered into
   *  the turn that the model has not been handed yet. */
  const withdrawal = (id: string) => {
    const sent = unechoed.current.get(id)
    const state = transcriptRef.current
    if (!sent || !state) {
      return undefined
    }
    const { noteId, turnId } = sent
    if (sent.steered) {
      const withdrawNote = withdrawDirectionRef.current
      return noteId && withdrawNote && state.steered.some(m => m.id === id)
        ? () => withdrawNote(noteId)
        : undefined
    }
    const withdrawTurn = withdrawRef.current
    return turnId && withdrawTurn && state.queued.some(m => m.id === id)
      ? () => withdrawTurn(turnId)
      : undefined
  }

  const canRemoveQueued = useCallback((id: string) => !!withdrawal(id), [])

  /** The message as it was sent once the machine gave it back, or the refusal. */
  const withdrawMessage = useCallback(
    async (
      id: string
    ): Promise<{ sent: Unechoed } | { refusal: string } | null> => {
      const withdrawIt = withdrawal(id)
      const sent = unechoed.current.get(id)
      if (!withdrawIt || !sent) {
        return null
      }
      const result = await withdrawIt()
      if (result.error) {
        // Its turn started first, or the model read it; the echo brings it into the transcript.
        return { refusal: result.error }
      }
      unechoed.current.delete(id)
      if (sent.turnId) {
        ownTurnIds.current.delete(sent.turnId)
      }
      apply(state => dropMessage(state, id))
      return { sent }
    },
    [apply]
  )

  const removeQueued = useCallback(
    async (id: string) => {
      const outcome = await withdrawMessage(id)
      return outcome && 'refusal' in outcome ? outcome.refusal : null
    },
    [withdrawMessage]
  )

  const takingBack = useRef(false)
  /** Takes back every pending message the machine still holds, as ↑ does in the
   *  terminal: steered ones first, then turns of their own, each oldest first.
   *  One runs at a time: another meanwhile takes nothing. */
  const takeBackPending = useCallback(async () => {
    // A second would withdraw the same messages again, and warn when the machine refuses.
    if (takingBack.current) {
      return { taken: [], refusal: null }
    }
    takingBack.current = true
    try {
      const state = transcriptRef.current
      const ids = state
        ? [...state.steered, ...state.queued].map(m => m.id)
        : []
      // Newest first, one at a time: what the model reads or starts meanwhile is then
      // always older than what comes back, as the terminal's single withdrawal keeps it.
      const outcomes: Awaited<ReturnType<typeof withdrawMessage>>[] = []
      for (const id of ids.toReversed()) {
        outcomes.unshift(await withdrawMessage(id))
      }
      const taken: PwCodeTakenBack[] = []
      let refusal: string | null = null
      for (const outcome of outcomes) {
        if (outcome && 'sent' in outcome) {
          const { text, typed, pastes, images, previews } = outcome.sent
          taken.push({ text: typed ?? text, pastes, images, previews })
        } else if (outcome) {
          refusal ??= outcome.refusal
        }
      }
      return { taken, refusal }
    } finally {
      takingBack.current = false
    }
  }, [withdrawMessage])

  const cursor = useCallback(() => transcriptRef.current?.cursor ?? 0, [])

  return {
    transcript,
    sending,
    onEvent,
    sendMessage,
    resolveApproval,
    noteShellRun,
    showCommand,
    canRemoveQueued,
    removeQueued,
    takeBackPending,
    cursor,
  }
}
