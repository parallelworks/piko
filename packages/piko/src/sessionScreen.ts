import { DateTime } from 'luxon'
import { useCallback, useEffect, useRef, useState } from 'react'
import { useFormatter } from 'use-intl'
import { useCompactAgo } from './ago'
import type { Schemas } from './apiClient'
import {
  folderCommands,
  paletteOptions,
  promptedRenameCommand,
} from './command'
import { folderCommand, folderProblem, supportsAddDir } from './directories'
import { goalMark, type PwCodeGoalMark } from './goal'
import { loadFailure } from './loadError'
import { canStartHere, isReconnecting, machineUnreachable } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { isClaudeModel, runsClaude } from './models'
import { wirePermissionModes } from './permissions'
import type { PwCodeSessionSettingsOptions } from './settingsApi'
import { useLastReadAt } from './sessionsApi'
import { reviewingCount, type TranscriptState } from './transcript'
import type { PwCodeGoalStatus, PwCodeSessionState } from './types'
import type { PwCodeComposer } from './useComposer'
import type { PwCodeConversation } from './useConversation'
import { sessionStatusText } from './wording'

type Translate = PwCodeTranslator<'agents'>
type Machine = Schemas['AgentMachine']
type SessionDetail = Schemas['AgentSessionDetail']

/** The bar above an open session's transcript while nothing new can reach it. */
export interface PwCodeSessionBanner {
  /** `unreachable` and `sandboxStarting` ask for the machine again and read the
   *  session again; `sandboxStopped` starts the sandbox again where the host
   *  can, and otherwise asks again too; `liveElsewhere` only reads the session
   *  again. */
  kind: 'unreachable' | 'liveElsewhere' | 'sandboxStarting' | 'sandboxStopped'
  /** A machine that does not answer is a fault; a session live elsewhere is news. */
  tone: 'danger' | 'info'
  title: string
  body: string
  action: string
}

/** A sandbox that isn't running says why, which outranks a machine that does
 *  not answer, which outranks a session running in pw code elsewhere. */
export function sessionBanner(
  {
    unreachable,
    liveElsewhere,
    machineName,
    staleFor,
    liveHost,
    sandbox,
  }: {
    unreachable: boolean
    liveElsewhere: boolean
    machineName: string
    /** How long ago the transcript was last read, already abbreviated. */
    staleFor: string
    liveHost: string | undefined
    /** The session's sandbox, when it runs in one, with when it is deleted
     *  already formatted, and whether the host can start it again. */
    sandbox?:
      | {
          state: string
          deleteWhen?: string | undefined
          resumable?: boolean | undefined
        }
      | undefined
  },
  t: Translate
): PwCodeSessionBanner | null {
  const startAgain = sandbox?.resumable
    ? t('detail.startAgain')
    : t('detail.checkAgain')
  switch (sandbox?.state) {
    case undefined:
    case 'running':
      break
    case 'stopped':
      return {
        kind: 'sandboxStopped',
        tone: 'info',
        title: t('detail.sandboxStoppedTitle'),
        body: sandbox.deleteWhen
          ? t('detail.sandboxStoppedBody', { when: sandbox.deleteWhen })
          : '',
        action: startAgain,
      }
    case 'failed':
      return {
        kind: 'sandboxStopped',
        tone: 'danger',
        title: t('detail.sandboxFailedTitle'),
        body: t('detail.sandboxFailedBody'),
        action: startAgain,
      }
    default:
      return {
        kind: 'sandboxStarting',
        tone: 'info',
        title: t('detail.sandboxStartingTitle'),
        body: t('detail.sandboxStartingBody'),
        action: t('detail.checkAgain'),
      }
  }
  if (unreachable) {
    return {
      kind: 'unreachable',
      tone: 'danger',
      title: t('detail.unreachableTitle', {
        machine: machineName,
        when: staleFor,
      }),
      body: t('detail.unreachableBody'),
      action: t('detail.checkAgain'),
    }
  }
  if (liveElsewhere) {
    const host = liveHost ?? ''
    return {
      kind: 'liveElsewhere',
      tone: 'info',
      title: t('detail.liveOn', { host }),
      body: t('detail.liveElsewhereBody', { host }),
      action: t('detail.refresh'),
    }
  }
  return null
}

export interface PwCodeGoalLabel extends PwCodeGoalMark {
  active: boolean
  text: string
}

/** The goal loop's state, which stands apart from the session's: a paused
 *  goal leaves the turn it paused in running. Null without a goal. */
export function goalLabel(
  goal: PwCodeGoalStatus | null | undefined,
  t: Translate
): PwCodeGoalLabel | null {
  if (!goal?.active && !goal?.paused) {
    return null
  }
  const active = goal.active === true
  return {
    ...goalMark(goal),
    active,
    text: active ? t('detail.goalActive') : t('detail.goalPaused'),
  }
}

export interface PwCodeAccountChip {
  account: string
  label: string
}

/** The Claude Code account a Claude model runs as, pw code's `default` until
 *  one is chosen; null for any other model. */
export function claudeAccountChip(
  model: string | null | undefined,
  account: string | null | undefined,
  t: Translate
): PwCodeAccountChip | null {
  if (!isClaudeModel(model)) {
    return null
  }
  const name = account || 'default'
  return { account: name, label: t('claude.selected', { account: name }) }
}

/** The composer's draft key. By the session rather than its machine: the
 *  screen follows a session to another login node, and the draft goes with it. */
export function sessionDraftKey(
  sessionId: string,
  detail: Pick<SessionDetail, 'id'> | undefined
): string {
  return `agents:${detail?.id ?? sessionId}`
}

/** The draft key of the composer that starts a session, one per reader. */
export function newSessionDraftKey(username: string): string {
  return `agents:new:${username}`
}

/** How long ago the transcript was last read, abbreviated, for the composer
 *  and banner to say how stale it is once the machine stops answering. Given
 *  the session's machine, as `api.useMachine` reads it, its clock runs only
 *  then, so the screen holding it is not drawn again every 30 seconds. */
export function useStaleFor(
  detail: SessionDetail | undefined,
  feedOpen: boolean,
  shown?: { machine: Pick<Machine, 'status'> | undefined }
): string {
  const { now, compactMinutes } = useCompactAgo(
    !shown || machineUnreachable(shown.machine, feedOpen)
  )
  const lastReadAt = useLastReadAt(detail, feedOpen)
  return compactMinutes(
    lastReadAt ? Math.floor((now - lastReadAt.toMillis()) / 60_000) : 0
  )
}

/** The model a session runs: the one it reports while live, else the one
 *  read of it. */
export function sessionModel(
  liveState: Partial<Pick<PwCodeSessionState, 'model'>> | null | undefined,
  detail: Pick<SessionDetail, 'model'> | undefined
): string | undefined {
  return liveState?.model ?? detail?.model
}

/** What an open session's settings pickers show and whether they can change. */
export function sessionSettingsOptions(
  machine: string,
  conversation: Pick<PwCodeConversation, 'liveState' | 'detail'>,
  composer: Pick<PwCodeComposer, 'unreachable' | 'archived' | 'status'>
): Pick<
  PwCodeSessionSettingsOptions,
  | 'machine'
  | 'sessionId'
  | 'model'
  | 'effort'
  | 'allocation'
  | 'claudeAccount'
  | 'antigravityAccount'
  | 'locked'
  | 'live'
> {
  const { liveState, detail } = conversation
  return {
    machine,
    sessionId: detail?.id ?? '',
    model: sessionModel(liveState, detail),
    // A state frame without an effort runs at the machine's own, so the fetch's is not the fallback.
    effort: liveState ? liveState.effort : detail?.effort,
    allocation: liveState?.allocation ?? detail?.allocation,
    claudeAccount: liveState?.claudeAccount ?? detail?.claudeAccount,
    antigravityAccount:
      liveState?.antigravityAccount ?? detail?.antigravityAccount,
    locked: composer.unreachable || composer.archived,
    live: !!detail && composer.status !== 'live_elsewhere',
  }
}

/** The line in place of the composer's activity while the session is busy or
 *  its feed is down. */
export type PwCodeSessionActivity =
  | { kind: 'reconnecting'; text: string }
  | {
      kind: 'usageLimit'
      resumeAt: string | null | undefined
      /** The reader can switch to another AI account. */
      offersAccounts: boolean
    }
  | {
      kind: 'working'
      startedAt: string | null
      inputTokens: number | undefined
      outputTokens: number | undefined
      /** What the turn is doing when it is more than working. */
      word: string | undefined
    }

/** A turn at work: when it started and what it has used so far. */
export function workingActivity(
  transcript: Pick<TranscriptState, 'turnStartedAt'> | null,
  tokens:
    | {
        inputTokens?: number | undefined
        outputTokens?: number | undefined
      }
    | null
    | undefined,
  word?: string | undefined
): Extract<PwCodeSessionActivity, { kind: 'working' }> {
  return {
    kind: 'working',
    startedAt: transcript?.turnStartedAt ?? null,
    inputTokens: tokens?.inputTokens,
    outputTokens: tokens?.outputTokens,
    word,
  }
}

/** What the composer's activity line says: the feed reconnecting outranks a
 *  turn or a command running, and a turn waiting on a usage limit says so in
 *  place of working. Of the commands running, it names the oldest. */
export function sessionActivity(
  {
    composer,
    transcript,
    liveState,
    claudeModel,
    hasAiConnections,
  }: {
    composer: Pick<
      PwCodeComposer,
      'reconnecting' | 'working' | 'checkingGoal'
    > &
      Partial<Pick<PwCodeComposer, 'runningCommands' | 'uploading'>>
    transcript: TranscriptState | null
    liveState: PwCodeSessionState | null
    claudeModel: boolean
    hasAiConnections?: boolean | undefined
  },
  t: Translate,
  tTranscript: PwCodeTranslator<'agentTranscript'>
): PwCodeSessionActivity | null {
  if (composer.reconnecting) {
    return { kind: 'reconnecting', text: t('detail.reconnecting') }
  }
  const command = composer.runningCommands?.[0]
  if (command) {
    return workingActivity(
      { turnStartedAt: command.startedAt },
      null,
      command.word
    )
  }
  if (!composer.working) {
    const { uploading } = composer
    return uploading
      ? workingActivity(
          { turnStartedAt: uploading.startedAt },
          null,
          uploading.word
        )
      : null
  }
  if (transcript?.waitingForUsageLimit) {
    return {
      kind: 'usageLimit',
      resumeAt: transcript.usageLimitResumeAt,
      offersAccounts: hasAiConnections || claudeModel,
    }
  }
  const reviewing = reviewingCount(transcript)
  return workingActivity(
    transcript,
    liveState,
    composer.checkingGoal
      ? t('detail.checkingGoal')
      : reviewing
        ? tTranscript('transcript.reviewing', { count: reviewing })
        : undefined
  )
}

/** What a machine allows of Claude Code, for its account panel and model picker. */
export function claudeOnMachine(machine: Machine | undefined): {
  /** Claude Code is installed and its owner allows it. */
  available: boolean
  installed: boolean
  allowed: boolean
  login: boolean
  accountRemove: boolean
  accountRename: boolean
} {
  return {
    available: runsClaude(machine),
    installed: machine?.claudeInstalled === true,
    allowed: machine?.claudeCodeAllowed === true,
    login: machine?.claudeLogin === true,
    accountRemove:
      machine?.claudeAccountRemove === true && machine.remoteStart === true,
    accountRename:
      machine?.claudeAccountRename === true && machine.remoteStart === true,
  }
}

const sandboxKind = (kind: PwCodeSessionBanner['kind'] | undefined) =>
  kind === 'sandboxStopped' || kind === 'sandboxStarting'

/** Reads a refused session again once its sandbox, or its machine, listed and
 *  answering, is back: the read's own backoff can be a minute from trying
 *  again. A session already read catches up from its feed. */
function useReadAgainWhenBack(
  kind: PwCodeSessionBanner['kind'] | undefined,
  listed: Pick<Machine, 'status'> | undefined,
  refused: boolean,
  refetch: () => unknown
) {
  const reach = sandboxKind(kind)
    ? 'sandbox'
    : kind === 'unreachable' || !listed || isReconnecting(listed)
      ? 'gone'
      : 'back'
  const was = useRef(reach)
  useEffect(() => {
    const before = was.current
    was.current = reach
    if (
      reach === 'back' &&
      (before === 'sandbox' || (before === 'gone' && refused))
    ) {
      void refetch()
    }
  }, [reach, refused, refetch])
}

function sessionFolders(
  enabled: boolean,
  conversation: PwCodeConversation,
  composer: PwCodeComposer,
  machine: Machine | undefined,
  t: Translate
) {
  const { detail, liveState, addDirs, warn } = conversation
  const canControl = !!(
    enabled &&
    machine &&
    detail &&
    !composer.sessionLock &&
    !composer.composer.locked &&
    !conversation.endOnly &&
    (liveState?.remoteControl ?? detail.remoteControl)
  )
  const hasCommand = (palette: PwCodeComposer['palette']) =>
    !!palette?.commands?.some(c => c.name === 'add-dir')
  const canAddDirectory =
    canControl &&
    (composer.palette ? hasCommand(composer.palette) : supportsAddDir(machine))
  // Reading the palette attaches a saved session. Probe only on explicit submission.
  const available = async () =>
    canAddDirectory ||
    (!composer.palette &&
      hasCommand(await composer.loadPalette().catch(() => null)))
  const send: PwCodeComposer['send'] = async (typed, pastes, options) => {
    const folder = enabled && folderCommand(typed)
    if (!folder) {
      return composer.send(typed, pastes, options)
    }
    if (!canControl || !detail || !(await available())) {
      warn(t('start.addFolderUnavailable'))
      return false
    }
    if (!folder.args) {
      return composer.send('/add-dir')
    }
    const present = [detail.workspace, ...(addDirs ?? []).map(d => d.path)]
    const problem = folderProblem(folder.path, present, t)
    if (problem) {
      warn(problem)
      return false
    }
    return composer.runAddDir(folder.args)
  }
  return {
    canAddDirectory,
    send,
    addDirectory: (path: string) => composer.runAddDir(`"${path}"`),
  }
}

/** An open session's screen around its transcript and composer: the banner,
 *  the activity line, the goal, what the transcript shows when it never
 *  loaded, the command menu and the settings row. The host reads the session
 *  (`api.useSessionDetail`, `api.useMachine`) and runs the conversation,
 *  composer and settings it passes here. */
export function usePwCodeSessionScreen({
  conversation,
  composer,
  read,
  machine,
  staleFor,
  settings,
  images,
  describeError,
  directoryPicker = false,
  renamePrompt = false,
  hasAiConnections = false,
}: {
  directoryPicker?: boolean
  /** The host offers the `rename` panel, which a bare `/rename` opens. */
  renamePrompt?: boolean
  hasAiConnections?: boolean | undefined
  conversation: PwCodeConversation
  composer: PwCodeComposer
  /** The session, as `api.useSessionDetail` reads it. */
  read: {
    error?: unknown
    isLoading: boolean
    preview?: { permissionMode?: string } | undefined
  }
  /** The session's machine, as `api.useMachine` reads it, and for a sandbox,
   *  a way to start it again, which says itself why it didn't; what it
   *  throws, the screen says. Without one, the banner offers to check again. */
  machine: {
    machine: Machine | undefined
    recheck: () => void
    resume?: (() => Promise<unknown>) | undefined
  }
  /** What `useStaleFor` says, as the composer was given it. */
  staleFor: string
  /** The session's own model, and whether a change to its settings is saving. */
  settings: { model: { value?: string | null | undefined }; saving: boolean }
  /** The images waiting to go with the next message. */
  images: readonly unknown[]
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
}) {
  const t = usePwCodeTranslations('agents')
  const tTranscript = usePwCodeTranslations('agentTranscript')
  const { detail, liveState, transcript, refetch, warn } = conversation
  const { machine: info, recheck, resume } = machine
  const claude = claudeOnMachine(info)
  const format = useFormatter()
  const known = detail ?? read.preview ?? conversation.session
  const commands = paletteOptions(
    composer.palette,
    t('aiAccounts.command'),
    t('detail.archiveCommand'),
    composer.branch?.enabled ? t('detail.branchCommand') : undefined
  )
  const folders = sessionFolders(
    directoryPicker,
    conversation,
    composer,
    info,
    t
  )

  const retry = useCallback(() => void refetch(), [refetch])
  const deleteAt = info?.sandbox?.deleteAt
  const banner = sessionBanner(
    {
      unreachable: composer.unreachable,
      liveElsewhere: detail?.status === 'live_elsewhere',
      machineName: composer.machineName,
      staleFor,
      liveHost: detail?.liveHost,
      sandbox: info?.sandbox && {
        state: info.sandbox.state,
        deleteWhen: deleteAt
          ? format.dateTime(DateTime.fromISO(deleteAt).toJSDate(), {
              dateStyle: 'medium',
            })
          : undefined,
        resumable: !!resume,
      },
    },
    t
  )
  const kind = banner?.kind
  const sandboxDown = sandboxKind(kind)
  useReadAgainWhenBack(kind, info, read.error !== undefined, refetch)
  const [resuming, setResuming] = useState(false)
  const act = useCallback(() => {
    if (kind === 'sandboxStopped' && resume) {
      if (resuming) {
        return
      }
      setResuming(true)
      void resume()
        .catch((thrown: unknown) => warn(describeError(thrown)))
        .finally(() => {
          setResuming(false)
          recheck()
        })
      return
    }
    if (kind === 'unreachable' || sandboxDown) {
      recheck()
    }
    void refetch()
  }, [
    kind,
    sandboxDown,
    resume,
    resuming,
    recheck,
    refetch,
    warn,
    describeError,
  ])
  const activity = sessionActivity(
    {
      composer,
      transcript,
      liveState,
      claudeModel: isClaudeModel(settings.model.value),
      hasAiConnections,
    },
    t,
    tTranscript
  )

  return {
    /** The session's state in a sentence, for a screen reader. */
    statusText: composer.uploading
      ? composer.uploading.word
      : composer.status
        ? sessionStatusText(
            {
              status: composer.status,
              liveHost: detail?.liveHost,
              approvals: composer.approvals,
            },
            t
          )
        : '',
    /** `busy` while its action runs, which takes no second press meanwhile. */
    banner: banner && {
      ...banner,
      act,
      busy: resuming && kind === 'sandboxStopped',
    },
    /** The transcript has yet to load for the first time. */
    loading: read.isLoading && !detail && !conversation.endOnly,
    /** Shown in place of a transcript that never loaded: why, or undefined
     *  for the host's own line. None while a sandbox's banner says why. */
    failed: sandboxDown
      ? null
      : loadFailure(read.error, !!detail, describeError),
    retry,
    /** Why the workspace's own settings, skills and hooks did not load. */
    untrusted: detail?.workspaceUntrusted
      ? t('detail.untrusted', {
          workspace: detail.workspace,
          machine: composer.machineName,
        })
      : null,
    activity,
    /** The turn waits at its account's usage limit, as the activity line
     *  says; not while the feed reconnects, which that line says instead. For
     *  `useClaudeAccountPanel`'s `waitingAtLimit`. */
    waitingAtLimit: activity?.kind === 'usageLimit',
    goal: goalLabel(conversation.goal, t),
    ...folders,
    commands: folderCommands(
      renamePrompt
        ? promptedRenameCommand(commands, t('sidebar.renameTitle'))
        : commands,
      t('start.addFolderCommand'),
      directoryPicker ? folders.canAddDirectory : undefined
    ),
    showAuthor: conversation.all.some(m => m.author),
    /** A message may go without text while images go with it. */
    allowEmpty: images.length > 0,
    permission: {
      /** Nothing has said the session's mode yet; an unset `mode` means the
       *  machine's default only once this is false. */
      loading: !liveState && !known,
      mode: liveState?.permissionMode ?? known?.permissionMode,
      ceiling: info?.remoteMaxPermissionMode,
      /** The machine has been read, so an unset `ceiling` means it sets none. */
      ceilingKnown: !!info,
      accepted: wirePermissionModes(info?.permissionModes),
      // A change would attach the session, restoring an archived one; as in the terminal, only sending does.
      disabled:
        composer.composer.locked || composer.archived || settings.saving,
    },
    claude,
    canStart: !!info && canStartHere(info),
  }
}

export type PwCodeSessionScreen = ReturnType<typeof usePwCodeSessionScreen>
