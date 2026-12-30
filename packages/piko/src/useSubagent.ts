import type {
  ApprovalAnswerValue,
  MessagePaste,
} from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  type PwCodeSwitcherAgent,
  switcherAgent,
  useAgentTypeLabel,
} from './agentSwitcher'
import type { Schemas } from './apiClient'
import { shellCommand, slashAction } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { sessionImageUrl } from './images'
import { loadFailure } from './loadError'
import { usePwCodeTranslations } from './messages'
import { useTranscriptWords } from './notices'
import {
  pendingApprovals,
  type StreamEffect,
  subagentSessionDetail,
  turnRunning,
} from './transcript'
import {
  directionOutcome,
  transcriptMessages,
  withdrawalOutcome,
} from './useConversation'
import { canTakeBack, usePwCodeTranscript } from './useTranscript'
import { modelLabel, unlistedModelName } from './models'
import { type Resending, sendOnce } from './sendOnce'
import { sessionDraftKey, workingActivity } from './sessionScreen'
import { useEarlierHistory, useTypedPrompts } from './useEarlierHistory'
import { pasteRefs } from './sessionsApi'
import type { PwCodeImageRef, PwCodeSubagentUsage } from './types'
import {
  type PwCodeMessageImages,
  useTakeBackImages,
  withImagePlaceholders,
} from './useComposerImages'
import { type OnQueued, useSendNow } from './useSendNow'
import type { PwCodeReturnReason } from './returnedMessages'
import { returnReason, useUnsentMessages } from './useUnsentMessages'
import { composerState } from './wording'

// What a running subagent is sent goes into its next step: none of it waits for a reply.
const nextStep = (_id: string): 'nextStep' | 'afterReply' => 'nextStep'

/** One subagent's conversation in place of the main one: its transcript, kept
 *  current from the session's feed, and a composer that talks to it. Commands
 *  and `!` stay with the main conversation's composer. The host reads the
 *  subagent with `api.useSubagentDetail`. */
export function usePwCodeSubagent({
  api,
  machine,
  sessionId,
  subId,
  subagent,
  listed,
  usage,
  subscribe,
  subagentCursor,
  loadPalette,
  describeError,
  sessionLock,
  modelNames,
  images,
  onSent,
  replyApart,
  showsUnsent = false,
}: {
  api: PwCodeApi
  machine: string
  sessionId: string
  subId: string
  /** The subagent, as `api.useSubagentDetail` reads it. */
  subagent: {
    data: Schemas['SubagentDetail'] | undefined
    error?: unknown
    refresh: () => void
  }
  /** Its row in the session's switcher, which the feed keeps current; its own read stands in until the list has it. */
  listed: PwCodeSwitcherAgent | undefined
  /** Its tokens as the session's feed last counted them. */
  usage: PwCodeSubagentUsage | undefined
  /** Hands over each frame of the session's feed until the returned call: the main conversation's `subscribe`. */
  subscribe: (listener: (ev: Schemas['AgentStreamEvent']) => void) => () => void
  /** The last frame `subscribe` handed out that a subagent's view applies:
   *  the main conversation's `subagentCursor`. A first read of the subagent
   *  from before one this view never got, as a read started ahead
   *  (`api.preloadSubagentDetail`) can be, is read again. */
  subagentCursor?: ((subId: string) => number) | undefined
  /** The session's palette, which says what typed text is a command. */
  loadPalette: () => Promise<Schemas['AgentPalette'] | null>
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
  /** Why nothing can be sent to the session at all, such as an unreachable machine. */
  sessionLock: { placeholder: string; hint: string } | null
  /** Names the session gives its models, as its state frames carry them. */
  modelNames?: Readonly<Record<string, string>> | undefined
  /** The images waiting to go with the next message, as `useComposerImages`
   *  holds them for this composer, numbered with the session's other
   *  composers through its `numbering`. */
  images?: PwCodeMessageImages | undefined
  /** The subagent took a message, so the session's list of them reads differently. */
  onSent: () => void
  /** As `usePwCodeTranscript` takes it: frames that only add to what its
   *  reply says reach `streamingStore` alone, and `streaming` and `all` keep
   *  the reply as the last frame that changed more. */
  replyApart?: boolean | undefined
  /** As `usePwCodeComposer` takes it, for images that did not go up: a message
   *  no answer came for goes back to the composer. */
  showsUnsent?: boolean | undefined
}) {
  const t = usePwCodeTranslations('agents')
  const typeLabel = useAgentTypeLabel()
  const { data, error, refresh } = subagent
  const known = listed ?? (data ? switcherAgent(data, usage) : undefined)
  const name = known ? typeLabel(known.agentType) : ''
  const detail = useMemo(
    () => (data ? subagentSessionDetail(data) : undefined),
    [data]
  )
  const [notice, setNotice] = useState<string | { sendNow: string } | null>(
    null
  )

  const sendsNamed = !!api.useMachine(machine).machine?.sendIds
  const postMessage = useCallback(
    async (
      text: string,
      sent?: MessagePaste[],
      images?: PwCodeImageRef[],
      resending?: Resending
    ) => {
      try {
        const { data: accepted, error: refusal } = await sendOnce(
          name =>
            api.messageSubagent(machine, sessionId, subId, {
              text,
              ...pasteRefs(sent),
              ...(images?.length ? { images } : {}),
              ...name,
            }),
          sendsNamed,
          resending
        )
        return refusal
          ? { error: describeError(refusal) }
          : { turnId: accepted?.turnId }
      } catch (thrown) {
        return { error: describeError(thrown) }
      }
    },
    [api, describeError, machine, sendsNamed, sessionId, subId]
  )

  const postDirection = useCallback(
    (
      text: string,
      sent?: MessagePaste[],
      images?: PwCodeImageRef[],
      resending?: Resending
    ) =>
      directionOutcome(
        () =>
          sendOnce(
            name =>
              api.steerSubagent(machine, sessionId, subId, {
                text,
                ...pasteRefs(sent),
                ...(images?.length ? { images } : {}),
                ...name,
              }),
            sendsNamed,
            resending
          ),
        t('detail.steerUncertain'),
        describeError
      ),
    [api, describeError, machine, sendsNamed, sessionId, subId, t]
  )

  const withdrawDirection = useCallback(
    (noteId: string) =>
      withdrawalOutcome(
        noteId,
        () =>
          api.withdrawSubagentDirection(machine, sessionId, subId, [noteId]),
        t('detail.steerAlreadyRead'),
        describeError
      ),
    [api, describeError, machine, sessionId, subId, t]
  )

  const runEffect = useCallback(
    (effect: StreamEffect) => {
      if (effect.type === 'refetch') {
        refresh()
      }
    },
    [refresh]
  )
  const words = useTranscriptWords()
  const session = useMemo(
    () => api.sessionHistory(machine, sessionId),
    [api, machine, sessionId]
  )
  const history = useMemo(
    () => api.sessionHistory(machine, sessionId, subId),
    [api, machine, sessionId, subId]
  )
  const onReturned = useCallback(
    (reason: PwCodeReturnReason) =>
      setNotice(returnReason(reason, describeError, t)),
    [describeError, t]
  )
  const imageUrl = useCallback(
    (ref: string) => sessionImageUrl(machine, sessionId, ref),
    [machine, sessionId]
  )
  const {
    transcript,
    streamingStore,
    sending,
    onEvent,
    deliver,
    delivering,
    stopResending,
    sendNowQueue,
    resolveApproval,
    canRemoveQueued,
    removeQueued: removeFromTranscript,
    takeBackPending,
    unsent,
    stalled,
    retryUnsent,
    handBackUnsent,
    handBackStalled,
    latest,
    handedBack,
    handedBackShown,
    dropShownHandedBack,
  } = usePwCodeTranscript({
    subagent: subId,
    history,
    session,
    onReturned,
    detail,
    send: postMessage,
    steer: postDirection,
    withdrawDirection,
    onEffect: runEffect,
    words,
    imageUrl,
    replyApart,
  })
  const cursorRef = useRef(subagentCursor)
  cursorRef.current = subagentCursor
  // Where the feed stood for this subagent when this view began to follow it; null once the first read is checked against it.
  const followedFrom = useRef<number | null | undefined>(undefined)
  useEffect(() => {
    if (followedFrom.current === undefined) {
      followedFrom.current = cursorRef.current?.(subId) ?? null
    }
    return subscribe(onEvent)
  }, [subscribe, onEvent, subId])
  const readAt = data?.lastSeq
  useEffect(() => {
    const from = followedFrom.current
    if (readAt === undefined || from === undefined || from === null) {
      return
    }
    followedFrom.current = null
    if (readAt < from) {
      refresh()
    }
  }, [readAt, refresh])

  const removeQueued = useCallback(
    async (id: string) => {
      const refusal = await removeFromTranscript(id)
      if (refusal) {
        setNotice(refusal)
      }
    },
    [removeFromTranscript]
  )

  // A message a failed turn left drawn keeps its images until the composer places it.
  const takenBack = useTakeBackImages(images)
  const backWithImages = takenBack.back
  const takeBack = useCallback(async () => {
    const { taken, refusal } = await takeBackPending()
    if (refusal) {
      setNotice(refusal)
    }
    return backWithImages(taken)
  }, [backWithImages, takeBackPending])

  const messages = transcriptMessages(transcript)
  const earlier = useEarlierHistory({ history, transcript, latest, detail })
  const typed = useTypedPrompts(detail, transcript)
  const { statuses: unsentStatuses, uploading } = useUnsentMessages({
    unsent,
    queued: messages.queued,
    showsUnsent,
    handBack: handBackStalled,
    describeError,
    warn: setNotice,
  })
  const running = transcript
    ? turnRunning(transcript)
    : known?.status === 'running'
  const working = running && !sessionLock
  const postNow = useCallback(
    () => api.sendSubagentDirectionNow(machine, sessionId, subId),
    [api, machine, sessionId, subId]
  )
  const setSendNowRefusal = useCallback(
    (refusal: unknown) => {
      if (refusal === null) {
        setNotice(current => (typeof current === 'string' ? current : null))
      } else {
        setNotice({ sendNow: describeError(refusal) })
      }
    },
    [describeError]
  )
  const sendImages = images?.send
  const putBackImages = images?.putBack
  const sendTyped = useCallback(
    async (
      typed: string,
      sent?: MessagePaste[],
      onQueued?: OnQueued
    ): Promise<boolean | 'withdrawn'> => {
      // Commands and `!` act on the session, which the main conversation's composer runs.
      const command =
        shellCommand(typed) !== null ||
        (typed.trimStart().startsWith('/') &&
          slashAction(typed, await loadPalette().catch(() => null)).kind !==
            'message')
      if (command) {
        setNotice(t('switcher.commandsOnMain'))
        return false
      }
      const outgoing = sendImages?.()
      const refusal = await deliver(
        withImagePlaceholders(typed, outgoing?.images ?? []),
        { onQueued, pastes: sent, outgoing }
      )
      if (refusal === 'withdrawn') {
        return 'withdrawn'
      }
      setNotice(refusal?.text ?? null)
      if (refusal) {
        if (outgoing) {
          putBackImages?.(outgoing)
        }
      } else {
        outgoing?.release()
        onSent()
      }
      return !refusal
    },
    [deliver, loadPalette, onSent, putBackImages, sendImages, t]
  )
  const { sendNow, send } = useSendNow({
    post: postNow,
    running,
    working,
    transcript,
    queue: sendNowQueue,
    delivering,
    stalled,
    sendTyped,
    onRefusal: setSendNowRefusal,
  })

  const [stopping, setStopping] = useState(false)
  const stop = useCallback(async () => {
    const tookBack = handBackUnsent()
    if (
      (tookBack || uploading) &&
      !delivering.current &&
      !turnRunning(latest())
    ) {
      return
    }
    setStopping(true)
    stopResending()
    await delivering.current
    const refusal = await api.stopSubagent(machine, sessionId, subId)
    setStopping(false)
    setNotice(refusal ? describeError(refusal) : null)
  }, [
    api,
    delivering,
    describeError,
    handBackUnsent,
    latest,
    machine,
    sessionId,
    stopResending,
    subId,
    uploading,
  ])

  const answerApproval = useCallback(
    async (approvalId: string, answer: ApprovalAnswerValue) => {
      const refusal = await api.answerApproval(
        machine,
        sessionId,
        approvalId,
        answer
      )
      if (refusal) {
        setNotice(describeError(refusal))
        return
      }
      setNotice(null)
      resolveApproval(approvalId)
    },
    [api, describeError, machine, resolveApproval, sessionId]
  )
  const dismissNotice = useCallback(() => setNotice(null), [])

  // The list trails a turn sent from here.
  const agent: PwCodeSwitcherAgent | undefined =
    known && running && known.status !== 'running'
      ? { ...known, status: 'running', endedAt: undefined }
      : known
  const approvals = transcript ? pendingApprovals(transcript) : []
  const composer = sessionLock
    ? { ...sessionLock, locked: true }
    : approvals.length > 0
      ? composerState({
          unreachable: false,
          archived: false,
          machineName: '',
          staleFor: '',
          status: 'awaiting_approval',
          liveHost: undefined,
          approvals: approvals.map(p => ({ kind: p.approvalKind })),
          t,
        })
      : {
          placeholder: t('switcher.composer', { name }),
          hint: running ? t('switcher.steerHint') : '',
          locked: false,
        }

  const model = data?.model ?? ''

  return {
    /** The subagent as its own view shows it; unset until it is listed or read. */
    agent,
    /** The composer's draft key, under its session's and apart from the main conversation's. */
    draftKey: `${sessionDraftKey(sessionId, undefined)}:${subId}`,
    /** The `id` its `promptHistory` takes, so ↑ in its composer recalls only what was sent to it. */
    historyId: `${sessionId}:${subId}`,
    /** The model it runs on; empty until it is read, or when it names none. */
    model,
    /** That model's name as the session gives it, or its id without the provider. */
    modelLabel: modelLabel(
      model,
      modelNames?.[model] ?? unlistedModelName(model, t)
    ),
    transcript,
    ...messages,
    /** The reply being written as of the last frame, for `SessionView`'s `streamingStore`. */
    streamingStore,
    sending,
    running,
    approvals,
    notice: typeof notice === 'string' ? notice : (notice?.sendNow ?? null),
    dismissNotice,
    /** Sends what was typed; false hands it back to the composer. */
    send,
    canRemoveQueued,
    removeQueued,
    /** The composer's `recall`: ↑ in it, or Edit under the queue, takes back what waits. */
    recall: {
      available:
        unsent.length > 0 ||
        canTakeBack(handedBack, messages.queued, canRemoveQueued),
      take: takeBack,
      placed: takenBack.placed,
    },
    /** Grows as a turn gives back a message the model never read;
     *  `usePwCodeTakeHandedBack` takes it into the composer then, as `recall`
     *  does on ↑. */
    handedBack,
    /** A message waiting to come back is one a failed turn left drawn where
     *  it was sent: it goes back only into an empty composer, and
     *  `dropShownHandedBack` lets it go otherwise; the rest then comes back
     *  as `handedBack` drops. */
    handedBackShown,
    /** Lets go of what failed turns gave back, which stays in the transcript and in the composer's history. */
    dropShownHandedBack,
    showAuthor: !!detail?.earlier?.fromMain || messages.all.some(m => m.author),
    /** The history before the messages held, read as the reader asks for it. */
    earlier,
    /** Every prompt typed to the subagent, oldest first, for the composer to recall. */
    typed,
    /** The highest image number the history before the messages held names. */
    imageSeq: detail?.earlier?.imageSeq,
    /** The subagent has yet to load for the first time. */
    loading: !data && !error,
    /** Shown in place of a transcript that never loaded: why, or undefined
     *  for the host's own line. */
    failed: loadFailure(error, !!data, describeError),
    /** Whether a queued message goes into the running turn's next step or waits for its reply. */
    queueDelivery: nextStep,
    /** The composer's activity line while the subagent's turn runs; until its
     *  read lands, timed from when its row in the list says it started. */
    activity: working
      ? workingActivity(
          transcript ?? { turnStartedAt: known?.startedAt ?? null },
          usage
        )
      : uploading &&
        workingActivity(
          { turnStartedAt: uploading.startedAt },
          null,
          uploading.word
        ),
    turn: { running: working || !!uploading, stop, stopping },
    /** What the messages that have not gone say under them, by id. */
    unsent: unsentStatuses,
    retryUnsent,
    /** The offer to have its running work read what was steered into it at once. */
    sendNow,
    answerApproval,
    composer: {
      ...composer,
      disabled: !!images?.taking || composer.locked || !data,
    },
  }
}

export type PwCodeSubagent = ReturnType<typeof usePwCodeSubagent>
