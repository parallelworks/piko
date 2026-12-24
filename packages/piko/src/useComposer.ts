import type { ChatMessage, MessagePaste } from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { useCallback, useEffect, useRef, useState } from 'react'
import { type OnBranched, useBranch } from './useBranch'
import type { Schemas } from './apiClient'
import { type SlashAction, shellCommand, slashAction } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { machineUnreachable } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { useRefreshOn } from './sessionEvents'
import {
  bashRunning,
  liveSessionStatus,
  pendingApprovals,
  turnRunning,
} from './transcript'
import type { PwCodeConversation } from './useConversation'
import { sandboxComposerLock } from './sandboxes'
import { canTakeBack } from './useTranscript'
import {
  type PwCodeMessageImages,
  useTakeBackImages,
  withImagePlaceholders,
} from './useComposerImages'
import { useMounted } from './useMounted'
import { type OnQueued, useSendNow } from './useSendNow'
import { type PwCodeStartAgain, useUnreadStart } from './unreadStart'
import { useUnsentMessages } from './useUnsentMessages'
import { composerState, sessionLabel } from './wording'

type Session = Schemas['AgentSession']

/** The composer's history of sent prompts, as `@parallelworks/ui/ai`'s
 *  `ComposerHistory` takes it. */
export interface PwCodeComposerHistory {
  /** Composers with the same name share one history. */
  name: string
  /** What was sent before this tab, oldest first. */
  seed?: readonly string[] | undefined
  /** Text to forget, such as a command carrying a secret. */
  skip?: ((text: string) => boolean) | undefined
}

// The built-ins history records in place of a message; a skill's /name hangs its answer too, but was sent as one.
const RECORDED_COMMAND = /^\/(?:compact|goal|plan)(?:\s|$)/

/** What the reader typed into a conversation, oldest first: not the recorded
 *  commands and `!` runs, nor what the main session told a subagent. */
export function typedPrompts(messages: readonly ChatMessage[]): string[] {
  return messages.flatMap(m =>
    m.role === 'user' &&
    m.content &&
    !m.pseudo &&
    !(m.commandAnswer && RECORDED_COMMAND.test(m.content)) &&
    !m.author
      ? [m.content]
      : []
  )
}

/** Per person, since someone else can sign in where the history is kept, and
 *  per conversation, such as a session or one of its subagents, so ↑ in one
 *  recalls only what was sent to it. Without `/auth`, which can carry a key. */
export function promptHistory(
  username: string,
  conversation?: {
    id: string
    messages?: readonly ChatMessage[] | undefined
    /** What was typed, oldest first, in place of what `messages` hold: a
     *  conversation read from its end has more before them. */
    typed?: readonly string[] | undefined
  }
): PwCodeComposerHistory {
  return {
    name: conversation
      ? `agents:${username}:${conversation.id}`
      : `agents:${username}`,
    seed:
      conversation?.typed ??
      (conversation?.messages && typedPrompts(conversation.messages)),
    skip: text => /^\/auth(\s|$)/.test(text),
  }
}

/** What a command printed, shown below the transcript under the command as typed. */
export interface PwCodeCommandOutput {
  id: number
  command: string
  text: string
}

/** A command running on the machine, which the activity line names until it settles. */
export interface PwCodeRunningCommand {
  word: string
  startedAt: string
}

/** What the activity line says while a command runs on the machine; the
 *  commands it says nothing for settle too soon to show. */
function runningWord(
  kind: SlashAction['kind'],
  t: PwCodeTranslator<'agents'>
): string | undefined {
  switch (kind) {
    case 'compact':
      return t('detail.compacting')
    default:
      return undefined
  }
}

/** Typed text steers a running turn; what a command resolved to runs as a turn of its own, and comes back as typed. */
function resolvedDelivery(text: string, typed: string) {
  return text === typed ? { steer: true } : { steer: false, typed }
}

export function useCommandOutputs(): {
  outputs: PwCodeCommandOutput[]
  add: (command: string, text: string) => void
  dismiss: (id: number) => void
  clear: () => void
} {
  const [outputs, setOutputs] = useState<PwCodeCommandOutput[]>([])
  const seq = useRef(0)
  const add = useCallback((command: string, text: string) => {
    seq.current += 1
    const id = seq.current
    setOutputs(prev => [...prev, { id, command, text }])
  }, [])
  const dismiss = useCallback(
    (id: number) => setOutputs(prev => prev.filter(o => o.id !== id)),
    []
  )
  // Outputs sit below the transcript, so a message sent after them would read
  // as coming first; they go when the conversation moves on.
  const clear = useCallback(() => setOutputs([]), [])
  return { outputs, add, dismiss, clear }
}

/** What the reader can do from an open session's composer, and how the
 *  session stands for it: what is typed goes out as a message, a direction to
 *  the running turn, a command or a `!` shell run, and restores an archived
 *  session first; the composer locks while the machine is unreachable, the
 *  session is live elsewhere, or it waits on an approval. */
export function usePwCodeComposer({
  api,
  machine,
  sessionId,
  conversation,
  machineInfo,
  feed,
  staleFor,
  images,
  handleLocally,
  notify,
  onCleared,
  onArchived,
  onBranched,
  startAgain,
  showsUnsent = false,
}: {
  api: PwCodeApi
  machine: string
  sessionId: string
  /** What `usePwCodeConversation` returned for the session. */
  conversation: PwCodeConversation
  /** The session's machine, as `api.useMachine` reads it. */
  machineInfo: Schemas['AgentMachine'] | undefined
  /** The session's feed, as `api.useSessionEvents` reports it. */
  feed: { connected: boolean; disconnected: boolean }
  /** How long ago the transcript was last read, already abbreviated: see `useLastReadAt`. */
  staleFor: string
  /** The images waiting to go with the next message, as `useComposerImages` holds them. */
  images?: PwCodeMessageImages | undefined
  /** Typed text the host acts on itself, such as a command that opens one of
   *  its own panels; true takes it, sending nothing. */
  handleLocally?: ((typed: string) => boolean) | undefined
  /** Tells the reader something in passing, such as in a toast. */
  notify: (text: string) => void
  /** Shows the session `/clear` started in place of this one, while this screen is still open. */
  onCleared: (newId: string) => void
  /** Leaves the session `/archive` archived, while this screen is still open. */
  onArchived: () => void
  onBranched?: OnBranched | undefined
  /** Goes back to the start screen when a stop gives back the first message
   *  of a session started here before the model read it, which leaves the
   *  session empty. Without it, the message goes back to this composer. */
  startAgain?: PwCodeStartAgain | undefined
  /** The host draws `unsent` under its messages, with a way to retry one that
   *  failed; without it, that message goes back to the composer. */
  showsUnsent?: boolean | undefined
}) {
  const t = usePwCodeTranslations('agents')
  const {
    session,
    detail,
    transcript,
    goal,
    refetch,
    warn,
    showError,
    reached,
    deliver,
    delivering,
    stopResending,
    noteShellRun,
    showCommand,
    subscribe,
    queued,
    canRemoveQueued,
    takeBackPending,
    handedBackShown,
    dropShownHandedBack,
    unsent,
    stalled,
    retryUnsent,
    handBackUnsent,
    handBackStalled,
    latest,
    describeError,
  } = conversation
  const { statuses: unsentStatuses, uploading } = useUnsentMessages({
    unsent,
    queued,
    showsUnsent,
    handBack: handBackStalled,
    describeError,
    warn,
  })
  const holdsUnsent = unsent.length > 0
  const [shellRun, setShellRun] = useState<string | null>(null)
  const [runningCommands, setRunningCommands] = useState<
    PwCodeRunningCommand[]
  >([])
  // Commands sent that have not answered yet, shown or not.
  const commandsInFlight = useRef(0)
  const submitting = useRef(0)
  // Shows each command waiting on the feed to say it started, by its request id.
  const awaitingStart = useRef(new Map<string, () => void>())
  useEffect(
    () =>
      subscribe(ev => {
        if (ev.type === 'command_started' && ev.client) {
          awaitingStart.current.get(ev.client)?.()
        }
      }),
    [subscribe]
  )
  const postNow = useCallback(
    () => api.sendDirectionNow(machine, sessionId),
    [api, machine, sessionId]
  )

  const archived = !!session?.archivedAt
  const {
    palette,
    loading: paletteLoading,
    load: loadPalette,
    reload: reloadPalette,
  } = api.usePalette(machine, sessionId)
  // A skill or an MCP server's prompts leave the menu when turned off, and join it when turned on or connected.
  useRefreshOn(true, subscribe, ['skills_changed', 'mcp_status'], reloadPalette)
  // The menu asks again whenever this changes; a send reports a failed load.
  // Loading attaches the session, which would restore an archived one before anything is sent.
  const openPalette = useCallback(() => {
    if (!archived) {
      void loadPalette().catch(() => {})
    }
  }, [archived, loadPalette])
  const commandOutputs = useCommandOutputs()
  const running = turnRunning(transcript)
  const checkingGoal = !!goal?.checking
  const status = detail
    ? liveSessionStatus(detail.status, transcript, goal)
    : null
  const unreachable = machineUnreachable(machineInfo, feed.connected)
  const working = status === 'running' && !unreachable

  // The machine starts the model's reply to a `!` run itself, unless the owner's hook stopped it.
  const onShellRun = useCallback(
    (
      command: string,
      output: string,
      stop: string | undefined,
      replyId: string | undefined
    ) => {
      commandOutputs.clear()
      noteShellRun(command, output, replyId)
      if (stop) {
        warn(t('detail.shellStopped', { reason: stop }))
      }
    },
    [commandOutputs.clear, noteShellRun, t, warn]
  )

  const {
    archiveSession,
    archiveAfterTurn,
    restoreSession,
    stopSession,
    forkSession,
  } = api.useSessionMutations()
  // Archiving or clearing can finish after the reader has left, and following
  // it then would take them away from where they went.
  const mounted = useMounted()
  const [restoring, setRestoring] = useState(false)
  /** Restores the session while it is archived, as sending to it does in the
   *  terminal; resolves to the machine's refusal, or null. */
  const restoreArchived = useCallback(async (): Promise<unknown> => {
    if (!session?.archivedAt) {
      return null
    }
    setRestoring(true)
    try {
      return await restoreSession(session)
    } catch (error) {
      return error
    } finally {
      if (mounted.current) {
        setRestoring(false)
      }
    }
  }, [mounted, restoreSession, session])
  /** Resolves to the machine's refusal. A session archived once its turn ends stays open, and the machine says so in the transcript. */
  const archiveTyped = useCallback(
    async (s: Session, waits: boolean): Promise<unknown> => {
      const { refusal, deferred } = waits
        ? await archiveAfterTurn(s)
        : { refusal: await archiveSession(s), deferred: false }
      if (!refusal && !deferred) {
        notify(t('detail.archived', { name: sessionLabel(s, t) }))
        if (mounted.current) {
          onArchived()
        }
      }
      return refusal
    },
    [archiveAfterTurn, archiveSession, mounted, notify, onArchived, t]
  )

  const sendImages = images?.send
  const putBackImages = images?.putBack
  const sendTyped = useCallback(
    async (
      typed: string,
      pastes?: MessagePaste[],
      onQueued?: OnQueued
    ): Promise<boolean | 'withdrawn'> => {
      // The machine refuses a `!` command mid-turn; this says so without the
      // round trip, and the machine catches a turn the reader has not seen yet.
      const command = shellCommand(typed)
      if (command && running) {
        warn(t('detail.shellWhileRunning'))
        return false
      }
      if (handleLocally?.(typed)) {
        return true
      }
      // It would run ahead of the message before it, which has yet to go.
      const slash = holdsUnsent && typed.trimStart().startsWith('/')
      const known = slash
        ? (palette ?? (await loadPalette().catch(() => null)))
        : null
      if (
        holdsUnsent &&
        (command !== null ||
          (slash && slashAction(typed, known ?? {}).kind !== 'message'))
      ) {
        warn(t('detail.commandWhileUploading'))
        return false
      }
      if (command) {
        setShellRun(command)
      }
      let refused = false
      const refuse = (error: unknown) => {
        refused = true
        showError(error)
      }
      const text = await api
        .resolveTyped(typed, {
          machine,
          sessionId,
          palette,
          loadPalette,
          planOnMachine: path => t('detail.planOnMachine', { path }),
          onOutput: commandOutputs.add,
          onShellRun,
          onCompacted: () => void refetch(),
          onRunning: (command, kind, requestId) => {
            const word = runningWord(kind, t)
            if (!word) {
              return undefined
            }
            const started = () => {
              const shown = { word, startedAt: DateTime.now().toISO() }
              const hide = showCommand(command)
              setRunningCommands(current => [...current, shown])
              return (filed: boolean) => {
                hide(filed)
                setRunningCommands(current => current.filter(c => c !== shown))
              }
            }
            // Behind a turn or another command the machine waits for the
            // session before it answers, then runs the command or refuses it.
            const waits = running || commandsInFlight.current > 0
            commandsInFlight.current += 1
            let end: ((filed: boolean) => void) | undefined
            if (waits) {
              awaitingStart.current.set(requestId, () => {
                awaitingStart.current.delete(requestId)
                end = started()
              })
            } else {
              end = started()
            }
            return filed => {
              commandsInFlight.current -= 1
              awaitingStart.current.delete(requestId)
              end?.(filed)
            }
          },
          onCleared: newId => {
            if (mounted.current) {
              onCleared(newId)
            }
          },
          onArchive: async () => {
            // An older pw stops a running turn to archive, so this waits for the turn there, as the terminal does.
            const waits = machineInfo?.archiveAfterTurn === true
            if (running && !waits) {
              refused = true
              warn(t('detail.archiveWhileRunning'))
              return
            }
            const refusal = session && (await archiveTyped(session, waits))
            if (refusal) {
              refuse(refusal)
            }
          },
          onRefused: refuse,
        })
        .catch((error: unknown) => {
          refuse(error)
          return null
        })
        .finally(() => setShellRun(null))
      if (text === null) {
        return !refused
      }
      commandOutputs.clear()
      const outgoing = sendImages?.()
      const message = withImagePlaceholders(text, outgoing?.images ?? [])
      // A command that resolved to a prompt (/plan's turn) runs as a turn of
      // its own, as it does when typed into a busy terminal.
      const refusal = await deliver(message, {
        ...resolvedDelivery(text, typed),
        onQueued,
        pastes,
        outgoing,
      })
      if (refusal === 'withdrawn') {
        return 'withdrawn'
      }
      if (refusal) {
        if (outgoing) {
          putBackImages?.(outgoing)
        }
        warn(refusal.text, refusal.unreachable)
      } else {
        outgoing?.release()
        reached()
      }
      return !refusal
    },
    [
      api,
      archiveTyped,
      commandOutputs.add,
      commandOutputs.clear,
      deliver,
      handleLocally,
      holdsUnsent,
      loadPalette,
      machine,
      machineInfo?.archiveAfterTurn,
      mounted,
      onCleared,
      onShellRun,
      palette,
      putBackImages,
      reached,
      refetch,
      running,
      sendImages,
      session,
      sessionId,
      showCommand,
      showError,
      t,
      warn,
    ]
  )
  const idle =
    status === 'idle' && !unreachable && !archived && !feed.disconnected
  const ready =
    idle &&
    feed.connected &&
    !restoring &&
    !images?.taking &&
    !shellRun &&
    !conversation.endOnly &&
    !conversation.sending &&
    !running &&
    !checkingGoal &&
    !queued.length &&
    !runningCommands.length
  const branch = useBranch({
    conversation,
    forkSession,
    holdDraft: api.holdBranchDraft,
    ready,
    supported: !!machineInfo?.branchMessages,
    onBranched,
  })
  const branchLatest = branch?.branch
  const isBranch = branch?.matches
  const { sendNow, send: sendMessage } = useSendNow({
    post: postNow,
    running,
    working,
    transcript,
    queue: conversation.sendNowQueue,
    delivering,
    stalled,
    sendTyped,
    onRefusal: conversation.setSendNowRefusal,
  })
  /** Sends what was typed, restoring an archived session first, then with
   *  `now` has the running turn read what waits at once, as ctrl+enter does
   *  in the terminal. */
  const send = useCallback(
    async (
      typed: string,
      pastes?: MessagePaste[],
      options?: { now?: boolean }
    ): Promise<boolean> => {
      submitting.current += 1
      try {
        if (branchLatest && isBranch?.(typed)) {
          if (typed.trim() !== '/branch') {
            warn(t('detail.branchUsage'))
            return false
          }
          return await branchLatest()
        }
        if (archived) {
          // As in the terminal, /archive leaves an archived session as it is.
          if (slashAction(typed, palette ?? {}).kind === 'archive') {
            onArchived()
            return true
          }
          const refusal = await restoreArchived()
          if (refusal) {
            showError(refusal)
            return false
          }
        }
        return await sendMessage(typed, pastes, options)
      } finally {
        submitting.current -= 1
      }
    },
    [
      archived,
      branchLatest,
      isBranch,
      onArchived,
      palette,
      restoreArchived,
      sendMessage,
      showError,
      t,
      warn,
    ]
  )

  const [stopping, setStopping] = useState(false)
  const [stopAsked, setStopAsked] = useState(false)
  const stop = useCallback(async () => {
    if (!session) {
      return
    }
    const tookBack = handBackUnsent()
    // Read now rather than as last drawn: a message can have gone since.
    const nothingRuns =
      !delivering.current && !turnRunning(latest()) && !checkingGoal
    // A host's Stop can have taken the message back itself first, as `stopTurn` does.
    if (nothingRuns && (tookBack || uploading)) {
      return
    }
    setStopping(true)
    setStopAsked(true)
    stopResending()
    await delivering.current
    const refusal = await stopSession(session)
    setStopping(false)
    if (refusal) {
      setStopAsked(false)
      showError(refusal)
    }
  }, [
    checkingGoal,
    delivering,
    handBackUnsent,
    latest,
    session,
    showError,
    stopResending,
    stopSession,
    uploading,
  ])

  const unstarted = useUnreadStart({
    api,
    machine,
    sessionId,
    conversation,
    stopAsked,
    // A pw that branches from a message lists what waits in a session too.
    listsPending: !!machineInfo?.branchMessages,
    startAgain: startAgain && {
      show: startAgain.show,
      // The box empties as a message is submitted, before a command in it resolves to what is sent.
      drafting: () => submitting.current > 0 || startAgain.drafting(),
    },
  })
  const handedBack = unstarted ? 0 : conversation.handedBack

  const takenBack = useTakeBackImages(images)
  const backWithImages = takenBack.back
  /** Takes back what waits into the composer, as ↑ does in the terminal; one the model read meanwhile stays sent. */
  const takeBack = useCallback(async () => {
    const { taken, refusal } = await takeBackPending()
    if (refusal) {
      warn(refusal)
    }
    return backWithImages(taken)
  }, [backWithImages, takeBackPending, warn])
  /** The composer's word on which taken messages went into its box: those
   *  still drawn where they were sent get their images back only now. */
  const placed = takenBack.placed

  const approvals = transcript
    ? pendingApprovals(transcript).map(p => ({ kind: p.approvalKind }))
    : detail?.approvals
  const liveElsewhere = status === 'live_elsewhere'
  const reconnecting =
    !!detail && feed.disconnected && !unreachable && !liveElsewhere
  const machineName = machineInfo?.name ?? machine
  // On the feed reopening or the listing finding the machine again, not on every render.
  useEffect(() => {
    if (!unreachable && !feed.disconnected) {
      reached()
    }
  }, [unreachable, feed.disconnected, reached])
  const [retrying, setRetrying] = useState(false)
  const retryUsageLimit = useCallback(async () => {
    setRetrying(true)
    try {
      // Go straight to /commands: a missing palette must never turn /retry into a prompt.
      const outcome = await api.runSlashAction(
        machine,
        sessionId,
        { kind: 'command', name: 'retry', args: '' },
        path => path
      )
      if (outcome.kind === 'refused') {
        showError(outcome.error)
      }
    } catch (error) {
      showError(error)
    } finally {
      setRetrying(false)
    }
  }, [api, machine, sessionId, showError])
  // A failed palette load must never turn a directory grant into a chat message.
  const runAddDir = async (args: string) => {
    submitting.current += 1
    try {
      const outcome = await api.runSlashAction(
        machine,
        sessionId,
        { kind: 'command', name: 'add-dir', args },
        path => path
      )
      if (outcome.kind === 'refused') {
        showError(outcome.error)
        return false
      }
      if (outcome.kind === 'output' && outcome.text) {
        commandOutputs.add(`/add-dir ${args}`, outcome.text)
      }
      return true
    } catch (error) {
      showError(error)
      return false
    } finally {
      submitting.current -= 1
    }
  }
  const background = api.useBackgroundCommands({
    machine,
    sessionId,
    running: working && bashRunning(transcript),
    onError: showError,
  })

  const sandboxLock = unreachable
    ? sandboxComposerLock(machineInfo?.sandbox?.state, machineName, t)
    : null
  const state = composerState({
    unreachable,
    archived,
    machineName,
    staleFor,
    status,
    liveHost: detail?.liveHost,
    approvals,
    shellRun: shellRun ?? undefined,
    t,
  })

  // The end of a conversation still arriving is drawn, but nothing is live yet.
  const disabled =
    restoring ||
    !!images?.taking ||
    state.locked ||
    conversation.endOnly ||
    !!branch?.busy

  return {
    branch,
    /** Sends what was typed; false hands it back to the composer. */
    send,
    runAddDir,
    turn: {
      running: (running || checkingGoal || !!uploading) && !unreachable,
      stop,
      stopping,
    },
    composer: {
      ...state,
      ...(sandboxLock ? { placeholder: sandboxLock } : {}),
      disabled,
    },
    /** For what goes to the session ahead of a message, such as a large
     *  paste: restores it while archived, as sending does. */
    restoreArchived,
    /** The composer's `recall`: ↑ in it, or Edit under the queue, takes back what waits. */
    recall: {
      available:
        holdsUnsent || canTakeBack(handedBack, queued, canRemoveQueued),
      take: takeBack,
      placed,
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
    /** Why nothing can be sent to the session at all, which a subagent's
     *  composer shows too; only the main conversation restores an archived one. */
    sessionLock:
      unreachable || liveElsewhere
        ? state
        : archived
          ? {
              placeholder: t('switcher.archived'),
              hint: t('switcher.archivedHint'),
              locked: true,
            }
          : null,
    shellRun,
    /** The commands the activity line can name, oldest first. */
    runningCommands,
    outputs: commandOutputs.outputs,
    dismissOutput: commandOutputs.dismiss,
    palette,
    paletteLoading,
    /** Opens the command menu, which asks for the session's palette again. */
    openPalette,
    loadPalette,
    status,
    approvals,
    unreachable,
    reconnecting,
    archived,
    machineName,
    /** A turn is under way on a machine that answers. */
    working,
    checkingGoal,
    /** What the messages that have not gone say under them, by id. */
    unsent: unsentStatuses,
    retryUnsent,
    /** The images the newest message in the conversation waits on, for the activity line. */
    uploading,
    usageLimit: { retry: retryUsageLimit, busy: retrying },
    /** The session rests between turns and can be reached. */
    idle,
    canRewind: ready && !disabled,
    /** Ends the transcript while the machine cannot be reached. */
    endNote: unreachable
      ? t('detail.transcriptEnds', { machine: machineName })
      : undefined,
    /** The offer to move the Bash commands the turn waits on to the background. */
    background,
    /** The offer to have the running turn read what was steered into it at once. */
    sendNow,
  }
}

export type PwCodeComposer = ReturnType<typeof usePwCodeComposer>

/** Stops a composer's turn as `@parallelworks/ui/ai`'s session view does,
 *  for a host that draws its own composer: while what waits can come back
 *  (`recall.available`), `takeBack`, the composer's own take-back into its
 *  box, runs first, so none of it starts a turn once this one stops; then
 *  the turn stops, even when taking back failed. Resolves to what taking
 *  back threw, which the session view only logs.
 *  Takes `usePwCodeComposer`'s or `usePwCodeSubagent`'s result. */
export async function stopTurn(
  composer: {
    recall: { available: boolean }
    turn: { stop: () => Promise<void> }
  },
  takeBack: () => Promise<unknown>
): Promise<unknown> {
  let failure: unknown
  if (composer.recall.available) {
    try {
      await takeBack()
    } catch (error) {
      failure = error
    }
  }
  await composer.turn.stop()
  return failure
}
