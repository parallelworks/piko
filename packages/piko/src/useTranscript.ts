import { DateTime } from 'luxon'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  appendCommand,
  appendLostMessage,
  appendOwnMessage,
  appendShellRun,
  appendSteeredMessage,
  appendTurnMessage,
  appendUnsentMessage,
  applyStreamEvent,
  dropMessage,
  type HistoryPageMessages,
  historyUserIds,
  initialTranscript,
  joinHistoryPages,
  markQueued,
  pendingMessages,
  prependHistory,
  queueOwnMessage,
  reduceHistoryPage,
  resolveApprovalEverywhere,
  settlesTurns,
  stoppedTurn,
  type CompactionNotice,
  type GoalNotice,
  type ImageUrl,
  type RecapNotice,
  type TranscriptWords,
  type StreamEffect,
  subagentFrame,
  type TranscriptState,
  turnRunning,
  withSentRows,
} from './transcript'
import { type PwCodeReturnReason, returnedMessages } from './returnedMessages'
import { newRequestId } from './requestId'
import type { Resending } from './sendOnce'
import type { PwCodeStartDraft } from './unreadStart'
import type { PwCodeHistoryPage, PwCodeSessionHistory } from './transcriptRead'
import type {
  PwCodeImage,
  PwCodeImageRef,
  PwCodePendingMessage,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
} from './types'
import {
  IMAGE_TYPES,
  nextImageSeq,
  type PwCodeOutgoingImages,
  type PwCodeSavedImage,
} from './useComposerImages'
import { useMounted } from './useMounted'
import { canSteerText, createSendNowQueue, type OnQueued } from './useSendNow'
import type {
  ChatMessage,
  MessagePaste,
  StreamingStore,
} from '@parallelworks/ui/ai/headless'

export type PwCodeSendResult =
  | { turnId?: string | undefined; queued?: boolean | undefined }
  | { error: string; unreachable?: boolean; lost?: boolean }

type Delivery = 'withdrawn' | { text: string; unreachable: boolean } | null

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
  /** Its images, for one taken back before they were all saved. */
  outgoing?: PwCodeOutgoingImages | undefined
  /** Still drawn where it was sent, as a failed turn leaves it: a composer
   *  that filled meanwhile can let it go, as the terminal does. */
  shown?: boolean | undefined
}

export interface PwCodeOpeningPrompt extends PwCodeTakenBack {
  turnId: string
  start?: PwCodeStartDraft | undefined
  /** The folders open beside the session's own as the machine made it, by the
   *  paths it resolved them to. */
  addDirs?: readonly string[] | undefined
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
  beforeReceipt?: Map<string, 'withdrawn' | 'read'>
  provisional?: PwCodePendingMessage[]
  /** The first frame seen of the turn it started. */
  placedSeq?: number
  /** Read from the machine's queue rather than sent from this window; it goes once a read no longer lists it. */
  adopted?: boolean
  /** Number of copies already shown when sent; a read without turn ids must have one more. */
  previous?: number
  /** The name it was sent under, which the machine answers a repeat by. */
  sendId?: string
  sentAtSeq?: number
  confirmed?: boolean
  queued?: boolean
  gap?: boolean
}

/** A message this window has yet to send, behind another or until its images are saved. */
interface Waiting extends Unechoed {
  since: string
  delivery?: Promise<Delivery>
  outgoing?: PwCodeOutgoingImages | undefined
  /** Why its images were not saved, until they go up again. */
  failure?: { error: unknown } | undefined
  /** Ends its wait on its images, for one taken back. */
  leave?: () => void
  retry?: () => void
}

/** A message sent with no answer to the end. It can land yet, so it stays
 *  where it was sent until the session shows it, or it is taken back. */
interface Lost {
  sent: Unechoed
  since: string
  /** What the reader is told of the answer that never came; unset while a retry looks for it in the session. */
  reason?: string | undefined
}

/** A message drawn in the conversation that has not gone, or may not have: its
 *  images are going up, or with `failure`, did not; with `lost`, no answer
 *  came for it, and that says so. */
export interface PwCodeUnsentMessage {
  id: string
  since: string
  images: number
  failure?: { error: unknown } | undefined
  lost?: string | undefined
}

interface Outbox {
  seq: number
  sendNowQueue: ReturnType<typeof createSendNowQueue>
  /** The last message to go, which the next goes after. */
  delivering: { current: Promise<Delivery> | null }
  /** The one on its way to the machine. */
  sending: Promise<Delivery> | null
  /** Ends the repeats of what was sent since the last stop. */
  resends: AbortController
  waiting: Map<string, Waiting>
  lost: Map<string, Lost>
  unechoed: Map<string, Unechoed>
  active: Unechoed | null
  outcomes: Map<string, TurnOutcome>
  openingSettled?: string
  openingStopSeq?: number
  listeners: Set<(event: OutboxEvent) => void>
}

type OutboxEvent =
  | {
      type:
        | 'started'
        | 'adopted'
        | 'refused'
        | 'accepted'
        | 'withdrawn'
        | 'read'
      localId: string
      sent: Unechoed
    }
  | { type: 'changed' }

// History is stable per API, machine and session, and evicted with the transcript.
const outboxes = new WeakMap<PwCodeSessionHistory, Outbox>()

function sessionOutbox(history: PwCodeSessionHistory | undefined): Outbox {
  const known = history && outboxes.get(history)
  if (known) {
    return known
  }
  const box: Outbox = {
    seq: 0,
    sendNowQueue: createSendNowQueue(id => !!box.unechoed.get(id)?.steered),
    delivering: { current: null },
    sending: null,
    resends: new AbortController(),
    waiting: new Map(),
    lost: new Map(),
    unechoed: new Map(),
    active: null,
    outcomes: new Map(),
    listeners: new Set(),
  }
  if (history) {
    outboxes.set(history, box)
  }
  return box
}

function publish(box: Outbox, event: OutboxEvent) {
  if (event.type === 'started') {
    box.active = event.sent
  }
  if (event.type === 'started' || event.type === 'adopted') {
    box.unechoed.set(event.localId, event.sent)
  } else if (
    event.type === 'refused' ||
    event.type === 'withdrawn' ||
    event.type === 'read'
  ) {
    const { localId, sent } = event
    if (
      box.unechoed.delete(localId) &&
      event.type === 'withdrawn' &&
      sent.previous !== undefined
    ) {
      for (const later of box.unechoed.values()) {
        if (
          later.text === sent.text &&
          later.previous !== undefined &&
          later.previous > sent.previous
        ) {
          later.previous--
        }
      }
    }
  }
  for (const listener of box.listeners) {
    listener(event)
  }
}

/** The messages that stay put until something is done about one whose images failed: it, and those behind it. */
function stalledIds(waiting: readonly (readonly [string, Waiting])[]) {
  const failed = waiting.findIndex(([, m]) => m.failure)
  return failed === -1 ? [] : waiting.slice(failed).map(([id]) => id)
}

/** What will reach the machine without anything being done about it, the last of it. */
function goingOut(box: Outbox): Promise<Delivery> | null {
  const waiting = [...box.waiting]
  const going = waiting.length - stalledIds(waiting).length
  return waiting[going - 1]?.[1].delivery ?? box.sending
}

/** Holds a message until its images are saved, through every retry; null once it is taken back. */
async function imagesSaved(
  box: Outbox,
  waiting: Waiting,
  outgoing: PwCodeOutgoingImages,
  onFailed: () => void
): Promise<PwCodeSavedImage[] | null> {
  const left = new Promise<null>(resolve => {
    waiting.leave = () => resolve(null)
  })
  for (;;) {
    const result = await Promise.race([left, outgoing.saved()])
    if (!result || 'saved' in result) {
      return result?.saved ?? null
    }
    const retried = new Promise<true>(resolve => {
      waiting.retry = () => resolve(true)
    })
    waiting.failure = result
    // It may wait on this message, which nothing can hurry now.
    if (box.sendNowQueue.current()?.requested === false) {
      box.sendNowQueue.interrupt()
    }
    publish(box, { type: 'changed' })
    onFailed()
    if (!(await Promise.race([left, retried]))) {
      return null
    }
    waiting.failure = undefined
    waiting.since = DateTime.now().toISO()
    outgoing.retry()
    publish(box, { type: 'changed' })
  }
}

function takeWaiting(box: Outbox, id: string): PwCodeTakenBack | undefined {
  const waiting = box.waiting.get(id)
  if (!waiting) {
    return undefined
  }
  box.waiting.delete(id)
  waiting.leave?.()
  publish(box, { type: 'changed' })
  const { text, typed, pastes, images, previews, outgoing } = waiting
  return { text: typed ?? text, pastes, images, previews, outgoing }
}

function takeLost(box: Outbox, id: string): PwCodeTakenBack | undefined {
  const lost = box.lost.get(id)
  if (!lost) {
    return undefined
  }
  box.lost.delete(id)
  publish(box, { type: 'changed' })
  return asTyped(lost.sent)
}

function asTyped(sent: Unechoed): PwCodeTakenBack {
  const { text, typed, pastes, images, previews } = sent
  return { text: typed ?? text, pastes, images, previews }
}

/** The message no answer came for that `ev` shows the machine took after all. */
function lostEcho(box: Outbox, ev: PwCodeStreamEvent): string | undefined {
  const mainPrompt =
    (ev.type === 'user_message' || ev.type === 'user_note') &&
    !ev.scheduled &&
    !ev.id
  if (!mainPrompt) {
    return undefined
  }
  for (const [id, { sent }] of box.lost) {
    if (sent.text === ev.content) {
      return id
    }
  }
  return undefined
}

function forgetLanded(box: Outbox, read: PwCodeSessionDetail) {
  const landed = [...box.lost].filter(([, { sent }]) => arrivedIn(read, sent))
  for (const [id] of landed) {
    box.lost.delete(id)
  }
  if (landed.length > 0) {
    publish(box, { type: 'changed' })
  }
}

function rememberBeforeReceipt(
  box: Outbox,
  noteId: string,
  outcome: 'withdrawn' | 'read'
) {
  const sent = box.active
  if (!sent?.steered || sent.noteId) {
    return
  }
  const outcomes = (sent.beforeReceipt ??= new Map())
  outcomes.set(noteId, outcome)
  const oldest = outcomes.keys().next().value
  if (outcomes.size > MAX_REPLAY_FRAMES && oldest !== undefined) {
    outcomes.delete(oldest)
  }
}

function unmatchedNote(box: Outbox, noteId: string, text: string) {
  for (const sent of box.unechoed.values()) {
    if (sent.steered && sent.text === text && sent.previous !== undefined) {
      sent.previous++
    }
  }
  if (box.active?.text === text) {
    rememberBeforeReceipt(box, noteId, 'read')
  }
}

function noteWithdrawn(box: Outbox, noteId: string) {
  for (const [localId, sent] of box.unechoed) {
    if (sent.noteId === noteId) {
      publish(box, { type: 'withdrawn', localId, sent })
      return
    }
  }
  rememberBeforeReceipt(box, noteId, 'withdrawn')
}

type CheckDelivery = () => Promise<PwCodeSessionDetail>

/** What `read` holds of `sent` beyond the copies there when it was sent, and
 *  the one still waiting, if any; undefined when it holds none. */
function arrivedIn(
  read: PwCodeSessionDetail,
  sent: Unechoed
): { pending: PwCodePendingMessage | undefined } | undefined {
  if (sent.previous === undefined) {
    return undefined
  }
  const waiting = sent.steered ? read.steered : read.queued
  const matching = waiting?.filter(p => p.text === sent.text) ?? []
  const placed = occurrences(sent.text, initialTranscript(read), read)
  return placed + matching.length > sent.previous
    ? { pending: matching.at(-1) }
    : undefined
}

// The feed may have closed before the machine accepted a send whose reply was lost.
// Resolves to whether it turned up in the session, or undefined when the session can't be read.
async function confirmLost(
  sent: Unechoed,
  check: CheckDelivery | undefined
): Promise<boolean | undefined> {
  if (sent.confirmed || !check || sent.previous === undefined) {
    return !!sent.confirmed
  }
  const read = await check().catch(() => undefined)
  if (!read || sent.confirmed) {
    return sent.confirmed ? true : undefined
  }
  const arrived = arrivedIn(read, sent)
  if (!arrived) {
    return false
  }
  sent.confirmed = true
  const { pending } = arrived
  if (pending?.noteId) {
    sent.noteId = pending.noteId
  } else if (pending?.turnId) {
    sent.turnId = pending.turnId
    sent.queued = true
  }
  return true
}

function receivedWithoutId(sent: Unechoed, lost: boolean) {
  if (lost && sent.confirmed) {
    return 'read'
  }
  for (const outcome of sent.beforeReceipt?.values() ?? []) {
    if (outcome === 'read') {
      return outcome
    }
  }
  return undefined
}

function resolveProvisional(box: Outbox, sent: Unechoed, delivered: boolean) {
  const candidates = sent.provisional
  if (!candidates) {
    return
  }
  delete sent.provisional
  let previous = sent.previous ?? 0
  for (const pending of candidates) {
    if (!pending.noteId || sent.beforeReceipt?.has(pending.noteId)) {
      continue
    }
    if (pending.noteId === sent.noteId) {
      sent.adopted = true
      sent.previous = previous++
    } else {
      const adopted = adoptedSend(pending, true)
      adopted.previous = previous++
      publish(box, {
        type: 'adopted',
        localId: `own-${++box.seq}`,
        sent: adopted,
      })
    }
  }
  if (delivered && !sent.adopted) {
    sent.previous = previous
  }
}

async function trySteer(
  box: Outbox,
  localId: string,
  sent: Unechoed,
  steer: NonNullable<Parameters<typeof usePwCodeTranscript>[0]['steer']>,
  check: CheckDelivery | undefined,
  signal: AbortSignal,
  hold: (sent: Unechoed, reason: string) => boolean
): Promise<Delivery | false> {
  publish(box, { type: 'started', localId, sent })
  const result = await steer(sent.text, sent.pastes, sent.images, {
    sendId: sent.sendId ?? newRequestId(),
    signal,
    arrived: () => confirmLost(sent, check),
  })
  const delivered = 'delivered' in result && result.delivered
  if (delivered && result.id) {
    sent.noteId = result.id
  } else if ('lost' in result) {
    await confirmLost(sent, check)
  }
  resolveProvisional(box, sent, delivered || !!sent.confirmed)
  if (delivered || 'lost' in result) {
    const outcome = sent.noteId
      ? sent.beforeReceipt?.get(sent.noteId)
      : receivedWithoutId(sent, !delivered)
    delete sent.beforeReceipt
    if (outcome && box.unechoed.has(localId)) {
      publish(box, { type: outcome, localId, sent })
      return outcome === 'withdrawn' ? 'withdrawn' : null
    }
    if (delivered || sent.confirmed) {
      return null
    }
  } else if (sent.confirmed) {
    return false
  }
  publish(box, { type: 'refused', localId, sent })
  if (!('lost' in result)) {
    return false
  }
  // A direction whose reply was lost must not run again as a turn.
  return hold(sent, result.lost)
    ? null
    : { text: result.lost, unreachable: false }
}

// History often lacks turn ids. Only a new occurrence can confirm a repeated prompt.
function occurrences(
  text: string,
  state: TranscriptState | null,
  detail: PwCodeSessionDetail | undefined
) {
  const earlier = detail?.earlier?.prompts?.filter(p => p === text).length ?? 0
  if (!state) {
    return earlier
  }
  let count = earlier
  for (let i = state.paged ?? 0; i < state.messages.length; i++) {
    const message = state.messages[i]
    if (message?.role === 'user' && message.content === text) {
      count++
    }
  }
  return count + pendingMessages(state).filter(m => m.content === text).length
}

function placedByRead(
  sent: Unechoed,
  read: PwCodeSessionDetail,
  state: TranscriptState
) {
  if (sent.previous === undefined) {
    return false
  }
  const waiting = sent.steered ? read.steered : read.queued
  if (waiting?.some(p => isPending(sent, p, !!sent.steered))) {
    return false
  }
  return occurrences(sent.text, state, read) > sent.previous
}

function appendSent(
  state: TranscriptState,
  localId: string,
  sent: Unechoed,
  subagent: string | undefined,
  queued: boolean
) {
  const { text, pastes, previews } = sent
  if (sent.steered) {
    return appendSteeredMessage(state, text, localId, pastes, previews)
  }
  if (subagent) {
    return appendTurnMessage(state, text, localId, pastes, previews)
  }
  const append = queued || sent.queued ? queueOwnMessage : appendOwnMessage
  return append(state, text, localId, pastes, previews)
}

// Bounds the frames kept for re-applying over a refetch; a turn's frames
// between two snapshots stay far below it.
const MAX_REPLAY_FRAMES = 5000

/** A turn this window sent, until the model reads its prompt or the turn ends. */
interface UnreadTurn {
  /** The id its message is drawn under. */
  localId: string | undefined
  sent: Unechoed
}

/** What a turn left of the prompt it was sent: settled once the model read
 *  it, or once it came back; failed or stopped when the turn ended first,
 *  which leaves it out of the conversation. */
type TurnOutcome = 'settled' | 'failed' | 'stopped'

// A turn can end before the response that names it, so outcomes are kept for
// turns not named yet; a window has only a few sends in flight.
const MAX_TURN_OUTCOMES = 50

function noteOutcome(
  outcomes: Map<string, TurnOutcome>,
  turnId: string,
  outcome: TurnOutcome
) {
  if (outcomes.get(turnId) === 'settled') {
    return
  }
  outcomes.delete(turnId)
  outcomes.set(turnId, outcome)
  const oldest = outcomes.keys().next().value
  if (outcomes.size > MAX_TURN_OUTCOMES && oldest !== undefined) {
    outcomes.delete(oldest)
  }
}

/** What a frame says of its turn's prompt, given the turn as drawn before it.
 *  As in the terminal, a turn that replied before it failed, as a skill does
 *  before its prompt counts as read, gives nothing back. `readsReported` says
 *  the machine sends prompt_read at all. */
function turnOutcome(
  ev: PwCodeStreamEvent,
  before: TranscriptState,
  readsReported: boolean
): TurnOutcome | null {
  switch (ev.type) {
    case 'prompt_read':
      return 'settled'
    case 'done':
      return ev.interrupted ? 'stopped' : 'settled'
    case 'error': {
      const replied = !(before.streaming?.parts ?? []).every(
        p => p.kind === 'notice' || p.kind === 'warning' || p.kind === 'error'
      )
      if (stoppedTurn(ev)) {
        // A pw that predates prompt_read keeps a prompt its turn replied to.
        return replied && !readsReported ? 'settled' : 'stopped'
      }
      return replied ? 'settled' : 'failed'
    }
    default:
      return null
  }
}

/** A stop's message, and how many of its parts came before its turn's own. */
interface StopLine {
  id: string
  kept: number
}

/** The message a stop closed the turn with, when what its turn wrote there says
 *  only that: the machine records no stop for a prompt it hands back, though it
 *  files the session's lines drawn ahead of the turn's. */
function stopLineOf(
  before: TranscriptState,
  after: TranscriptState
): StopLine | undefined {
  const closing = after.messages.at(-1)
  const placed =
    !!closing &&
    closing.role === 'assistant' &&
    !before.messages.some(m => m.id === closing.id)
  const kept =
    before.streaming?.id === closing?.id ? (before.turnPartsFrom ?? 0) : 0
  return placed &&
    (closing.parts ?? []).slice(kept).every(p => p.kind === 'notice')
    ? { id: closing.id, kept }
    : undefined
}

function openingMessageId(
  detail: PwCodeSessionDetail,
  state: TranscriptState,
  prompt: PwCodeOpeningPrompt
): string | undefined {
  const index =
    detail.history?.findIndex(
      item => item.kind === 'user' && item.turnId === prompt.turnId
    ) ?? -1
  const item = detail.history?.[index]
  if (item) {
    const ids = historyUserIds(item, (detail.historyStart ?? 0) + index)
    return state.messages.find(message => ids.includes(message.id))?.id
  }
  // Older daemons omit the turn ID from the announced prompt.
  if (detail.turnId === prompt.turnId) {
    const first = state.messages.find(message => message.role === 'user')
    return first?.content === prompt.text ? first.id : undefined
  }
  return undefined
}

function withoutPrompt(
  state: TranscriptState,
  messageId: string | undefined,
  stopLine: StopLine | undefined
): TranscriptState {
  const dropped = messageId ? dropMessage(state, messageId) : state
  if (!stopLine?.kept) {
    return stopLine ? dropMessage(dropped, stopLine.id) : dropped
  }
  const { id, kept } = stopLine
  return {
    ...dropped,
    messages: dropped.messages.map(m =>
      m.id === id ? { ...m, parts: (m.parts ?? []).slice(0, kept) } : m
    ),
  }
}

/** The message a user_message from another window drew for the turn it opened. */
function othersPrompt(
  ev: PwCodeStreamEvent,
  before: TranscriptState,
  after: TranscriptState,
  own: {
    echoOf: string | undefined
    turnIds: ReadonlySet<string>
    texts: ReadonlySet<string>
  }
): string | undefined {
  if (
    ev.type !== 'user_message' ||
    !ev.turnId ||
    own.echoOf ||
    own.turnIds.has(ev.turnId) ||
    (!!ev.content && own.texts.has(ev.content))
  ) {
    return undefined
  }
  const placed = after.messages.at(-1)
  return placed?.role === 'user' &&
    !before.messages.some(m => m.id === placed.id)
    ? placed.id
    : undefined
}

function keepForSeed(frames: PwCodeStreamEvent[], ev: PwCodeStreamEvent) {
  frames.push(ev)
  if (frames.length > MAX_REPLAY_FRAMES) {
    frames.shift()
  }
}

/** Matches the way the echo is recognised: by turn once the send has named it,
 *  by text before then. A schedule's prompt is no send's echo, whatever its words. */
function echoedSend(
  unechoed: Map<string, Unechoed>,
  ev: PwCodeStreamEvent
): string | undefined {
  if ((ev.type !== 'user_message' && ev.type !== 'user_note') || ev.scheduled) {
    return undefined
  }
  const steered = ev.type === 'user_note'
  for (const [localId, sent] of unechoed) {
    if (!!sent.steered !== steered) {
      continue
    }
    const echoed = sent.turnId
      ? sent.turnId === ev.turnId
      : steered && ev.noteId
        ? sent.noteId === ev.noteId
        : sent.text === ev.content
    if (echoed) {
      return localId
    }
  }
  return undefined
}

function confirmEcho(
  unechoed: Map<string, Unechoed>,
  id: string,
  ev: PwCodeStreamEvent
) {
  const sent = unechoed.get(id)
  if (sent) {
    sent.confirmed = true
    if (ev.turnId && !sent.steered) {
      sent.turnId = ev.turnId
    }
    unechoed.delete(id)
  }
}

/** Whether `sent` is `pending`: by the id the machine named it once known, by its words before. */
function isPending(
  sent: Unechoed,
  pending: PwCodePendingMessage,
  steered: boolean
): boolean {
  if (!!sent.steered !== steered) {
    return false
  }
  const id = steered ? sent.noteId : sent.turnId
  const named = steered ? pending.noteId : pending.turnId
  return id ? id === named : sent.text === pending.text
}

/** A held message's uploads as a send names them; none unless every one is an image a send takes. */
function sentImages(
  refs: PwCodePendingMessage['imageRefs']
): PwCodeImageRef[] | undefined {
  const named = (refs ?? []).flatMap(({ placeholder, path, mime }) => {
    const type = IMAGE_TYPES.find(t => t === mime)
    return type ? [{ placeholder, path, mime: type }] : []
  })
  return named.length > 0 && named.length === refs?.length ? named : undefined
}

/** Adopts what the read holds that this window doesn't show or `replay` echoed, and drops adopted ones it no longer lists. */
function adoptPending(
  box: Outbox,
  detail: PwCodeSessionDetail,
  replay: readonly PwCodeStreamEvent[],
  next: TranscriptState
) {
  const { unechoed } = box
  const pendingIds = box.sendNowQueue.current()?.ids
  const echoed = (pending: PwCodePendingMessage, steered: boolean) =>
    replay.some(ev =>
      steered
        ? !ev.id &&
          (ev.type === 'user_note' || ev.type === 'user_note_withdrawn') &&
          ev.noteId === pending.noteId
        : ev.type === 'user_message' && ev.turnId === pending.turnId
    )
  const listed = [
    ...(detail.steered ?? []).map(pending => ({ pending, steered: true })),
    ...(detail.queued ?? []).map(pending => ({ pending, steered: false })),
  ].filter(
    ({ pending, steered }) =>
      (steered ? pending.noteId : pending.turnId) && !echoed(pending, steered)
  )
  const active = box.active
  const unconfirmed =
    active?.steered && !active.noteId && !active.confirmed ? active : null
  if (active) {
    delete active.provisional
  }
  for (const [localId, sent] of unechoed) {
    if (sent === unconfirmed) {
      continue
    }
    const match = listed.findIndex(({ pending, steered }) =>
      isPending(sent, pending, steered)
    )
    const held = listed[match]
    if (!held) {
      if (!pendingIds?.has(localId) && leftQueue(sent, detail)) {
        unechoed.delete(localId)
      }
      continue
    }
    listed.splice(match, 1)
    const { pending, steered } = held
    sent.confirmed = true
    sent.adopted = true
    if (steered && pending.noteId) {
      sent.noteId = pending.noteId
    } else if (pending.turnId) {
      sent.turnId = pending.turnId
    }
  }
  for (const { pending, steered } of listed) {
    if (steered && unconfirmed?.text === pending.text) {
      const candidates = (unconfirmed.provisional ??= [])
      candidates.push(pending)
      continue
    }
    const sent = adoptedSend(pending, steered)
    sent.previous = occurrences(sent.text, next, detail)
    for (const earlier of unechoed.values()) {
      // Steered text is read before any queued turn starts.
      if (earlier.text === sent.text && (earlier.steered || !steered)) {
        sent.previous++
      }
    }
    unechoed.set(`own-${++box.seq}`, sent)
  }
}

function leftQueue(sent: Unechoed, detail: PwCodeSessionDetail) {
  // A turn leaves the queue before it resolves pastes and echoes its prompt.
  if (sent.turnId && detail.turnId === sent.turnId) {
    return false
  }
  return sent.adopted || queueDiscarded(sent, detail)
}

function queueDiscarded(
  sent: Unechoed,
  detail: PwCodeSessionDetail | undefined
) {
  return (
    sent.queued &&
    detail?.status === 'idle' &&
    sent.sentAtSeq !== undefined &&
    (detail.lastSeq ?? 0) > sent.sentAtSeq &&
    !detail.queued?.some(p => isPending(sent, p, false))
  )
}

function adoptedSend(
  pending: PwCodePendingMessage,
  steered: boolean
): Unechoed {
  const sent: Unechoed = {
    text: pending.text,
    pastes: pending.pastes ?? undefined,
    images: sentImages(pending.imageRefs),
    previews: pending.images ?? undefined,
    adopted: true,
  }
  if (steered && pending.noteId) {
    sent.steered = true
    sent.noteId = pending.noteId
  } else if (pending.turnId) {
    sent.turnId = pending.turnId
  }
  return sent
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

export interface SendOptions {
  onQueued?: OnQueued | undefined
  steer?: boolean
  /** What was typed, when the text is what a command resolved it to, such as /plan's prompt; taken back, it returns as typed. */
  typed?: string | undefined
  pastes?: MessagePaste[] | undefined
  images?: PwCodeImageRef[] | undefined
  /** Drawn on the message until its echo brings the daemon's; a note can wait a whole tool call for that. */
  previews?: PwCodeImage[] | undefined
  /** Images still going up: the message shows with them at once, and is sent once they are saved. */
  outgoing?: PwCodeOutgoingImages | undefined
  /** Keeps the message in the conversation, as `unsent`, when no answer comes
   *  for it, rather than refuse it: given back, it would show twice once it lands. */
  holdLost?: boolean | undefined
}

/** Whether a composer's ↑ has anything to take back: a message a turn gave
 *  back, or one still waiting that the machine would give up. */
export function canTakeBack(
  handedBack: number,
  queued: readonly { id: string }[],
  canRemoveQueued: (id: string) => boolean
): boolean {
  return handedBack > 0 || queued.some(m => canRemoveQueued(m.id))
}

/** Whether `next` differs from `shown` only in what the reply being written
 *  says, its text and its thinking, or in nothing drawn at all, as with a
 *  frame for another agent: the rest of a turn, such as a call, an approval
 *  or a note placed, still differs. */
function onlyReplyText(
  shown: TranscriptState | null,
  next: TranscriptState
): boolean {
  if (!shown) {
    return false
  }
  const fields = new Set([...Object.keys(shown), ...Object.keys(next)])
  for (const key of fields as Set<keyof TranscriptState>) {
    if (key !== 'streaming' && key !== 'cursor' && shown[key] !== next[key]) {
      return false
    }
  }
  const before = shown.streaming
  const after = next.streaming
  if (before === after) {
    return true
  }
  if (!before || !after) {
    return false
  }
  const messageFields = new Set([...Object.keys(before), ...Object.keys(after)])
  for (const key of messageFields as Set<keyof ChatMessage>) {
    if (key !== 'parts' && before[key] !== after[key]) {
      return false
    }
  }
  const rest = (message: ChatMessage) =>
    (message.parts ?? []).filter(
      p => p.kind !== 'text' && p.kind !== 'reasoning'
    )
  const was = rest(before)
  const is = rest(after)
  return was.length === is.length && was.every((p, i) => p === is[i])
}

/** Each page above `detail`'s history reduced as its messages, oldest first,
 *  reusing those reduced before so their rows stay drawn. */
function reducedPages(
  pages: readonly PwCodeHistoryPage[],
  end: PwCodeSessionDetail,
  reduced: WeakMap<
    PwCodeHistoryPage,
    { settledLater: boolean; messages: HistoryPageMessages }
  >,
  reduce: (
    page: PwCodeHistoryPage,
    settledLater: boolean
  ) => HistoryPageMessages
): HistoryPageMessages[] {
  let settledLater = settlesTurns(end.history ?? [])
  const out: HistoryPageMessages[] = []
  for (const page of pages.toReversed()) {
    const known = reduced.get(page)
    const messages =
      known?.settledLater === settledLater
        ? known.messages
        : reduce(page, settledLater)
    reduced.set(page, { settledLater, messages })
    out.unshift(messages)
    settledLater ||= settlesTurns(page.items)
  }
  return out
}

/** Holds the live transcript for one session. The host still owns the socket
 *  and the fetch: it feeds events to `onEvent` and posts through `send`. */
export function usePwCodeTranscript({
  sessionId,
  subagent,
  detail,
  openingPrompt,
  history,
  session = history,
  onReturned,
  onStranded,
  checkDelivery,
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
  replyApart = false,
}: {
  /** The session shown, so frames from the conversation it cleared are dropped. */
  sessionId?: string | undefined
  /** Shows this subagent's conversation instead of the main one: the frames
   *  are still the session's, and `detail`, `send` and `steer` are the subagent's. */
  subagent?: string | undefined
  detail: PwCodeSessionDetail | undefined
  openingPrompt?: PwCodeOpeningPrompt | undefined
  /** The session's history before `detail`'s, read a page at a time: each page
   *  read is drawn above the transcript. */
  history?: PwCodeSessionHistory | undefined
  /** The session's history, by which what comes back once this view has
   *  closed is kept for the next; `history`, but for a subagent's view. */
  session?: PwCodeSessionHistory | undefined
  /** Told why a message sent from a view that has closed is in `handedBack`. */
  onReturned?: ((reason: PwCodeReturnReason) => void) | undefined
  /** Told that a message to a subagent waits for its view to open. */
  onStranded?: (() => void) | undefined
  checkDelivery?: CheckDelivery
  send: (
    text: string,
    pastes?: MessagePaste[],
    images?: PwCodeImageRef[],
    resending?: Resending
  ) => Promise<PwCodeSendResult>
  /** Hands text to the running turn, as typing into a busy terminal does. */
  steer?: (
    text: string,
    pastes?: MessagePaste[],
    images?: PwCodeImageRef[],
    resending?: Resending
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
  /** Frames that only add to what the reply being written says reach
   *  `streamingStore` alone, leaving `transcript` as it was, as do frames that
   *  change nothing drawn, such as a subagent's in the main conversation: a
   *  host that draws the reply from `streamingStore` re-renders only that for
   *  each of them. Without it, `transcript` takes every frame too. */
  replyApart?: boolean | undefined
}): {
  /** Without `replyApart`, its `streaming` is the reply as `streamingStore`
   *  has it; with it, the reply as the last frame that changed more than its words. */
  transcript: TranscriptState | null
  /** The reply being written as of the last frame, for `SessionView`'s
   *  `streamingStore`; null between turns. */
  streamingStore: StreamingStore
  sending: boolean
  onEvent: (ev: PwCodeStreamEvent) => void
  /** Resolves to the refusal, or null once accepted; `steer: false` queues it. */
  sendMessage: (text: string, options?: SendOptions) => Promise<string | null>
  deliver: (text: string, options?: SendOptions) => Promise<Delivery>
  /** Stop and Send now must not overtake a send, including one from a previous
   *  view. One whose images failed goes nowhere, so neither waits on it. */
  delivering: { readonly current: Promise<Delivery> | null }
  /** Has what is being sent stop repeating itself, so `delivering` settles with the attempt under way. */
  stopResending: () => void
  sendNowQueue: Outbox['sendNowQueue']
  resolveApproval: (approvalId: string) => void
  noteShellRun: (command: string, output: string, replyId?: string) => void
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
   *  refusal; one the model read meanwhile stays sent. What a turn gave back
   *  comes first. */
  takeBackPending: () => Promise<{
    taken: PwCodeTakenBack[]
    refusal: string | null
  }>
  restorePrompt: (prompt: string | PwCodeTakenBack) => void
  /** Messages drawn in the transcript that have not gone, as their images have
   *  yet to, or that no answer came for. */
  unsent: readonly PwCodeUnsentMessage[]
  /** Sends up again the images of a message they failed for, then the message;
   *  one no answer came for goes again unless the session holds it by now. */
  retryUnsent: (id: string) => void
  /** Those that stay put until something is done about one that failed: it, and what waits behind it. */
  stalled: ReadonlySet<string>
  /** Gives back every message this window holds behind images still to go, as
   *  `handedBack` does; false when there was none. */
  handBackUnsent: () => boolean
  /** Gives back only those `stalled` holds, leaving what still goes to go. */
  handBackStalled: () => void
  /** Messages this window sent that a turn failed or stopped on before the
   *  model read them, so the conversation left them out: as the terminal
   *  does, they go back to the composer. `takeBackPending` returns them; the
   *  host takes them into its composer as this grows. */
  handedBack: number
  /** A message waiting to come back is still drawn where it was sent, as a
   *  failed turn leaves it: as the terminal refills only an empty line, it
   *  goes back only into an empty composer. */
  handedBackShown: boolean
  /** The session's first message, while it is all that waits to come back
   *  and a stop took it out of the conversation. */
  unreadOpening: PwCodeOpeningPrompt | undefined
  /** Lets go of the messages still drawn where they were sent, for a
   *  composer that held something: they stay in the transcript, and in its
   *  history. A take running meanwhile collects them instead. */
  dropShownHandedBack: () => void
  /** Where a reconnect resumes from: the last seq applied, read outside render. */
  cursor: () => number
  /** The transcript as it stands now, read outside render. */
  latest: () => TranscriptState | null
} {
  const [transcript, setTranscript] = useState<TranscriptState | null>(null)
  // The socket handler reads the ref outside React's render.
  const transcriptRef = useRef<TranscriptState | null>(null)
  // What `transcript` holds, which lags the ref by the frames that only added to the reply.
  const shownRef = useRef<TranscriptState | null>(null)
  const replyApartRef = useRef(replyApart)
  replyApartRef.current = replyApart
  const replyListeners = useRef(new Set<() => void>())
  const [streamingStore] = useState<StreamingStore>(() => ({
    subscribe: listener => {
      replyListeners.current.add(listener)
      return () => {
        replyListeners.current.delete(listener)
      }
    },
    getSnapshot: () => transcriptRef.current?.streaming ?? null,
  }))
  const [box] = useState(() => sessionOutbox(subagent ? undefined : history))
  const show = useCallback(
    (next: TranscriptState) => {
      const before = transcriptRef.current
      if (next.turnEnded && !turnRunning(next)) {
        box.sendNowQueue.interrupt()
      }
      transcriptRef.current = next
      if (!(replyApartRef.current && onlyReplyText(shownRef.current, next))) {
        shownRef.current = next
        setTranscript(next)
      }
      if (next.streaming !== before?.streaming) {
        for (const listener of replyListeners.current) {
          listener()
        }
      }
    },
    [box]
  )
  const [sending, setSending] = useState(!!box.delivering.current)
  // A local follow-up can be taken back, but no echo or refetch can place it yet.
  const [outbox, setOutbox] = useState(() => [...box.waiting])
  const [lost, setLost] = useState(() => [...box.lost])
  // The daemon echoes our own send back, and the echo can beat the response
  // that names the turn, so the text is remembered as well as the id.
  const ownTurnIds = useRef<Set<string>>(new Set())
  const ownTexts = useRef<Set<string>>(new Set())
  // Sends the daemon has not echoed yet, and frames applied since the last
  // snapshot: a refetch answered mid-turn predates both, so seeding from it
  // alone would erase the message just sent and whatever streamed after it.
  const unechoed = useRef(box.unechoed)
  // Commands still running, which a read taken meanwhile has no record of. As
  // in the terminal, a message sent meanwhile waits for a turn of its own: no
  // model reads a command, so nothing can steer into one.
  const commands = useRef<Map<string, string>>(new Map())
  // The machine says it filed a command before it answers it, so a read the
  // feed asks for then would show the record beside the copy still shown.
  const heldRefetch = useRef(false)
  const appliedSinceSeed = useRef<PwCodeStreamEvent[]>([])
  // This window's turns whose prompt the model has not read, by the turn the
  // machine named, and how turns not named to this window yet ended.
  const unreadTurns = useRef<Map<string, UnreadTurn>>(new Map())
  const openingReplay = useRef<string | undefined>(undefined)
  const turnOutcomes = useRef(box.outcomes)
  // Another window's unread turns, by the message they are drawn as: a stop leaves nothing of it on the machine.
  const othersUnread = useRef<Map<string, string>>(new Map())
  const readsReported = useRef(false)
  const handedBackRef = useRef<PwCodeTakenBack[]>([])
  const openingHandedBack = useRef<PwCodeTakenBack | undefined>(undefined)
  const [handedBack, setHandedBack] = useState({
    count: 0,
    shown: false,
    opening: false,
  })
  const publishHandedBack = useCallback(() => {
    const waiting = handedBackRef.current
    setHandedBack({
      count: waiting.length,
      shown: waiting.some(m => m.shown),
      opening: waiting.length === 1 && waiting[0] === openingHandedBack.current,
    })
  }, [])
  // Use the same handoff as an interrupted turn, so a draft already in the box survives.
  const restorePrompt = useCallback(
    (prompt: string | PwCodeTakenBack) => {
      handedBackRef.current.push(
        typeof prompt === 'string' ? { text: prompt } : prompt
      )
      publishHandedBack()
    },
    [publishHandedBack]
  )
  const mounted = useMounted()
  const [returned] = useState(() => returnedMessages(session))
  const [delivering] = useState(() => ({
    get current() {
      return goingOut(box)
    },
  }))
  // Why the messages waiting in `handedBack` came back, for the view that takes them if this one closes first.
  const reasonRef = useRef<PwCodeReturnReason | undefined>(undefined)
  const viewRef = useRef({ onReturned, onStranded })
  viewRef.current = { onReturned, onStranded }
  // Once the conversation shows, as a host may draw the composer anew then.
  const ready = detail !== undefined
  useEffect(() => {
    if (!ready) {
      return
    }
    const close = returned.open(subagent, {
      take: ({ messages, reason }) => {
        handedBackRef.current.push(...messages)
        publishHandedBack()
        if (reason) {
          reasonRef.current = reason
          viewRef.current.onReturned?.(reason)
        }
      },
      stranded: subagent ? undefined : () => viewRef.current.onStranded?.(),
    })
    return () => {
      close()
      // The composer never took these; one still drawn where it was sent is in the history.
      const messages = handedBackRef.current.filter(m => !m.shown)
      handedBackRef.current = []
      if (messages.length > 0) {
        returned.give(subagent, { messages, reason: reasonRef.current })
      }
      reasonRef.current = undefined
    }
  }, [ready, returned, subagent, publishHandedBack])
  // A subagent's outbox goes with its view, so what can't go from it comes back.
  const returnStalled = useCallback(() => {
    const ids = stalledIds([...box.waiting])
    const failed = box.waiting.get(ids[0] ?? '')
    if (!failed?.failure) {
      return
    }
    returned.give(subagent, {
      messages: ids.flatMap(id => takeWaiting(box, id) ?? []),
      reason: {
        error: failed.failure.error,
        images: failed.outgoing?.images.length ?? 0,
      },
    })
  }, [box, returned, subagent])
  useEffect(() => {
    if (subagent) {
      return returnStalled
    }
    return
  }, [subagent, returnStalled])
  const takingBack = useRef(false)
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
  const detailRef = useRef(detail)
  detailRef.current = detail
  const reduced = useRef(
    new WeakMap<
      PwCodeHistoryPage,
      { settledLater: boolean; messages: HistoryPageMessages }
    >()
  )
  const reducePage = useCallback(
    (page: PwCodeHistoryPage, settledLater: boolean) => ({
      start: page.start,
      ...reduceHistoryPage(page.items, {
        historyStart: page.start,
        settledLater,
        goalNotice: goalNoticeRef.current,
        compactionNotice: compactionNoticeRef.current,
        recapNotice: recapNoticeRef.current,
        words: wordsRef.current,
        imageUrl: imageUrlRef.current,
      }),
    }),
    []
  )

  const adopt = useCallback(
    (
      read: PwCodeSessionDetail,
      replay: readonly PwCodeStreamEvent[],
      next: TranscriptState
    ) => {
      for (const [localId, sent] of unechoed.current) {
        if (!placedByRead(sent, read, next)) {
          continue
        }
        sent.confirmed = true
        // The read may already cover prompt_read as well as the echo.
        sent.gap = true
        unechoed.current.delete(localId)
        ownTexts.current.delete(sent.text)
        // The machine can record the prompt before numbering its echo.
        const turn = sent.turnId ?? (!sent.steered && read.turnId)
        if (turn) {
          ownTurnIds.current.add(turn)
          unreadTurns.current.delete(turn)
        }
      }
      adoptPending(box, read, replay, next)
      for (const [localId, sent] of unechoed.current) {
        if (sent.turnId && !sent.gap && !ownTurnIds.current.has(sent.turnId)) {
          ownTurnIds.current.add(sent.turnId)
          unreadTurns.current.set(sent.turnId, { localId, sent })
        }
      }
    },
    [box]
  )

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
    for (const noteId of detail.withdrawnNoteIds ?? []) {
      noteWithdrawn(box, noteId)
    }
    if (subagent) {
      forgetPlaced(unechoed.current, detail)
    }
    const above =
      history &&
      joinHistoryPages(
        reducedPages(
          history.pagesAbove(detail),
          detail,
          reduced.current,
          reducePage
        )
      )
    let next = initialTranscript(detail, {
      goalNotice: goalNoticeRef.current,
      compactionNotice: compactionNoticeRef.current,
      recapNotice: recapNoticeRef.current,
      words: wordsRef.current,
      imageUrl: imageUrlRef.current,
      above,
    })
    // The read names an own message as its echo did, so a turn that hands it back still finds it.
    const echoed = transcriptRef.current?.echoed
    if (echoed) {
      next = withSentRows(next, echoed)
    }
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
    let openingId =
      openingPrompt && openingMessageId(detail, next, openingPrompt)
    for (const ev of replay) {
      const openingEcho =
        openingPrompt &&
        ev.type === 'user_message' &&
        ev.turnId === openingPrompt.turnId
      const before = next
      next = applyStreamEvent(next, ev, {
        echoOf: openingEcho ? openingId : undefined,
        goalNotice: goalNoticeRef.current,
        recapNotice: recapNoticeRef.current,
        words: wordsRef.current,
        imageUrl: imageUrlRef.current,
      }).state
      if (openingEcho && next.cursor > before.cursor) {
        openingId ??= next.messages.at(-1)?.id
      }
      if (ev.seq === box.openingStopSeq) {
        next = withoutPrompt(next, openingId, stopLineOf(before, next))
      }
    }
    if (
      box.openingStopSeq !== undefined &&
      (lastSeq ?? 0) <= box.openingStopSeq
    ) {
      next = withoutPrompt(next, openingId, undefined)
    }
    if (openingPrompt && box.openingSettled !== openingPrompt.turnId) {
      openingReplay.current = openingPrompt.turnId
      unreadTurns.current.set(openingPrompt.turnId, {
        localId: openingId,
        sent: openingPrompt,
      })
    }
    if (subagent) {
      for (const [localId, sent] of unechoed.current) {
        if (sent.steered && placedByRead(sent, detail, next)) {
          sent.confirmed = true
          unechoed.current.delete(localId)
        }
      }
    } else {
      adopt(detail, replay, next)
      forgetLanded(box, detail)
    }
    // Queued as the machine says, even where the read shows no turn running, as while a session forks.
    const queuedTurns = new Set(
      detail.queued?.flatMap(p => (p.turnId ? [p.turnId] : []))
    )
    for (const [localId, sent] of unechoed.current) {
      if (sent.steered || !subagent) {
        const queued =
          (!!sent.turnId && queuedTurns.has(sent.turnId)) ||
          commands.current.size > 0
        next = appendSent(next, localId, sent, subagent, queued)
      }
    }
    for (const [localId, command] of commands.current) {
      next = appendCommand(next, command, localId)
    }
    // A refetch can report a lastSeq behind frames already applied; resuming
    // from it would replay them.
    const cursor = Math.max(next.cursor, transcriptRef.current?.cursor ?? 0)
    next = cursor === next.cursor ? next : { ...next, cursor }
    show(next)
  }, [detail, subagent, openingPrompt, history, reducePage, show, adopt, box])

  const apply = useCallback(
    (change: (state: TranscriptState) => TranscriptState) => {
      const current = transcriptRef.current
      if (!current) {
        return
      }
      show(change(current))
    },
    [show]
  )

  // A page goes in above the live transcript rather than seeding it anew,
  // which would replay every frame since the read.
  useEffect(() => {
    if (!history) {
      return
    }
    return history.subscribe(event => {
      if (event.type === 'rewritten') {
        onEffectRef.current({ type: 'refetch' })
        return
      }
      if (event.type !== 'page') {
        return
      }
      const end = detailRef.current
      const pages = end ? history.pagesAbove(end) : []
      const at = pages.indexOf(event.page)
      if (!end || at === -1) {
        return
      }
      const page = reducedPages(pages, end, reduced.current, reducePage)[at]
      if (page) {
        apply(state => prependHistory(state, page))
      }
    })
  }, [history, apply, reducePage])

  /** Gives back a message its turn left out of the conversation. The machine
   *  still shows one its turn failed on where it was sent, as the terminal
   *  does; it keeps nothing of one a stop handed back, or never echoed. */
  const handBack = useCallback(
    (
      turnId: string,
      { localId, sent }: UnreadTurn,
      outcome: TurnOutcome,
      stopLine?: StopLine
    ) => {
      noteOutcome(turnOutcomes.current, turnId, 'settled')
      const { text, typed, pastes, images, previews } = sent
      const shown =
        outcome === 'failed' &&
        !!localId &&
        (!!subagent || !unechoed.current.has(localId))
      const back = { text: typed ?? text, pastes, images, previews, shown }
      if (outcome === 'stopped' && turnId === openingPrompt?.turnId) {
        openingHandedBack.current = back
      }
      handedBackRef.current.push(back)
      publishHandedBack()
      if (!shown) {
        if (localId) {
          unechoed.current.delete(localId)
        }
        apply(state => withoutPrompt(state, localId, stopLine))
      }
    },
    [apply, openingPrompt, subagent, publishHandedBack]
  )

  const dropShownHandedBack = useCallback(() => {
    // A take running now reads what came back once its withdrawals end, and the composer that began it decides.
    if (takingBack.current) {
      return
    }
    handedBackRef.current = handedBackRef.current.filter(m => !m.shown)
    publishHandedBack()
  }, [publishHandedBack])

  /** Follows a turn this window sent until the model reads its prompt, or
   *  gives its message back at once when the turn already ended without. */
  const trackUnread = useCallback(
    (turnId: string, unread: UnreadTurn) => {
      if (unread.sent.steered || unreadTurns.current.has(turnId)) {
        return
      }
      const outcome = turnOutcomes.current.get(turnId)
      if (outcome === 'settled') {
        return
      }
      if (outcome) {
        handBack(turnId, unread, outcome)
        return
      }
      unreadTurns.current.set(turnId, unread)
    },
    [handBack]
  )

  const settleTurn = useCallback(
    (
      turnId: string,
      outcome: TurnOutcome,
      seq: number,
      stopLine?: StopLine
    ) => {
      if (openingReplay.current === turnId) {
        openingReplay.current = undefined
        box.openingSettled = turnId
        if (outcome === 'stopped') {
          box.openingStopSeq = seq
        }
      }
      const unread = unreadTurns.current.get(turnId)
      unreadTurns.current.delete(turnId)
      const othersMessage = othersUnread.current.get(turnId)
      othersUnread.current.delete(turnId)
      if (unread && outcome !== 'settled') {
        handBack(turnId, unread, outcome, stopLine)
      } else {
        noteOutcome(turnOutcomes.current, turnId, outcome)
      }
      // Its own window gets it back, as this one does its own.
      if (othersMessage && outcome === 'stopped') {
        apply(state => withoutPrompt(state, othersMessage, stopLine))
      }
    },
    [apply, box, handBack]
  )

  const refetch = useCallback(() => {
    if (commands.current.size > 0) {
      heldRefetch.current = true
    } else {
      onEffectRef.current({ type: 'refetch' })
    }
  }, [])

  const onEvent = useCallback(
    (frame: PwCodeStreamEvent) => {
      if (frame.type === 'prompt_read') {
        readsReported.current = true
      }
      const ev = subagent ? subagentFrame(frame, subagent) : frame
      if (ev === 'refetch') {
        onEffectRef.current({ type: 'refetch' })
        return
      }
      if (!ev) {
        return
      }
      if (ev.type === 'user_note_withdrawn' && !ev.id && ev.noteId) {
        noteWithdrawn(box, ev.noteId)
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
      const opening =
        ev.turnId && ev.turnId === openingReplay.current
          ? unreadTurns.current.get(ev.turnId)
          : undefined
      const echoOf =
        ev.type === 'user_message' &&
        openingPrompt &&
        ev.turnId === openingPrompt.turnId
          ? opening?.localId
          : echoedSend(unechoed.current, ev)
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
      if (
        opening &&
        ev.type === 'user_message' &&
        state.cursor > current.cursor
      ) {
        opening.localId ??= state.messages.at(-1)?.id
      }
      if (ev.type === 'replay_truncated') {
        if (openingReplay.current) {
          box.openingSettled = openingReplay.current
          openingReplay.current = undefined
        }
        appliedSinceSeed.current = []
        // The gap may hold the read, and a message given back that was read would be sent twice.
        unreadTurns.current.clear()
        othersUnread.current.clear()
        if (box.active) {
          box.active.gap = true
        }
      } else if (state.cursor > current.cursor) {
        keepForSeed(appliedSinceSeed.current, ev)
        if (echoOf) {
          confirmEcho(unechoed.current, echoOf, ev)
        } else if (ev.type === 'user_note' && !ev.id && ev.noteId) {
          unmatchedNote(box, ev.noteId, ev.content ?? '')
        }
        forgetSettled(unechoed.current, current, state)
      }
      apply(() => state)
      const landed =
        !echoOf && state.cursor > current.cursor ? lostEcho(box, ev) : undefined
      const lostSend = landed && box.lost.get(landed)?.sent
      if (landed && lostSend) {
        takeLost(box, landed)
        if (ev.turnId && ev.type === 'user_message') {
          ownTurnIds.current.add(ev.turnId)
          trackUnread(ev.turnId, {
            localId: state.messages.at(-1)?.id,
            sent: { ...lostSend, turnId: ev.turnId },
          })
        }
      }
      const othersMessage =
        subagent || opening
          ? undefined
          : othersPrompt(ev, current, state, {
              echoOf,
              turnIds: ownTurnIds.current,
              texts: ownTexts.current,
            })
      if (ev.turnId && othersMessage) {
        othersUnread.current.set(ev.turnId, othersMessage)
      }
      const outcome =
        ev.turnId && (opening || state.cursor > current.cursor)
          ? turnOutcome(ev, current, readsReported.current)
          : null
      if (ev.turnId && outcome) {
        settleTurn(
          ev.turnId,
          outcome,
          ev.seq,
          outcome === 'stopped' ? stopLineOf(current, state) : undefined
        )
      }
      for (const effect of effects) {
        if (effect.type === 'refetch') {
          refetch()
        } else {
          onEffectRef.current(effect)
        }
      }
      // As in the terminal, its history draws a note it read: one from the main session is marked there, not here.
      if (subagent && frame.type === 'subagent_user_note') {
        onEffectRef.current({ type: 'refetch' })
      }
    },
    [
      apply,
      sessionId,
      subagent,
      settleTurn,
      trackUnread,
      box,
      openingPrompt,
      refetch,
    ]
  )

  // Commands and shell escapes wait for their own turn, as does anything sent after them.
  const steerTarget = useCallback(
    (text: string, options: SendOptions) =>
      options.steer !== false &&
      turnRunning(transcriptRef.current) &&
      !transcriptRef.current?.queued.length &&
      commands.current.size === 0 &&
      canSteerText(text)
        ? steerRef.current
        : undefined,
    []
  )

  // The view receiving the reply need not be the one that submitted the message.
  useEffect(() => {
    const accepted = (localId: string, sent: Unechoed) => {
      if (sent.queued && unechoed.current.has(localId)) {
        if (queueDiscarded(sent, detailRef.current)) {
          unechoed.current.delete(localId)
          apply(state => dropMessage(state, localId))
          return
        }
        apply(state => markQueued(state, localId))
      }
      if (sent.turnId) {
        ownTurnIds.current.add(sent.turnId)
        if (!sent.gap) {
          trackUnread(sent.turnId, { localId, sent })
        }
      }
    }
    const receive = (event: OutboxEvent) => {
      if (event.type === 'changed') {
        setSending(!!box.delivering.current)
        setOutbox([...box.waiting])
        setLost([...box.lost])
        return
      }
      const { localId, sent } = event
      if (event.type === 'started' || event.type === 'adopted') {
        if (!sent.steered) {
          ownTexts.current.add(sent.text)
        }
        apply(state =>
          appendSent(state, localId, sent, subagent, commands.current.size > 0)
        )
        return
      }
      ownTexts.current.delete(sent.text)
      if (
        event.type === 'refused' ||
        event.type === 'withdrawn' ||
        event.type === 'read'
      ) {
        if (sent.turnId) {
          ownTurnIds.current.delete(sent.turnId)
          unreadTurns.current.delete(sent.turnId)
        }
        apply(state => dropMessage(state, localId))
        if (event.type === 'refused' && subagent && !sent.steered) {
          onEffectRef.current({ type: 'refetch' })
        }
        return
      }
      accepted(localId, sent)
    }
    box.listeners.add(receive)
    return () => {
      box.listeners.delete(receive)
    }
  }, [apply, box, subagent, trackUnread])

  const dispatch = useCallback(
    async (
      localId: string,
      text: string,
      options: SendOptions,
      signal: AbortSignal,
      again?: Unechoed
    ): Promise<Delivery> => {
      const { typed, pastes, images, previews, holdLost } = options
      const previous =
        again?.previous ??
        occurrences(text, transcriptRef.current, detailRef.current)
      const hold = (sent: Unechoed, reason: string) => {
        // A stop asked for it back.
        if (!holdLost || signal.aborted) {
          return false
        }
        const since = DateTime.now().toISO()
        box.lost.set(localId, { sent, since, reason })
        publish(box, { type: 'changed' })
        return true
      }
      const sendId = again?.sendId ?? newRequestId()
      const sent: Unechoed = {
        text,
        typed,
        pastes,
        images,
        previews,
        previous,
        sendId,
        ...(commands.current.size === 0 && {
          sentAtSeq: transcriptRef.current?.cursor ?? 0,
        }),
      }
      const steerTo = steerTarget(text, options)
      if (steerTo) {
        const direction = await trySteer(
          box,
          localId,
          { ...sent, steered: true },
          steerTo,
          checkDelivery,
          signal,
          hold
        )
        if (direction !== false) {
          return direction
        }
      }
      publish(box, { type: 'started', localId, sent })
      const result = await sendRef.current(text, pastes, images, {
        sendId,
        signal,
        arrived: () => confirmLost(sent, checkDelivery),
      })
      if ('error' in result) {
        if (result.lost) {
          await confirmLost(sent, checkDelivery)
        }
        if (!sent.confirmed) {
          publish(box, { type: 'refused', localId, sent })
          if (result.lost && hold(sent, result.error)) {
            return null
          }
        }
        if (!sent.confirmed || !result.lost) {
          return {
            text: result.error,
            unreachable: result.unreachable ?? false,
          }
        }
      } else {
        if (result.turnId) {
          sent.turnId = result.turnId
        }
        sent.queued = !!result.queued
      }
      publish(box, { type: 'accepted', localId, sent })
      return null
    },
    [box, checkDelivery, steerTarget]
  )

  const enqueue = useCallback(
    (
      localId: string,
      text: string,
      { onQueued, outgoing, ...options }: SendOptions,
      again?: Unechoed
    ) => {
      const previous = box.delivering.current
      const { signal } = box.resends
      const waiting: Waiting | undefined =
        previous || outgoing
          ? {
              text,
              ...options,
              outgoing,
              since: DateTime.now().toISO(),
              steered: !!steerTarget(text, options),
            }
          : undefined
      if (waiting) {
        box.waiting.set(localId, waiting)
      }
      if (outgoing) {
        outgoing.watch(() => publish(box, { type: 'changed' }))
        returned.imageSeq =
          nextImageSeq(
            outgoing.images.map(i => i.placeholder),
            returned.imageSeq
          ) - 1
      }
      // From the start, so one behind another says when its own images fail.
      const saving =
        waiting &&
        outgoing &&
        imagesSaved(box, waiting, outgoing, () => {
          if (subagent && !mounted.current) {
            returnStalled()
          }
        })
      const run = async (): Promise<Delivery> => {
        const saved = saving ? await saving : undefined
        if (waiting) {
          if (!box.waiting.delete(localId)) {
            return 'withdrawn'
          }
          publish(box, { type: 'changed' })
        }
        // The earlier send may have failed, or its turn ended, while this one waited.
        box.sending = dispatch(
          localId,
          text,
          {
            ...options,
            ...(saved && {
              images: saved.map(i => i.ref),
              previews: saved.map(i => i.preview),
            }),
          },
          signal,
          again
        )
        const delivery = await box.sending
        if (delivery === 'withdrawn') {
          outgoing?.release()
        } else if (delivery && waiting && !mounted.current) {
          // The composer that would put it back has gone.
          const { typed, pastes } = options
          returned.give(subagent, {
            messages: [{ text: typed ?? text, pastes, outgoing }],
            reason: { text: delivery.text },
          })
          return 'withdrawn'
        }
        return delivery
      }
      const next = (previous ? previous.then(run, run) : run()).finally(() => {
        box.active = null
        box.sending = null
        if (box.delivering.current === next) {
          box.delivering.current = null
          publish(box, { type: 'changed' })
        }
      })
      box.delivering.current = next
      if (waiting) {
        waiting.delivery = next
      }
      onQueued?.(localId, next)
      publish(box, { type: 'changed' })
      return next
    },
    [box, dispatch, mounted, returned, returnStalled, steerTarget, subagent]
  )
  const deliver = useCallback(
    (text: string, options: SendOptions = {}) =>
      enqueue(`own-${++box.seq}`, text, options),
    [box, enqueue]
  )

  const retryLost = useCallback(
    async (id: string) => {
      const lost = box.lost.get(id)
      if (!lost?.reason) {
        return
      }
      const { sent } = lost
      const looking: Lost = { ...lost, reason: undefined }
      box.lost.set(id, looking)
      publish(box, { type: 'changed' })
      const arrived = await confirmLost(sent, checkDelivery)
      // It landed or was taken back meanwhile.
      if (box.lost.get(id) !== looking) {
        return
      }
      if (arrived) {
        // The read this asks for draws it, and lets go of it here.
        refetch()
        return
      }
      if (arrived === undefined) {
        box.lost.set(id, lost)
        publish(box, { type: 'changed' })
        return
      }
      box.lost.delete(id)
      const { text, typed, pastes, images, previews, steered } = sent
      const delivery = await enqueue(
        id,
        text,
        { typed, pastes, images, previews, steer: !!steered, holdLost: true },
        sent
      )
      if (delivery && delivery !== 'withdrawn') {
        returned.give(subagent, {
          messages: [asTyped(sent)],
          reason: { text: delivery.text },
        })
      }
    },
    [box, checkDelivery, enqueue, refetch, returned, subagent]
  )

  const stopResending = useCallback(() => {
    box.resends.abort()
    box.resends = new AbortController()
  }, [box])

  const sendMessage = useCallback(
    async (text: string, options?: SendOptions) => {
      const result = await deliver(text, options)
      return result && result !== 'withdrawn' ? result.text : null
    },
    [deliver]
  )

  const resolveApproval = useCallback(
    (approvalId: string) =>
      apply(state => resolveApprovalEverywhere(state, approvalId)),
    [apply]
  )

  const noteShellRun = useCallback(
    (command: string, output: string, replyId?: string) =>
      apply(state => appendShellRun(state, command, output, replyId)),
    [apply]
  )

  const showCommand = useCallback(
    (command: string) => {
      const localId = `own-${++box.seq}`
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
    [apply, box]
  )

  /** Takes back a message queued as a turn of its own, or one steered into
   *  the turn that the model has not been handed yet. */
  const withdrawal = useCallback((id: string) => {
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
  }, [])

  const canRemoveQueued = useCallback(
    (id: string) => box.waiting.has(id) || box.lost.has(id) || !!withdrawal(id),
    [box, withdrawal]
  )

  /** The message as it was sent once the machine gave it back, or the refusal. */
  const withdrawMessage = useCallback(
    async (
      id: string
    ): Promise<{ taken: PwCodeTakenBack } | { refusal: string } | null> => {
      const local = takeWaiting(box, id) ?? takeLost(box, id)
      if (local) {
        return { taken: local }
      }
      const withdrawIt = withdrawal(id)
      const sent = unechoed.current.get(id)
      if (!withdrawIt || !sent) {
        return null
      }
      const result = await withdrawIt()
      if (result.error) {
        // Its turn started first, or the model read it. The echo brings it into the
        // transcript, or this read does when the echo was missed.
        refetch()
        return { refusal: result.error }
      }
      publish(box, { type: 'withdrawn', localId: id, sent })
      return { taken: asTyped(sent) }
    },
    [box, refetch, withdrawal]
  )

  const removeQueued = useCallback(
    async (id: string) => {
      const outcome = await withdrawMessage(id)
      if (outcome && 'refusal' in outcome) {
        return outcome.refusal
      }
      outcome?.taken.outgoing?.release()
      return null
    },
    [withdrawMessage]
  )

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
      ids.unshift(...box.lost.keys())
      ids.push(...box.waiting.keys())
      // Newest first, one at a time: what the model reads or starts meanwhile is then
      // always older than what comes back, as the terminal's single withdrawal keeps it.
      const outcomes: Awaited<ReturnType<typeof withdrawMessage>>[] = []
      for (const id of ids.toReversed()) {
        outcomes.unshift(await withdrawMessage(id))
      }
      // What a turn gave back, before this began or while it waited, is older than anything
      // still waiting, and the machine holds none of it.
      const taken = handedBackRef.current
      handedBackRef.current = []
      reasonRef.current = undefined
      if (taken.length > 0) {
        publishHandedBack()
      }
      let refusal: string | null = null
      for (const outcome of outcomes) {
        if (outcome && 'taken' in outcome) {
          taken.push(outcome.taken)
        } else if (outcome) {
          refusal ??= outcome.refusal
        }
      }
      return { taken, refusal }
    } finally {
      takingBack.current = false
    }
  }, [box, withdrawMessage, publishHandedBack])

  const retryUnsent = useCallback(
    (id: string) => {
      box.waiting.get(id)?.retry?.()
      void retryLost(id)
    },
    [box, retryLost]
  )
  const handBackWaiting = useCallback(
    (ids: readonly string[]) => {
      handedBackRef.current.push(
        ...ids.flatMap(id => takeWaiting(box, id) ?? [])
      )
      publishHandedBack()
    },
    [box, publishHandedBack]
  )
  const handBackUnsent = useCallback(() => {
    if (![...box.waiting.values()].some(m => m.outgoing)) {
      return false
    }
    // What was sent after them waits behind them, and would go once they are out of its way.
    handBackWaiting([...box.waiting.keys()])
    return true
  }, [box, handBackWaiting])
  const handBackStalled = useCallback(
    () => handBackWaiting(stalledIds([...box.waiting])),
    [box, handBackWaiting]
  )

  // The opening snapshot may already cover prompt_read, which history cannot reconstruct.
  const cursor = useCallback(
    () => (openingReplay.current ? 0 : (transcriptRef.current?.cursor ?? 0)),
    []
  )
  const latest = useCallback(() => transcriptRef.current, [])

  const shown = useMemo(() => {
    let state = transcript
    for (const [id, { sent }] of lost) {
      state = state && appendLostMessage(state, sent, id)
    }
    for (const [place, [id, waiting]] of outbox.entries()) {
      if (!state) {
        break
      }
      const { text, steered, pastes, previews, outgoing } = waiting
      if (outgoing) {
        const { images } = outgoing
        state = appendUnsentMessage(
          state,
          { text, pastes, images, steered, behind: place > 0 },
          id
        )
      } else {
        const append = steered ? appendSteeredMessage : queueOwnMessage
        state = append(state, text, id, pastes, previews)
      }
    }
    return state
  }, [transcript, outbox, lost])
  const unsent = useMemo(
    () => [
      ...lost.flatMap(([id, { sent, since, reason }]) =>
        reason
          ? [{ id, since, lost: reason, images: sent.images?.length ?? 0 }]
          : []
      ),
      ...outbox.flatMap(([id, { outgoing, since, failure }]) =>
        outgoing ? [{ id, since, failure, images: outgoing.images.length }] : []
      ),
    ],
    [outbox, lost]
  )
  const stalled = useMemo(() => new Set(stalledIds(outbox)), [outbox])

  return {
    transcript: shown,
    streamingStore,
    sending,
    onEvent,
    sendMessage,
    deliver,
    delivering,
    stopResending,
    sendNowQueue: box.sendNowQueue,
    resolveApproval,
    noteShellRun,
    showCommand,
    canRemoveQueued,
    removeQueued,
    takeBackPending,
    unsent,
    stalled,
    retryUnsent,
    handBackUnsent,
    handBackStalled,
    restorePrompt,
    handedBack: handedBack.count,
    handedBackShown: handedBack.shown,
    unreadOpening: handedBack.opening ? openingPrompt : undefined,
    dropShownHandedBack,
    cursor,
    latest,
  }
}
