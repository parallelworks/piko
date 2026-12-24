import type {
  ApprovalAnswerValue,
  ChatMessage,
  MessagePaste,
  StreamingStore,
} from '@parallelworks/ui/ai/headless'
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import type { KeyedMutator } from 'swr'
import type { PwCodeResult, Schemas } from './apiClient'
import { steerMayHaveLanded } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeReturnReason, returnedMessages } from './returnedMessages'
import { nextImageSeq } from './useComposerImages'
import { returnReason } from './useUnsentMessages'
import { sessionImageUrl } from './images'
import { isUnreachableError } from './machine'
import { usePwCodeTranslations } from './messages'
import {
  useCompactionNotice,
  useRecapNotice,
  useTranscriptWords,
} from './notices'
import { type Resending, sendOnce } from './sendOnce'
import { isSession, sharedStoreCopy } from './session'
import { changesSubagents } from './sessionEvents'
import { pasteRefs, patchSessionNames } from './sessionsApi'
import { shellCount, useShellsNote } from './shells'
import {
  type GoalNotice,
  initialTranscript,
  noteOnLastTurnEnd,
  pendingApprovals,
  pendingMessages,
  type StreamEffect,
  subagentOfFrame,
  type TranscriptState,
} from './transcript'
import type { PwCodeImageRef, PwCodeSessionState } from './types'
import { typedPrompts } from './useComposer'
import { useEarlierHistory } from './useEarlierHistory'
import {
  type PwCodeOpeningPrompt,
  type PwCodeSteerResult,
  type PwCodeWithdrawResult,
  usePwCodeTranscript,
} from './useTranscript'

type Session = Schemas['AgentSession']
type SessionDetail = Schemas['AgentSessionDetail']
type SessionsResponse = Schemas['AgentSessionsResponse']
type StreamEvent = Schemas['AgentStreamEvent']

const NO_SHELLS: Schemas['Shell'][] = []

/** Reads the background commands again whenever a state frame's count of them
 *  differs from the last one's, or for the first, from the list already held. */
function useShellsFollow(
  refresh: () => void,
  shells: readonly Schemas['Shell'][]
): (ev: StreamEvent) => void {
  const held = useRef(shells)
  held.current = shells
  const last = useRef<string | null>(null)
  return useCallback(
    (ev: StreamEvent) => {
      if (ev.type !== 'state' || !ev.state) {
        return
      }
      const count = `${ev.state.backgroundShells ?? 0}/${ev.state.backgroundMonitors ?? 0}`
      if (count !== (last.current ?? shellCount(held.current))) {
        refresh()
      }
      last.current = count
    },
    [refresh]
  )
}

/** `end` with `shells` noted on its last turn's line while the conversation is
 *  `idle`; `end` itself when there is nothing to note. */
function useShellsNoted(
  end: ReturnType<typeof transcriptMessages>,
  shells: readonly Schemas['Shell'][],
  idle: boolean
): ReturnType<typeof transcriptMessages> {
  const note = useShellsNote(idle ? shells : NO_SHELLS)
  const { messages } = end
  const noted = useMemo(
    () => noteOnLastTurnEnd(messages, note),
    [messages, note]
  )
  return noted === messages
    ? end
    : {
        ...end,
        messages: noted,
        all: [...noted, ...end.all.slice(messages.length)],
      }
}

/** A word for the reader above the composer, until they dismiss it. */
export interface PwCodeNotice {
  text: string
  warn: boolean
  /** Said because the machine could not be reached, so it goes once the machine answers. */
  unreachable?: boolean | undefined
}

/** How a main or subagent conversation stands in a list of them. */
export type PwCodeConversationState = 'approval' | 'running' | 'idle'

/** A transcript's messages as a view draws them: those it holds, then the one
 *  streaming, then those still waiting to be taken. */
export function transcriptMessages(transcript: TranscriptState | null): {
  messages: ChatMessage[]
  queued: ChatMessage[]
  all: ChatMessage[]
  streaming: ChatMessage | null
} {
  const messages = transcript?.messages ?? []
  const queued = transcript ? pendingMessages(transcript) : []
  const streaming = transcript?.streaming ?? null
  const all = transcript
    ? [...messages, ...(streaming ? [streaming] : []), ...queued]
    : messages
  return { messages, queued, all, streaming }
}

/** A direction that got no answer may have landed, so it reads as lost, never as refused. */
export async function directionOutcome(
  request: () => Promise<PwCodeResult<Schemas['AgentDirectionDelivered']>>,
  lost: string,
  describeError: (error: unknown) => string
): Promise<PwCodeSteerResult> {
  try {
    const { data, error } = await request()
    if (!error) {
      return { delivered: !!data?.delivered, id: data?.id }
    }
    return steerMayHaveLanded(error)
      ? { lost }
      : { error: describeError(error) }
  } catch {
    return { lost }
  }
}

/** Taking back a direction is refused once the model read it, and a lost connection refuses it too. */
export async function withdrawalOutcome(
  noteId: string,
  request: () => Promise<PwCodeResult<Schemas['AgentDirectionWithdrawn']>>,
  alreadyRead: string,
  describeError: (error: unknown) => string
): Promise<PwCodeWithdrawResult> {
  try {
    const { data, error } = await request()
    if (error) {
      return { error: describeError(error) }
    }
    return data?.withdrawn?.includes(noteId) ? {} : { error: alreadyRead }
  } catch (error) {
    return { error: describeError(error) }
  }
}

/** What a frame says of the main conversation's own turn; null leaves it to the refetched detail, undefined says nothing. */
function mainTurnAfter(ev: StreamEvent): boolean | null | undefined {
  if (ev.type === 'replay_truncated') {
    // The frame that ended the turn may be in the gap.
    return null
  }
  if (ev.id) {
    return undefined
  }
  if (ev.type === 'user_message' || ev.type === 'turn_start') {
    return true
  }
  // An error outside any turn names none, and ends none.
  if (ev.turnId && (ev.type === 'done' || ev.type === 'error')) {
    return false
  }
  return undefined
}

/** The end of a conversation, drawn while the rest of its transcript is still
 *  arriving: nothing is live until the whole of it has. It stays until the
 *  whole is drawn in its place, a render after it arrives. */
function useConversationEnd(
  transcript: TranscriptState | null,
  preview: SessionDetail | undefined,
  {
    goalNotice,
    ...notices
  }: Omit<
    NonNullable<Parameters<typeof initialTranscript>[1]>,
    'goalNotice'
  > & {
    goalNotice: GoalNotice | undefined
  }
): ReturnType<typeof transcriptMessages> | null {
  const [held, setHeld] = useState(preview)
  if (preview && preview !== held) {
    setHeld(preview)
  }
  const end = transcript ? undefined : (preview ?? held)
  const { compactionNotice, recapNotice, words, imageUrl } = notices
  return useMemo(() => {
    if (!end) {
      return null
    }
    // Nothing in it can be answered yet, so what waits on the reader is left
    // to the whole conversation: an answer given here would settle nothing
    // on the page, and could be given twice.
    return transcriptMessages(
      initialTranscript(
        { ...end, approvals: [] },
        {
          ...(goalNotice ? { goalNotice } : {}),
          compactionNotice,
          recapNotice,
          words,
          imageUrl,
        }
      )
    )
  }, [end, goalNotice, compactionNotice, recapNotice, words, imageUrl])
}

/** The transcript's store of the reply being written, holding the reply of
 *  the end drawn early until the whole conversation's takes its place: one
 *  store throughout, so the row that draws the reply is drawn once. */
function useEarlyReply(
  store: StreamingStore,
  early: ChatMessage | null
): StreamingStore {
  const earlyRef = useRef(early)
  const listeners = useRef(new Set<() => void>())
  const [held] = useState<StreamingStore>(() => ({
    subscribe: listener => {
      listeners.current.add(listener)
      const stop = store.subscribe(listener)
      return () => {
        listeners.current.delete(listener)
        stop()
      }
    },
    getSnapshot: () => earlyRef.current ?? store.getSnapshot(),
  }))
  useLayoutEffect(() => {
    if (earlyRef.current === early) {
      return
    }
    earlyRef.current = early
    for (const listener of listeners.current) {
      listener()
    }
  }, [early])
  return held
}

/** An open session's conversation: its live transcript, sends routed to the
 *  machine, approvals, the notice above the composer, and its subagents. The
 *  host reads the listing and the session (`api.useSessions`,
 *  `api.useSessionDetail`) and opens the feed with `api.useSessionEvents`,
 *  handing it `onEvent` and, once the detail is this visit's own, `cursor`. */
export function usePwCodeConversation({
  api,
  machine,
  sessionId,
  sessions,
  detail: read,
  describeError,
  notify,
  onCleared,
  onMoved,
  goalNotice,
  replyApart,
}: {
  api: PwCodeApi
  machine: string
  sessionId: string
  /** The listing, as `api.useSessions` reads it. */
  sessions: {
    data: SessionsResponse | undefined
    error?: unknown
    mutate: KeyedMutator<SessionsResponse>
  }
  /** The session, as `api.useSessionDetail` reads it. */
  detail: {
    data: SessionDetail | undefined
    preview?: SessionDetail | undefined
    openingPrompt?: PwCodeOpeningPrompt | undefined
    mutate: () => Promise<unknown>
  }
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
  /** Tells the reader something in passing, such as in a toast. */
  notify: (text: string) => void
  /** Shows the session that a clear made elsewhere started in place of this one. */
  onCleared: (newId: string) => void
  /** Shows the copy of this session the listing now has from a shared store. */
  onMoved: (copy: Session) => void
  goalNotice?: GoalNotice
  /** As `usePwCodeTranscript` takes it: frames that only add to what the
   *  reply says reach `streamingStore` alone, and `streaming` and `all` keep
   *  the reply as the last frame that changed more. */
  replyApart?: boolean | undefined
}) {
  const t = usePwCodeTranslations('agents')
  const { data: list, mutate: mutateSessions } = sessions
  // The listing as drawn, or as a frame has renamed it since: frames applied together are not drawn between.
  const listNow = useRef(list)
  listNow.current = list
  const { data: detail, mutate, preview } = read
  const sendsNamed = !!list?.machines?.find(m => m.id === machine)?.sendIds
  const listed = list?.sessions?.find(s => isSession(s, machine, sessionId))
  // The listed row first: the detail is not revalidated, so it would keep a
  // name or archive the listing has since changed.
  const session: Session | undefined = listed ?? detail
  const moved = sharedStoreCopy(list, machine, sessionId)
  const onMovedRef = useRef(onMoved)
  onMovedRef.current = onMoved
  useEffect(() => {
    if (moved) {
      onMovedRef.current(moved)
    }
  }, [moved])

  const [liveState, setLiveState] = useState<PwCodeSessionState | null>(null)
  const [notice, setNotice] = useState<
    (PwCodeNotice & { sendNow?: boolean }) | null
  >(null)
  const errorNotice = useCallback(
    (error: unknown) => ({
      text: describeError(error),
      warn: true,
      unreachable: isUnreachableError(error),
    }),
    [describeError]
  )
  const showError = useCallback(
    (error: unknown) => setNotice(errorNotice(error)),
    [errorNotice]
  )
  const setSendNowRefusal = useCallback(
    (error: unknown) => {
      if (error === null) {
        setNotice(current => (current?.sendNow ? null : current))
      } else {
        setNotice({ ...errorNotice(error), sendNow: true })
      }
    },
    [errorNotice]
  )
  const warn = useCallback(
    (text: string, unreachable?: boolean) =>
      setNotice(
        unreachable === undefined
          ? { text, warn: true }
          : { text, warn: true, unreachable }
      ),
    []
  )
  const dismissNotice = useCallback(() => setNotice(null), [])
  // Saying the machine cannot be reached is wrong once it answers again.
  const reached = useCallback(
    () => setNotice(current => (current?.unreachable ? null : current)),
    []
  )

  const runEffect = useCallback(
    (effect: StreamEffect) => {
      switch (effect.type) {
        case 'refetch':
          void mutate()
          break
        case 'cleared':
          notify(t('detail.cleared'))
          onCleared(effect.newId)
          break
        case 'state': {
          setLiveState(effect.state)
          const names = {
            name: effect.state.name ?? '',
            autoName: effect.state.autoName ?? '',
          }
          // Any mutation discards a listing read still in flight, so one that renames nothing is not made.
          const renamed = patchSessionNames(
            listNow.current,
            machine,
            sessionId,
            names
          )
          if (renamed !== listNow.current) {
            listNow.current = renamed
            void mutateSessions(
              current => patchSessionNames(current, machine, sessionId, names),
              { revalidate: false }
            )
          }
          break
        }
        case 'notice':
          setNotice({ text: effect.text, warn: effect.warn })
          break
        default:
          break
      }
    },
    [machine, sessionId, mutate, mutateSessions, notify, onCleared, t]
  )

  const postMessage = useCallback(
    async (
      text: string,
      pastes?: MessagePaste[],
      images?: PwCodeImageRef[],
      resending?: Resending
    ) => {
      try {
        const { data, error } = await sendOnce(
          name =>
            api.sendMessage(machine, sessionId, {
              text,
              ...pasteRefs(pastes),
              ...(images ? { images } : {}),
              ...name,
            }),
          sendsNamed,
          resending
        )
        if (error) {
          return {
            error: describeError(error),
            unreachable: isUnreachableError(error),
            lost: steerMayHaveLanded(error),
          }
        }
        return { turnId: data?.turnId, queued: data?.queued }
      } catch (error) {
        return { error: describeError(error), lost: true }
      }
    },
    [api, describeError, machine, sendsNamed, sessionId]
  )

  // A lost connection throws, and one withdrawal throwing would lose the messages the others took back.
  const withdrawQueued = useCallback(
    async (turnId: string) => {
      try {
        const { error } = await api.withdrawQueued(machine, sessionId, turnId)
        return error ? { error: describeError(error) } : {}
      } catch (error) {
        return { error: describeError(error) }
      }
    },
    [api, describeError, machine, sessionId]
  )

  const postDirection = useCallback(
    (
      text: string,
      pastes?: MessagePaste[],
      images?: PwCodeImageRef[],
      resending?: Resending
    ) =>
      directionOutcome(
        () =>
          sendOnce(
            name =>
              api.steer(machine, sessionId, {
                text,
                ...pasteRefs(pastes),
                ...(images ? { images } : {}),
                ...name,
              }),
            sendsNamed,
            resending
          ),
        t('detail.steerUncertain'),
        describeError
      ),
    [api, describeError, machine, sendsNamed, sessionId, t]
  )

  const withdrawDirection = useCallback(
    (noteId: string) =>
      withdrawalOutcome(
        noteId,
        () => api.withdrawDirection(machine, sessionId, [noteId]),
        t('detail.steerAlreadyRead'),
        describeError
      ),
    [api, describeError, machine, sessionId, t]
  )

  const compactionNotice = useCompactionNotice()
  const recapNotice = useRecapNotice()
  const words = useTranscriptWords()
  const imageUrl = useCallback(
    (ref: string) => sessionImageUrl(machine, sessionId, ref),
    [machine, sessionId]
  )
  const history = useMemo(
    () => api.sessionHistory(machine, sessionId),
    [api, machine, sessionId]
  )
  const onReturned = useCallback(
    (reason: PwCodeReturnReason) =>
      warn(returnReason(reason, describeError, t)),
    [describeError, t, warn]
  )
  const onStranded = useCallback(
    () => warn(t('detail.subagentMessageUnsent')),
    [t, warn]
  )
  const checkDelivery = useCallback(
    () => api.readSessionDetail(machine, sessionId),
    [api, machine, sessionId]
  )
  const {
    transcript,
    streamingStore,
    sending,
    onEvent: applyEvent,
    deliver,
    delivering,
    stopResending,
    sendNowQueue,
    resolveApproval,
    noteShellRun,
    showCommand,
    canRemoveQueued,
    removeQueued: removeFromTranscript,
    takeBackPending,
    unsent,
    stalled,
    retryUnsent,
    handBackUnsent,
    handBackStalled,
    restorePrompt,
    handedBack,
    handedBackShown,
    unreadOpening,
    dropShownHandedBack,
    cursor,
    latest,
  } = usePwCodeTranscript({
    sessionId,
    detail,
    openingPrompt: read.openingPrompt,
    history,
    onReturned,
    onStranded,
    checkDelivery,
    send: postMessage,
    steer: postDirection,
    withdraw: withdrawQueued,
    withdrawDirection,
    onEffect: runEffect,
    ...(goalNotice ? { goalNotice } : {}),
    compactionNotice,
    recapNotice,
    words,
    imageUrl,
    replyApart,
  })

  const removeQueued = useCallback(
    async (id: string) => {
      const refusal = await removeFromTranscript(id)
      if (refusal) {
        setNotice({ text: refusal, warn: true })
      }
    },
    [removeFromTranscript]
  )

  const answerApproval = useCallback(
    async (approvalId: string, answer: ApprovalAnswerValue) => {
      const refusal = await api.answerApproval(
        machine,
        sessionId,
        approvalId,
        answer
      )
      if (refusal) {
        showError(refusal)
        return
      }
      setNotice(null)
      resolveApproval(approvalId)
    },
    [api, showError, resolveApproval, machine, sessionId]
  )

  const notElsewhere = !!detail && detail.status !== 'live_elsewhere'
  const { subagents, refresh: refreshSubagents } = api.useSubagents(
    machine,
    sessionId,
    notElsewhere
  )
  const { shells, refresh: refreshShells } = api.useBackgroundShells(
    machine,
    sessionId,
    notElsewhere
  )
  const followShells = useShellsFollow(refreshShells, shells)
  // A subagent's view reads the feed the main conversation does.
  const feedListeners = useRef(new Set<(ev: StreamEvent) => void>())
  const subscribe = useCallback((listener: (ev: StreamEvent) => void) => {
    feedListeners.current.add(listener)
    return () => {
      feedListeners.current.delete(listener)
    }
  }, [])
  // By subagent, `''` for all of them: the last frame handed out that its view applies.
  const subagentSeqs = useRef(new Map<string, number>())
  const approvalsAsked = useRef(new Map<string, string>())
  const subagentCursor = useCallback(
    (subId: string) =>
      Math.max(
        subagentSeqs.current.get(subId) ?? 0,
        subagentSeqs.current.get('') ?? 0
      ),
    []
  )
  // Whether the main conversation's own turn runs, as the feed last said; the fetch's word until it has.
  const [mainTurn, setMainTurn] = useState<boolean | null>(null)
  // A turn someone prompted on a subagent has no frame of its own to start it; its first frame is the first word of it.
  const childTurns = useRef(new Set<string>())
  const onEvent = useCallback(
    (ev: StreamEvent) => {
      applyEvent(ev)
      const concerned = subagentOfFrame(ev, approvalsAsked.current)
      if (
        concerned !== undefined &&
        ev.seq > (subagentSeqs.current.get(concerned) ?? 0)
      ) {
        subagentSeqs.current.set(concerned, ev.seq)
      }
      for (const listener of feedListeners.current) {
        listener(ev)
      }
      const said = mainTurnAfter(ev)
      if (said !== undefined) {
        setMainTurn(said)
      }
      const childTurn = ev.id ? ev.turnId : undefined
      const started = !!childTurn && !childTurns.current.has(childTurn)
      if (childTurn) {
        childTurns.current.add(childTurn)
      }
      if (started || changesSubagents(ev)) {
        refreshSubagents()
      }
      followShells(ev)
    },
    [applyEvent, refreshSubagents, followShells]
  )

  const stopShell = useCallback(
    async (shellId: string) => {
      const refusal = await api.stopBackgroundShell(machine, sessionId, shellId)
      if (refusal) {
        showError(refusal)
      }
      refreshShells()
    },
    [api, machine, sessionId, showError, refreshShells]
  )

  const stopSubagent = useCallback(
    async (id: string) => {
      const refusal = await api.stopSubagent(machine, sessionId, id)
      if (refusal) {
        showError(refusal)
      }
    },
    [api, machine, sessionId, showError]
  )
  const stopAllSubagents = useCallback(async () => {
    const refusal = await api.stopAllSubagents(machine, sessionId)
    if (refusal) {
      showError(refusal)
    }
  }, [api, machine, sessionId, showError])
  /** Resolves to whether the machine took the subagent off the list. */
  const dismissSubagent = useCallback(
    async (id: string): Promise<boolean> => {
      const refusal = await api.dismissSubagent(machine, sessionId, id)
      if (refusal) {
        showError(refusal)
        return false
      }
      refreshSubagents()
      return true
    },
    [api, machine, sessionId, showError, refreshSubagents]
  )

  // A state frame without a goal or directories has none, so the fetch's are not the fallback.
  const goal = liveState ? liveState.goal : detail?.goal
  const addDirs = liveState ? liveState.addDirs : detail?.addDirs
  const allowedDirs = liveState ? liveState.allowedDirs : detail?.allowedDirs
  const context = liveState ? liveState.context : detail?.context

  const steered = new Set(
    transcript
      ? [...transcript.notes, ...transcript.steered].map(m => m.id)
      : []
  )
  // A subagent's approval shows in the main transcript too, and reads there as a turn under way; the main conversation waits only on its own.
  const mainWaits =
    !!transcript && pendingApprovals(transcript).some(p => !p.agent)
  const mainRuns = mainTurn ?? !!detail?.turnId
  const mainState: PwCodeConversationState = mainWaits
    ? 'approval'
    : mainRuns
      ? 'running'
      : 'idle'

  const early = useConversationEnd(transcript, preview, {
    goalNotice,
    compactionNotice,
    recapNotice,
    words,
    imageUrl,
  })
  // Once it shows, as a host may draw the composer anew then, and the listing has answered:
  // a session a shared store moved leaves it for the copy shown in its place.
  const listingAnswered = !!list || sessions.error !== undefined
  const takesBranchDraft =
    (!!detail || early !== null) && listingAnswered && !moved
  useEffect(() => {
    if (!takesBranchDraft) {
      return
    }
    const draft = api.takeBranchDraft(sessionId)
    if (draft) {
      restorePrompt(draft)
    }
  }, [api, takesBranchDraft, sessionId, restorePrompt])
  // As in the terminal, the last turn's line says what it left running, until another turn starts.
  const shown = useShellsNoted(
    early ?? transcriptMessages(transcript),
    shells,
    mainState === 'idle'
  )
  const replyStore = useEarlyReply(streamingStore, early?.streaming ?? null)
  const earlier = useEarlierHistory({ history, transcript, latest, detail })
  // What pages above the end hold, the end's own word on what came before it already says.
  const typed = useMemo(
    () => [
      ...(detail?.earlier?.prompts ?? []),
      ...typedPrompts(
        (transcript?.messages ?? []).slice(transcript?.paged ?? 0)
      ),
    ],
    [detail?.earlier?.prompts, transcript?.messages, transcript?.paged]
  )

  return {
    /** The session as the listing has it, or as its fetch does until then. */
    session,
    detail,
    /** The session's state as its last state frame said, until which the detail stands. */
    liveState,
    goal,
    addDirs,
    allowedDirs,
    context,
    refetch: mutate,
    transcript,
    ...shown,
    /** The reply being written as of the last frame, for `SessionView`'s `streamingStore`. */
    streamingStore: replyStore,
    /** Only the end of the conversation is drawn: the rest of its transcript is still arriving. */
    endOnly: early !== null,
    /** The history before the messages held, read as the reader asks for it. */
    earlier,
    /** Every prompt typed into the conversation, oldest first, for the composer to recall. */
    typed,
    /** The highest image number that neither the messages held nor a composer
     *  knows of: the history before them names it, or a message that waits or was sent from another view. */
    imageSeq:
      nextImageSeq(
        shown.queued.map(m => m.content),
        Math.max(
          returnedMessages(history).imageSeq,
          detail?.earlier?.imageSeq ?? 0
        )
      ) - 1 || detail?.earlier?.imageSeq,
    sending,
    /** Hands each frame of the session's feed to the transcript and the subagent views. */
    onEvent,
    /** Where the feed resumes from. */
    cursor,
    /** Hands every frame of the feed to `listener` until the returned call, as a subagent's view reads it. */
    subscribe,
    /** The last frame `subscribe` handed out that the view of subagent
     *  `subId` applies, for `usePwCodeSubagent`'s `subagentCursor`. */
    subagentCursor,
    notice,
    dismissNotice,
    warn,
    showError,
    /** Takes back a notice that the machine could not be reached, once it answers. */
    reached,
    deliver,
    delivering,
    stopResending,
    sendNowQueue,
    setSendNowRefusal,
    noteShellRun,
    showCommand,
    canRemoveQueued,
    removeQueued,
    /** Takes back every message the machine still holds, with the first refusal. */
    takeBackPending,
    /** Messages drawn in the transcript whose images have yet to go; `usePwCodeComposer` words them. */
    unsent,
    stalled,
    /** The transcript as it stands now, read outside render. */
    latest,
    /** Sends up again the images of a message they failed for, then the message. */
    retryUnsent,
    /** Gives back every message waiting on images still to go, as a stop does. */
    handBackUnsent,
    /** Gives back only those stuck behind images that failed. */
    handBackStalled,
    /** Words a refusal or failure for the reader. */
    describeError,
    restorePrompt,
    /** Messages a turn failed or stopped on before the model read them, which go back to the composer. */
    handedBack,
    /** A message waiting to come back is one a failed turn left drawn where it was sent. */
    handedBackShown,
    /** The session's first message, while it is all that waits to come back. */
    unreadOpening,
    /** Lets go of what failed turns gave back, which stays in the transcript. */
    dropShownHandedBack,
    /** Whether a queued message goes into the running turn's next step or waits for its reply. */
    queueDelivery: (id: string): 'nextStep' | 'afterReply' =>
      steered.has(id) ? 'nextStep' : 'afterReply',
    answerApproval,
    subagents,
    refreshSubagents,
    stopSubagent,
    stopAllSubagents,
    dismissSubagent,
    /** The background commands still running, oldest first. */
    shells,
    stopShell,
    mainState,
  }
}

export type PwCodeConversation = ReturnType<typeof usePwCodeConversation>
