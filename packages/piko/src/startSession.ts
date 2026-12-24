import {
  type ChatMessage,
  clampPermissionMode,
  type EffortLevel,
  type PermissionMode,
} from '@parallelworks/ui/ai/headless'
import { formatBytes } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { billsAllocation } from './allocations'
import type { Schemas } from './apiClient'
import { type SlashAction, slashAction } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { folderPath, isUnlistedDirectory, supportsAddDir } from './directories'
import {
  canStartHere,
  isComputer,
  isConnected,
  isReconnecting,
  isStarting,
  isWorkspace,
  type PwCodeMachine,
  splitMachines,
} from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  antigravityOnMachine,
  canRunModel,
  isAntigravityModel,
  isClaudeModel,
  runsAntigravity,
  runsClaude,
} from './models'
import { startWireMode, wirePermissionModes } from './permissions'
import type { PwCodeStartFolders } from './preferences'
import { type PwCodeSandboxTarget, sandboxTargetKey } from './sandboxes'
import {
  type PwCodeSession,
  type RecentDirectory,
  recentDirectories,
} from './session'
import { composerAttachments } from './transcript'
import {
  type PwCodeComposerImage,
  type PwCodeImagesSaving,
  type PwCodeSavedImage,
  takenBackImages,
  withImagePlaceholders,
} from './useComposerImages'
import { useMounted } from './useMounted'
import type { PwCodeStartDraft } from './unreadStart'
import type { PwCodeOpeningPrompt } from './useTranscript'
import { rememberSentPrompt } from './wording'

/** A machine as far as starting a session on it reads it. */
export interface PwCodeStartMachine extends PwCodeMachine {
  /** The widest mode its owner lets a session started from another client run in. */
  remoteMaxPermissionMode?: string | undefined
  /** The modes its pw code takes; one that lists none predates auto. */
  permissionModes?: readonly string[] | null | undefined
  claudeInstalled?: boolean | undefined
  claudeCodeAllowed?: boolean | undefined
  antigravityAllowed?: boolean | undefined
  antigravityInstalled?: boolean | undefined
  /** Its pw lists its Antigravity accounts and runs a session as the one it is given. */
  antigravityAccounts?: boolean | undefined
  /** Its pw code takes an image before a session starts on it. */
  stagedImages?: boolean | undefined
}

/** The machine a start's images go up to as they are added, while the first
 *  message is still being written: the one the start shows, where that machine
 *  takes them ahead. `useComposerImages` takes `uploadAheadWaits` while the
 *  start waits for it. */
export function startUploadAheadTo(
  machine: Pick<PwCodeStartMachine, 'id' | 'stagedImages'> | undefined
): string | undefined {
  return machine?.stagedImages ? machine.id : undefined
}

/** The machines a session can start on, then those listed but not answering,
 *  each with the workspace first, then computers, then resources. A resource
 *  with no agent on it is one the reader has not touched, so it is not
 *  counted as down. `closed` are the computers that answer but don't let a
 *  session start from here, which the menu lists to say why. */
export function startMachines<M extends PwCodeStartMachine>(
  machines: readonly M[]
): { startable: M[]; down: M[]; closed: M[] } {
  const ordered = (list: M[]) => {
    const { computers, resources } = splitMachines(list)
    return [
      ...resources.filter(isWorkspace),
      ...computers,
      ...resources.filter(m => !isWorkspace(m)),
    ]
  }
  return {
    startable: ordered(machines.filter(canStartHere)),
    down: ordered(
      machines.filter(m => m.status !== 'no_agent' && !isConnected(m))
    ),
    closed: machines.filter(
      m => isComputer(m) && isConnected(m) && !canStartHere(m)
    ),
  }
}

/** clampPermissionMode falls to a machine's widest mode, which would turn auto
 *  into bypass on a machine too old for auto; capping at the mode itself first
 *  keeps the result from ever being wider than what was asked for. */
export function startingMode(
  mode: PermissionMode,
  machine:
    | Pick<PwCodeStartMachine, 'remoteMaxPermissionMode' | 'permissionModes'>
    | undefined
): PermissionMode {
  const accepted = wirePermissionModes(machine?.permissionModes)
  return startWireMode(
    clampPermissionMode(
      clampPermissionMode(mode, mode, accepted),
      machine?.remoteMaxPermissionMode,
      accepted
    )
  )
}

/** Where a session starts: the machine, and the directory on it. */
export interface PwCodeStartLocation<M> {
  /** The machines a session can start on, the workspace then computers first. */
  startable: M[]
  /** The machines listed but not answering, the workspace then computers first, so a missing one can be traced. */
  down: M[]
  /** The computers that answer but don't let a session start from here. */
  closed: M[]
  /** The machine picked, else the one picked last time, else the workspace or the only one a session can start on. */
  machine: M | undefined
  /** The machine the start waits for: the one it was on, for as long as that
   *  doesn't answer and no other is picked, or the workspace while it starts. */
  pending: M | undefined
  /** The machine to show the start's choices for: `machine`, or `pending` as
   *  it last answered here, so nothing chosen on it changes while it is away. */
  shown: M | undefined
  /** Where the start is, to open on again; undefined until it is on a machine or waits for one. */
  place: PwCodeStartPlace<M> | undefined
  /** The machine a prompt sent now is held for: `pending` while it starts or
   *  reconnects, but not while it is down, since it could be back hours later. */
  holdsFor: string | undefined
  pickMachine: (id: string) => void
  /** Keeps the start on its machine even once the one picked last time
   *  answers, as choosing a folder does and `useStartStays` does for images. */
  stay: () => void
  /** The directories the machine's sessions worked in, newest first. */
  directories: RecentDirectory[]
  /** The directory picked or typed, else the one last started in, else the newest one, else the machine's home. */
  directory: string
  /** The directory is typed rather than picked from the recent ones. */
  typing: boolean
  pickDirectory: (path: string) => void
  canAddDirectory: boolean
  /** The directories added, or until one is added or removed, those last started with. */
  addDirs: string[]
  addDirectory: (path: string) => void
  removeDirectory: (path: string) => void
  typeDirectory: (path: string) => void
  /** Turns to typing a directory, keeping what was typed so far. */
  typeOtherDirectory: () => void
}

/** A stopped or failed sandbox stays so until it is started again. */
function comesBack(m: Pick<PwCodeStartMachine, 'status'>): boolean {
  return !isConnected(m) && m.status !== 'stopped' && m.status !== 'failed'
}

/** A machine as it last answered, with the directories its sessions worked in. */
interface AnsweredMachine<M> {
  machine: M
  directories: RecentDirectory[]
}

/** Where a start is, for a host to keep while its start screen is closed and
 *  hand back to `useStartLocation` as the screen opens again. */
export interface PwCodeStartPlace<M>
  extends Pick<PwCodeStartDraft, 'machine' | 'directory'> {
  /** Unset until one is added or removed, so it opens on those last started with. */
  addDirs?: string[] | undefined
  answered?: AnsweredMachine<M> | undefined
  /** The machine as it was last listed while the start waited for it. */
  waited?: M | undefined
  /** The machine last answered without letting a session start, so it is not waited for. */
  closed?: boolean | undefined
}

/** The machine a start is on, or the one it waits for. Once on a machine it
 *  never moves to another by itself, so what was chosen and sent there stays
 *  there: it waits while that one is away, and asks for a pick once that one
 *  won't be back. Only a pick moves it, or, before anything keeps it where it
 *  is, the machine picked last time answering or about to. */
function startPlace<M extends PwCodeStartMachine>({
  machines,
  startable,
  picked,
  saved,
  last,
  waited,
  closed,
}: {
  machines: readonly M[]
  startable: readonly M[]
  /** The machine picked on this visit, or the one the reader's choices keep it on. */
  picked: string | undefined
  saved: string | undefined
  /** The machine the start was on, as it last answered. */
  last: M | undefined
  /** The machine the start last waited for, as it was listed. */
  waited: M | undefined
  /** The computers that last answered without letting a session start. */
  closed: ReadonlySet<string>
}): { machine?: M | undefined; pending?: M | undefined } {
  const ready = (id: string | undefined) => startable.find(m => m.id === id)
  const away = (id: string): M | undefined => {
    // One that turned starting off won't let a session start once it is back.
    if (closed.has(id)) {
      return undefined
    }
    const listed = machines.find(m => m.id === id)
    if (listed) {
      return comesBack(listed) ? listed : undefined
    }
    // A computer whose daemon stops leaves the listing until it dials back in; any other machine leaves it for good.
    const seen = [last, waited].find(m => m?.id === id)
    return seen && isComputer(seen)
      ? { ...seen, status: 'unreachable' }
      : undefined
  }
  const chosen = ready(picked ?? saved)
  if (chosen) {
    return { machine: chosen }
  }
  if (picked) {
    return { pending: away(picked) }
  }
  const wakes = (m: M) => isWorkspace(m) && isStarting(m)
  const coming = machines.find(
    m =>
      m.id === saved &&
      !closed.has(m.id) &&
      // A retained version distinguishes a known remote-start setting from a bare lease.
      (wakes(m) || (isReconnecting(m) && !(m.pwVersion && !m.remoteStart)))
  )
  if (coming) {
    return { pending: coming }
  }
  if (last) {
    const same = ready(last.id)
    return same ? { machine: same } : { pending: away(last.id) }
  }
  const starting = machines.find(wakes)
  return starting
    ? { pending: starting }
    : {
        // The reader's own workspace needs no choosing, nor does a lone machine.
        machine:
          startable.find(isWorkspace) ??
          (startable.length === 1 ? startable[0] : undefined),
      }
}

export function useStartLocation<M extends PwCodeStartMachine>(
  machines: readonly M[],
  sessions: readonly Pick<
    PwCodeSession,
    'machineId' | 'workspace' | 'updatedAt'
  >[],
  /** The machine the host saved the last pick of. */
  preference?: {
    saved: string | undefined
    remember: (id: string) => void
  },
  /** Where the start the screen opens on again was: made, as `useStartDraft`
   *  returns it, or left, as the `place` the host kept. */
  draft?: PwCodeStartPlace<M>,
  /** The folders the host saved of the last start on each machine. */
  folders?: { saved: (machine: string) => PwCodeStartFolders | undefined }
): PwCodeStartLocation<M> {
  const { startable, down, closed } = useMemo(
    () => startMachines(machines),
    [machines]
  )
  const [machineId, setMachineId] = useState(draft?.machine ?? '')
  const settledOn = useRef<string | undefined>(draft?.machine)
  const answered = useRef(draft?.answered)
  const waited = useRef(draft?.waited)
  // A reconnect won't help a computer that last answered with remote start off.
  const answeredClosed = useRef(
    new Set<string>(draft?.closed ? [draft.machine] : [])
  )
  useEffect(() => {
    for (const m of closed) {
      answeredClosed.current.add(m.id)
    }
    for (const m of startable) {
      answeredClosed.current.delete(m.id)
    }
  }, [closed, startable])
  const last = answered.current
  // A draft's machine and directories wait for the listing to say whether it still answers.
  const unlisted = !!draft && machines.length === 0
  const { machine, pending }: ReturnType<typeof startPlace<M>> = unlisted
    ? {}
    : startPlace({
        machines,
        startable,
        picked: machineId || undefined,
        saved: preference?.saved,
        last: last?.machine,
        waited: waited.current,
        closed: answeredClosed.current,
      })
  const shown =
    machine ??
    (last && last.machine.id === pending?.id ? last.machine : undefined)
  const recents = useMemo(
    () => recentDirectories(sessions, machine?.id),
    [sessions, machine]
  )
  const directories = !machine && shown && last ? last.directories : recents
  useEffect(() => {
    if (machine) {
      answered.current = { machine, directories: recents }
    }
    if (pending) {
      waited.current = pending
    }
  }, [machine, pending, recents])
  const [dir, setDir] = useState(draft?.directory ?? '')
  const [extra, setExtra] = useState(draft?.addDirs)
  // Typing a path owns the field outright: falling back to a recent directory
  // would refill it the moment the last character is deleted.
  const [typing, setTyping] = useState(false)
  // A path belongs to the machine it was chosen on. One waited for keeps it.
  const settled = (machine ?? pending)?.id
  useEffect(() => {
    if (unlisted || settledOn.current === settled) {
      return
    }
    settledOn.current = settled
    setDir('')
    setExtra(undefined)
    setTyping(false)
  }, [unlisted, settled])
  const started = shown && folders?.saved(shown.id)
  const startedDirs = started?.addDirs ?? []
  const directory = typing
    ? dir
    : dir || started?.directory || directories[0]?.path || shown?.home || ''
  const canAddDirectory = supportsAddDir(shown)
  const on = settled ?? (machineId || last?.machine.id)
  const stay = () => {
    if (settled) {
      setMachineId(settled)
    }
  }
  const removeDirectory = (path: string) => {
    stay()
    setExtra(paths => (paths ?? startedDirs).filter(p => p !== path))
  }
  const typeDirectory = (path: string) => {
    stay()
    setTyping(true)
    setDir(path)
  }
  return {
    startable,
    down,
    closed,
    pending,
    machine,
    shown,
    place: on
      ? {
          machine: on,
          directory: dir,
          addDirs: extra,
          answered: last,
          waited: waited.current,
          closed:
            closed.some(m => m.id === on) ||
            (answeredClosed.current.has(on) &&
              !startable.some(m => m.id === on)),
        }
      : undefined,
    holdsFor:
      isStarting(pending) || isReconnecting(pending) ? pending?.id : undefined,
    stay,
    pickMachine: id => {
      setMachineId(id)
      preference?.remember(id)
      setDir('')
      setTyping(false)
    },
    directories,
    directory,
    canAddDirectory,
    addDirs: canAddDirectory
      ? (
          (settled === settledOn.current ? extra : undefined) ?? startedDirs
        ).filter(path => path !== directory)
      : [],
    addDirectory: input => {
      const path = folderPath(input, directory)
      if (canAddDirectory && path && path !== directory) {
        stay()
        setExtra((paths = startedDirs) =>
          paths.includes(path) ? paths : [...paths, path]
        )
      }
    },
    removeDirectory,
    typing,
    pickDirectory: path => {
      stay()
      // Unset stays unset, so those last started with still show if they load after the pick.
      setExtra(paths =>
        paths || startedDirs.includes(path)
          ? (paths ?? startedDirs).filter(p => p !== path)
          : paths
      )
      setDir(path)
      setTyping(false)
    },
    typeDirectory,
    typeOtherDirectory: () => typeDirectory(typing ? directory : ''),
  }
}

/** Keeps a start on its machine once an image is attached, since the image
 *  goes up there as it is added: the machine picked last time answering then
 *  doesn't take the start, and the image, with it. */
export function useStartStays(
  { stay }: Pick<PwCodeStartLocation<unknown>, 'stay'>,
  attached: boolean
): void {
  // Each render, since an image can be attached before the machines are listed; staying where it stays changes nothing.
  useEffect(() => {
    if (attached) {
      stay()
    }
  })
}

export interface PwCodeStartPermission {
  mode: PermissionMode
  pick: (mode: PermissionMode) => void
  /** The widest mode the machine lets a picker offer, for `permissionModesUpTo`. */
  ceiling: string | undefined
  /** The modes the machine's pw code takes, for `permissionModesUpTo`. */
  accepted: readonly string[] | undefined
}

/** The mode a session starts in: the one saved, or one picked on this visit,
 *  within what the machine allows. A pick holds until the visit ends, so one
 *  the host declines to save, such as bypass, still applies to this start. */
export function useStartPermissionMode(
  preference: {
    saved: PermissionMode
    remember: (mode: PermissionMode) => void
  },
  machine:
    | Pick<PwCodeStartMachine, 'remoteMaxPermissionMode' | 'permissionModes'>
    | undefined,
  draft?: Pick<PwCodeStartDraft, 'mode'>
): PwCodeStartPermission {
  const [picked, setPicked] = useState<PermissionMode | null>(
    draft?.mode ?? null
  )
  return {
    mode: startingMode(picked ?? preference.saved, machine),
    pick: mode => {
      if (mode === 'plan') {
        return
      }
      setPicked(mode)
      preference.remember(mode)
    },
    ceiling: machine?.remoteMaxPermissionMode,
    accepted: wirePermissionModes(machine?.permissionModes),
  }
}

/** Which of a start's controls can change, each disabled while true. */
export interface PwCodeStartControls {
  disabled: {
    model: boolean
    effort: boolean
    allocation: boolean
    /** The account, as its panel and the model picker change it. */
    account: boolean
    /** The chip naming the account, which opens its panel. */
    accountChip: boolean
    /** Removing an image waiting to go with the first prompt. */
    images: boolean
  }
  /** A session can start on the machine, so the model picker reads its Claude
   *  models before it opens. */
  canStart: boolean
}

/** The model, effort, allocation, account and images hold while a session
 *  starts. The permission mode, machine and directory are not held, and a pick
 *  there reaches only the next start. Until a machine is chosen, its model,
 *  effort and account chip wait for one too. */
export function startControls(
  machine: Pick<PwCodeStartMachine, 'status' | 'remoteStart'> | undefined,
  starting: boolean
): PwCodeStartControls {
  const none = !machine
  return {
    disabled: {
      model: starting || none,
      effort: starting || none,
      allocation: starting,
      account: starting,
      accountChip: none,
      images: starting,
    },
    canStart: !!machine && canStartHere(machine),
  }
}

type ClaudeMachine = Pick<
  PwCodeStartMachine,
  'id' | 'claudeInstalled' | 'claudeCodeAllowed'
>

type ModelMachine = ClaudeMachine &
  Pick<
    PwCodeStartMachine,
    'antigravityAllowed' | 'antigravityInstalled' | 'antigravityAccounts'
  >

type StartApi = Pick<
  PwCodeApi,
  | 'useClaudeModels'
  | 'useClaudeAccountNames'
  | 'useAntigravityModels'
  | 'antigravityAccounts'
  | 'createSession'
  | 'sendMessage'
  | 'runSlashAction'
  | 'useSessions'
  | 'useSessionMutations'
  | 'seedSessionDetail'
  | 'dropStartDraft'
>

/** A model last picked for a session, and the allocation that billed it. */
export interface PwCodeLastModel {
  model?: string | undefined
  allocation?: string | undefined
}

// An account removed from the machine since would fail the start; a list still loading keeps it.
function useRememberedAccount(
  api: Pick<StartApi, 'useClaudeAccountNames'>,
  machine: string | undefined,
  ready: boolean,
  saved: string | undefined
): string | undefined {
  const names = api.useClaudeAccountNames(machine ?? '', ready && !!saved)
  const listed = !names.data || names.data.some(a => a.name === saved)
  // A cached list can predate an account added elsewhere, so the machine is asked again.
  const { mutate } = names
  useEffect(() => {
    if (saved && !listed) {
      void mutate()
    }
  }, [saved, listed, mutate])
  return ready && listed ? saved : undefined
}

/** `model`, or the first the Antigravity account's plan offers where it leaves
 *  that one out, so a change of account never lands on another provider. */
function onAntigravityPlan(
  model: string,
  offered: readonly { id: string }[] | undefined
): string {
  const first = offered?.[0]?.id
  return !first ||
    !isAntigravityModel(model) ||
    offered?.some(m => m.id === model)
    ? model
    : first
}

// A chat handed off carries on with the model it was talking to.
function useRememberedModel(
  api: Pick<StartApi, 'useClaudeModels'>,
  machine: ModelMachine | undefined,
  account: string | undefined,
  antigravityModels: readonly { id: string }[] | undefined,
  last: PwCodeLastModel,
  platformModels: readonly { id: string }[] | undefined,
  handedOff: boolean
): PwCodeLastModel | null {
  const claudeReady = runsClaude(machine)
  const antigravityReady = runsAntigravity(machine)
  // The picker asks for the same list, so this adds no request of its own.
  const claudeModels = api.useClaudeModels(
    machine?.id ?? '',
    undefined,
    account,
    claudeReady && !handedOff && isClaudeModel(last.model)
  )
  const runs = canRunModel(
    last.model,
    claudeReady,
    antigravityReady,
    platformModels,
    claudeModels.data ?? undefined,
    antigravityModels
  )
  return runs && !handedOff ? last : null
}

// Without an explicit model, an allocation can select the machine's platform default.
function takesAllocation(model: string | null | undefined) {
  return !model || billsAllocation(model)
}

/** The model, allocation and accounts a session starts on. */
export interface PwCodeStartModel {
  model: string | null | undefined
  allocation: string | null | undefined
  account: string | undefined
  /** The account picked on this visit, rather than one remembered. */
  pickedAccount: string | undefined
  antigravityAccount: string | undefined
  /** Picks a model with the account of the CLI that runs it. */
  switchAccount: (model: string, account?: string) => void
  pickModel: (model: string) => void
  pickAllocation: (allocation: string) => void
  /** Picks the account and remembers it for the machine. */
  pickAccount: (account: string) => void
  pickAntigravityAccount: (account: string) => void
}

/** What a start's picks hold for: a new sandbox's namespace, else the machine
 *  chosen or the one the start waits for, which keeps a pick made while it
 *  waits once it answers. */
export function startTarget(
  location: {
    machine?: Pick<PwCodeMachine, 'id'> | undefined
    pending?: Pick<PwCodeMachine, 'id'> | undefined
  },
  sandbox?: Pick<PwCodeSandboxTarget, 'cluster' | 'namespace'> | null
): string | undefined {
  return sandbox
    ? sandboxTargetKey(sandbox)
    : (location.machine?.id ?? location.pending?.id)
}

/** Picks hold for the target they were made for. Until then a session starts
 *  on the model last picked where the machine and the platform still offer
 *  it, else on the host's selected one, and on the account saved for the
 *  machine where the machine still lists it. An Antigravity model the account's
 *  plan leaves out gives way to the first the plan offers. */
export function useStartModel(
  api: Pick<
    StartApi,
    | 'useClaudeModels'
    | 'useClaudeAccountNames'
    | 'useAntigravityModels'
    | 'antigravityAccounts'
  >,
  {
    machine,
    target = machine?.id,
    platform,
    last,
    account: accountPreference,
    antigravityAccount: antigravityPreference,
    handedOff,
  }: {
    machine: ModelMachine | undefined
    /** What picks hold for, as `startTarget` names it; the machine's id by default. */
    target?: string | undefined
    /** The platform's models and the host's selected model and allocation,
     *  such as its chat's; `usePlatformDefaults` gives all three to a host
     *  without one. */
    platform: {
      /** The platform's models: undefined while they load, or when they failed to. */
      models: readonly { id: string }[] | undefined
      model: string | null | undefined
      allocation: string | null | undefined
    }
    last: PwCodeLastModel
    /** The Claude Code account saved for this machine. */
    account: {
      saved: string | undefined
      remember: (account: string) => void
    }
    /** The Antigravity account saved for this machine. */
    antigravityAccount?:
      | {
          saved: string | undefined
          remember: (account: string) => void
        }
      | undefined
    /** A chat handed off to the session, which keeps the host's selected model. */
    handedOff: boolean
  }
): PwCodeStartModel {
  const [picked, setPicked] = useState<{
    target: string | undefined
    model?: string
    /** The Antigravity account in use as the model was picked. */
    pickedOn?: string | undefined
    allocation?: string
    account?: string
    antigravityAccount?: string
  } | null>(null)
  const choice = picked?.target === target ? picked : null
  const currentTarget = useRef(target)
  currentTarget.current = target
  const remembered = useRememberedAccount(
    api,
    machine?.id,
    runsClaude(machine),
    accountPreference.saved
  )
  const account = choice?.account ?? remembered
  const rememberedAntigravity = useRememberedAccount(
    api.antigravityAccounts,
    machine?.id,
    antigravityOnMachine(machine).available,
    antigravityPreference?.saved
  )
  const antigravityAccount = choice?.antigravityAccount ?? rememberedAntigravity
  // The picker asks for the same list, so this adds no request of its own.
  const antigravity = api.useAntigravityModels(
    machine?.id ?? '',
    runsAntigravity(machine) &&
      (isAntigravityModel(choice?.model) ||
        (!handedOff && isAntigravityModel(last.model))),
    false,
    antigravityAccount
  )
  // A platform that predates the route answers not_found; the machine runs none it can check.
  const antigravityModels =
    antigravity.error?.code === 'not_found'
      ? []
      : (antigravity.data ?? undefined)
  const lastModel = useRememberedModel(
    api,
    machine,
    account,
    antigravityModels,
    last.model
      ? { ...last, model: onAntigravityPlan(last.model, antigravityModels) }
      : last,
    platform.models,
    handedOff
  )
  const pick = (change: {
    model?: string
    allocation?: string
    account?: string
    antigravityAccount?: string
  }) => {
    // A removed account falls back once its sign-out ends, by when there may be newer picks, or another target.
    const current = currentTarget.current === target
    setPicked(previous => {
      const own = previous?.target === target
      if (!own && !current) {
        return previous
      }
      return {
        ...(own ? previous : null),
        ...change,
        ...(change.model !== undefined && {
          pickedOn: change.antigravityAccount ?? antigravityAccount,
        }),
        target,
      }
    })
    if (change.antigravityAccount !== undefined) {
      antigravityPreference?.remember(change.antigravityAccount)
    }
    if (change.account !== undefined) {
      accountPreference.remember(change.account)
    }
  }
  // A model picked on the account in use stands, as the picker may have read a newer list.
  const pickedModel =
    choice?.model && choice.pickedOn !== antigravityAccount
      ? onAntigravityPlan(choice.model, antigravityModels)
      : choice?.model
  const model = pickedModel ?? lastModel?.model ?? platform.model
  return {
    model,
    allocation: takesAllocation(model)
      ? (choice?.allocation ?? lastModel?.allocation ?? platform.allocation)
      : null,
    account,
    pickedAccount: choice?.account,
    antigravityAccount,
    switchAccount: (model, account) => {
      if (account === undefined) {
        pick({ model })
      } else if (isAntigravityModel(model)) {
        pick({ model, antigravityAccount: account })
      } else {
        pick({ model, account })
      }
    },
    pickModel: model => pick({ model }),
    pickAllocation: allocation => pick({ allocation }),
    pickAccount: account => pick({ account }),
    pickAntigravityAccount: account => pick({ antigravityAccount: account }),
  }
}

/** Images that wait to go with a session's first prompt. */
export interface PwCodeStartImages {
  count: number
  /** As the composer shows them, for the first message to show them too while the session starts. */
  shown?: readonly PwCodeComposerImage[] | undefined
  /** Saves them with the session, telling `onSaving` how much has gone where
   *  the host can say; null when one could not be saved, which the host
   *  reports, or once `signal` stopped them. */
  saveTo: (
    machine: string,
    sessionId: string,
    onSaving?: (saving: PwCodeImagesSaving) => void,
    signal?: AbortSignal
  ) => Promise<PwCodeSavedImage[] | null>
}

/** A start under way, which the reader follows until the session opens. */
export interface PwCodeStartProgress {
  /** The session's first message, as the session shows it. */
  text: string
  images: readonly PwCodeComposerImage[]
  /** How many images go with the message, whether or not the host shows them. */
  imageCount: number
  /** The machine's name. */
  machine: string
  step: 'creating' | 'saving' | 'sending'
  /** How much of the images has gone, while they are saved, where the host can say. */
  saving?: PwCodeImagesSaving | undefined
  startedAt: string
}

/** What the start is doing, worded for the line under the first message. */
export function startProgressWord(
  progress: PwCodeStartProgress,
  t: PwCodeTranslator<'agents'>
): string {
  const { machine, step, saving } = progress
  if (step === 'creating') {
    return t('start.progressCreating', { machine })
  }
  if (step === 'sending') {
    return t('start.progressSending', { machine })
  }
  const count = progress.imageCount
  return saving && saving.total > 0
    ? t('start.progressSavingOf', {
        count,
        sent: formatBytes(Math.min(saving.sent, saving.total)),
        total: formatBytes(saving.total),
      })
    : t('start.progressSaving', { count })
}

/** The first message as it shows while the session starts, its images drawn
 *  from the composer's previews. */
export function startProgressMessage(
  progress: Pick<PwCodeStartProgress, 'text' | 'images'>
): ChatMessage {
  const attachments = composerAttachments(progress.images)
  return {
    id: 'start',
    role: 'user',
    content: progress.text,
    ...(attachments.length ? { attachments } : {}),
  }
}

/** The start as it begins, before the machine has answered. */
function startingProgress(
  machine: Pick<PwCodeStartMachine, 'id'> &
    Partial<Pick<PwCodeStartMachine, 'name'>>,
  first: string,
  images: PwCodeStartImages | undefined
): PwCodeStartProgress {
  const imageCount = images?.count ?? 0
  const shown = imageCount ? (images?.shown ?? []) : []
  return {
    // As the message will be sent, naming each image, so it reads the same once the session opens.
    text: withImagePlaceholders(first, shown),
    images: shown,
    imageCount,
    machine: machine.name || machine.id,
    step: 'creating',
    startedAt: DateTime.now().toISO() ?? '',
  }
}

/** The session as it opens: the first message last in its history, the way the
 *  machine records it, whether or not its turn has recorded it yet. */
function openingDetail(
  created: Schemas['AgentSessionDetail'],
  text: string,
  images: readonly PwCodeSavedImage[],
  prompt?: PwCodeOpeningPrompt
): Schemas['AgentSessionDetail'] {
  const history = created.history ?? []
  if (history.some(item => item.kind === 'user')) {
    return created
  }
  const first: Schemas['HistoryItem'] = {
    kind: 'user',
    text,
    ...(prompt ? { turnId: prompt.turnId } : {}),
    ...(images.length
      ? {
          images: images.map(({ preview }) => ({
            mime: preview.mime,
            data: preview.data,
          })),
        }
      : {}),
  }
  return { ...created, history: [...history, first] }
}

export interface PwCodeStartSession {
  /** A machine and an absolute directory are chosen, and nothing holds the start back. */
  ready: boolean
  starting: boolean
  /** Why the last start failed: the machine's refusal, or what was thrown. A
   *  refusal of its directories goes once others are chosen. */
  error: unknown
  /** The working directory and added folders of the last start, which the ones
   *  chosen can differ from by the time it is refused. */
  startedIn: readonly string[]
  /** Why the last start was not tried, worded for the reader. */
  blocked: string | null
  /** The start under way, until it fails, or for good once it opens the session. */
  progress: PwCodeStartProgress | null
  /** Stops the start under way, handing its prompt back to the composer at
   *  once and deleting any session it made; undefined while there is none to
   *  stop, or once its message is on its way and can't be taken back. */
  cancel: (() => void) | undefined
  /** Starts the session with `prompt` as its first message. False hands the
   *  prompt back to the composer. */
  start: (prompt: string) => Promise<boolean>
  /** A prompt can be held for the machine a start waits for. */
  canHold: boolean
  /** The prompt held until that machine answers, if one is. */
  held: string | null
  /** A held prompt whose start failed, or the `draft`'s, which the composer takes back. */
  heldFailed: boolean
  /** Takes the held prompt back, so it is not sent. */
  takeHeld: () => string | null
}

type StartChoices = {
  directory: string
  addDirs?: string[]
  mode: PermissionMode
  model: string | null | undefined
  effort: EffortLevel | ''
  allocation: string | null | undefined
  account: string | undefined
  antigravityAccount?: string | undefined
}

function sessionBody(
  machine: Pick<
    PwCodeStartMachine,
    'claudeCodeAllowed' | 'antigravityAllowed' | 'antigravityAccounts'
  >,
  {
    directory,
    addDirs,
    mode,
    model,
    effort,
    allocation,
    account,
    antigravityAccount,
  }: StartChoices,
  prompt: string
): Schemas['CreateSessionBody'] {
  return {
    workspace: directory,
    ...(addDirs?.length ? { addDirs } : {}),
    ...(model ? { model } : {}),
    ...(effort ? { effort } : {}),
    ...(billsAllocation(model) && allocation ? { allocation } : {}),
    ...(machine.claudeCodeAllowed && account ? { claudeAccount: account } : {}),
    ...(machine.antigravityAllowed &&
    machine.antigravityAccounts &&
    antigravityAccount
      ? { antigravityAccount }
      : {}),
    permissionMode: startWireMode(mode),
    ...(prompt ? { prompt } : {}),
  }
}

type StartCommand = Extract<SlashAction, { kind: 'goal' | 'plan' }>

/** A start under way, which the reader can stop until its message is on its way. */
interface StartJob {
  stop: AbortController
  /** As last set, which a stop reads before React has drawn it. */
  step: PwCodeStartProgress['step']
  /** Unset for a start that carries a chat, which the start screen would not open on again. */
  draft: Omit<PwCodeStartDraft, 'images'> | undefined
}

/** The drafts whose prompt a composer took, so one drawn anew on the same
 *  screen does not take it again. */
const takenDrafts = new WeakSet<PwCodeStartDraft>()

/** `/goal` or `/plan` typed as the first prompt. The machine refuses either as
 *  a message, since each has a route of its own, as typed in an open session. */
function startCommand(typed: string): StartCommand | null {
  const action = slashAction(typed, {})
  return action.kind === 'goal' || action.kind === 'plan' ? action : null
}

/** Starts a session, reads the listing again so it shows there, and hands it
 *  to `onStarted` once its first prompt is sent, opening on that prompt. With
 *  images, or for a typed `/goal` or `/plan`, the session is created empty
 *  first, then the images go with the prompt or the command runs; a session
 *  whose start fails after that is deleted, so nothing is left behind and a
 *  retry starts afresh. `progress` follows the start meanwhile. */
export function useStartSession(
  api: Pick<
    StartApi,
    | 'createSession'
    | 'sendMessage'
    | 'runSlashAction'
    | 'useSessions'
    | 'useSessionMutations'
    | 'seedSessionDetail'
    | 'dropStartDraft'
  >,
  options: {
    machine:
      | (Pick<
          PwCodeStartMachine,
          | 'id'
          | 'claudeCodeAllowed'
          | 'antigravityAllowed'
          | 'antigravityAccounts'
        > &
          Partial<Pick<PwCodeStartMachine, 'name'>>)
      | undefined
    directory: string
    addDirs?: string[]
    mode: PermissionMode
    model: string | null | undefined
    /** Empty starts at the machine's own level. */
    effort: EffortLevel | ''
    allocation: string | null | undefined
    account: string | undefined
    antigravityAccount?: string | undefined
    images?: PwCodeStartImages | undefined
    /** The first message to send for what the reader typed. */
    firstPrompt?: ((typed: string) => string) | undefined
    /** Something the first message needs has not arrived yet. */
    waiting?: boolean | undefined
    /** The machine a prompt sent now is held for until it answers (`PwCodeStartLocation`'s `holdsFor`). */
    pending?: string | undefined
    /** One of the reader's groups to put the session in. */
    group?: string | undefined
    /** The session started, but its machine refused to put it in the group. */
    onGroupRefused?: ((refusal: unknown) => void) | undefined
    /** Keeps the folders the session started in, for the next start on its machine. */
    rememberFolders?:
      | ((machine: string, started: PwCodeStartFolders) => void)
      | undefined
    /** The start the screen opens on again, as `useStartDraft` returns it: its
     *  prompt comes back as a held one whose start failed does. */
    draft?: PwCodeStartDraft | undefined
    /** The host opens the session, while the screen that started it is still open. */
    onStarted: (machine: string, sessionId: string) => void
  }
): PwCodeStartSession {
  const { machine, directory, images, firstPrompt, draft, onStarted } = options
  const t = usePwCodeTranslations('agents')
  const { mutate } = api.useSessions()
  const { deleteSession, groupSession } = api.useSessionMutations()
  // A start can finish after the reader has left, and opening the session then
  // would take them back.
  const mounted = useMounted()
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const [startedIn, setStartedIn] = useState<readonly string[]>([])
  const chosen = JSON.stringify([machine?.id, directory, options.addDirs ?? []])
  const [lastChosen, setLastChosen] = useState(chosen)
  // As it changes rather than by comparing with the start's: the default directory can move on before a refusal arrives, which is still to be shown.
  if (lastChosen !== chosen) {
    setLastChosen(chosen)
    if (isUnlistedDirectory(error)) {
      setError(null)
    }
  }
  const [blocked, setBlocked] = useState<string | null>(null)
  const [progress, setProgress] = useState<PwCodeStartProgress | null>(null)
  /** The start under way; replaced by the next, or cleared once it ends or is stopped. */
  const current = useRef<StartJob | null>(null)
  const live = (job: StartJob) => current.current === job
  const step = (job: StartJob, change: Partial<PwCodeStartProgress>) => {
    if (!live(job)) {
      return
    }
    if (change.step) {
      job.step = change.step
    }
    setProgress(shown => shown && { ...shown, ...change })
  }
  // A relative path would root the agent wherever the daemon was started.
  const ready =
    !!machine && directory.startsWith('/') && !starting && !options.waiting

  // Grouped before the host opens it, so the list never shows it outside the
  // group. A refusal leaves the session started: its first turn may be running.
  const started = async (
    job: StartJob,
    machineId: string,
    id: string,
    text: string,
    opening?: Schemas['AgentSessionDetail'],
    prompt?: PwCodeOpeningPrompt
  ) => {
    rememberSentPrompt(machineId, id, text)
    options.rememberFolders?.(machineId, {
      directory,
      addDirs: options.addDirs ?? [],
    })
    const { group, onGroupRefused } = options
    if (group) {
      const refusal = await groupSession({ machineId, id }, group).catch(
        (thrown: unknown) => thrown
      )
      if (refusal) {
        onGroupRefused?.(refusal)
      }
    }
    void mutate()
    if (mounted.current) {
      if (opening) {
        api.seedSessionDetail(
          machineId,
          id,
          opening,
          prompt && {
            ...prompt,
            addDirs: opening.addDirs?.map(dir => dir.path),
            start: job.draft && {
              ...job.draft,
              images: takenBackImages([prompt]).map(({ ref, preview }) => ({
                placeholder: ref.placeholder,
                preview,
              })),
            },
          }
        )
      }
      onStarted(machineId, id)
    }
  }

  type Target = NonNullable<typeof machine>
  type Created = Schemas['AgentSessionDetail']

  /** The new session, or null once its refusal is kept or the start was stopped. */
  const create = async (on: Target, prompt: string, job: StartJob) => {
    const { data, error: failed } = await api.createSession(
      on.id,
      sessionBody(on, options, prompt)
    )
    // The create is never cut short, since the machine may make the session
    // anyway; one made for a start stopped meanwhile goes, and its turn with it.
    if (!live(job)) {
      if (data?.id) {
        await deleteSession({ machineId: on.id, id: data.id }).catch(() => {})
      }
      return null
    }
    if (failed) {
      setError(failed)
      return null
    }
    return data?.id ? data : null
  }

  const send = async (
    on: Target,
    created: Created,
    first: string,
    job: StartJob
  ) => {
    const { id } = created
    let saved: PwCodeSavedImage[] | null = []
    if (images?.count) {
      step(job, { step: 'saving' })
      saved = await images.saveTo(
        on.id,
        id,
        saving => step(job, { saving }),
        job.stop.signal
      )
    }
    if (saved === null || !live(job)) {
      return false
    }
    const refs = saved.map(image => image.ref)
    const text = withImagePlaceholders(first, refs)
    step(job, { step: 'sending', text })
    const { data, error: failed } = await api.sendMessage(on.id, id, {
      text,
      images: refs,
    })
    if (failed) {
      setError(failed)
      return false
    }
    const prompt = data?.turnId
      ? {
          turnId: data.turnId,
          text,
          images: refs,
          previews: saved.map(s => s.preview),
        }
      : undefined
    await started(
      job,
      on.id,
      id,
      text,
      openingDetail(created, text, saved, prompt),
      prompt
    )
    return true
  }

  /** Runs the command, as typed in an open session, and sends the task `/plan`
   *  hands back as the first message. False once its refusal is kept. */
  const runCommand = async (
    on: Target,
    created: Created,
    typed: string,
    command: StartCommand,
    job: StartJob
  ) => {
    const { id } = created
    step(job, { step: 'sending' })
    const outcome = await api.runSlashAction(on.id, id, command, path =>
      t('detail.planOnMachine', { path })
    )
    if (outcome.kind === 'refused') {
      setError(outcome.error)
      return false
    }
    if (outcome.kind === 'send') {
      return send(on, created, outcome.text, job)
    }
    // The machine files /goal as the session's first record, which the list names it by.
    await started(job, on.id, id, command.kind === 'goal' ? typed : '')
    return true
  }

  // A session left after a failed start would sit on the machine with nothing
  // naming it, and the machine keeps it for good unless retention is set.
  const filled = async (
    on: Target,
    id: string,
    fill: () => Promise<boolean>
  ) => {
    let done = false
    try {
      done = await fill()
    } finally {
      if (!done) {
        await deleteSession({ machineId: on.id, id }).catch(() => {})
      }
    }
    return done
  }

  const attempt = async (on: Target, prompt: string, job: StartJob) => {
    const command = startCommand(prompt)
    // Neither command's route takes images or a chat, so this is said before any session exists.
    if (command && (images?.count || firstPrompt)) {
      setBlocked(t('start.commandAlone', { command: `/${command.kind}` }))
      return false
    }
    const first = firstPrompt?.(prompt) ?? prompt
    const begun = startingProgress(on, first, images)
    setProgress(begun)
    const createsEmpty = begun.imageCount > 0 || command !== null
    const created = await create(on, createsEmpty ? '' : first, job)
    if (!created) {
      return false
    }
    if (createsEmpty) {
      return filled(on, created.id, () =>
        command
          ? runCommand(on, created, prompt, command, job)
          : send(on, created, first, job)
      )
    }
    // The machine took the prompt with the session, so its turn is under way.
    step(job, { step: 'sending' })
    const { id, turnId } = created
    const opening = first && turnId ? { turnId, text: first } : undefined
    await started(
      job,
      on.id,
      id,
      first,
      openingDetail(created, first, [], opening),
      opening
    )
    return true
  }

  /** Resolves to whether the session started, or to false at once when the start is stopped. */
  const begin = (on: Target, prompt: string): Promise<boolean> => {
    const job: StartJob = {
      stop: new AbortController(),
      step: 'creating',
      draft: firstPrompt
        ? undefined
        : {
            prompt,
            machine: on.id,
            directory,
            addDirs: options.addDirs ?? [],
            mode: options.mode,
            group: options.group,
          },
    }
    const stopped = new Promise<false>(resolve =>
      job.stop.signal.addEventListener('abort', () => resolve(false), {
        once: true,
      })
    )
    current.current = job
    setStarting(true)
    setStartedIn([directory, ...(options.addDirs ?? [])])
    setError(null)
    setBlocked(null)
    const attempted = (async () => {
      let done = false
      try {
        done = await attempt(on, prompt, job)
        return done
      } catch (thrown) {
        if (live(job)) {
          setError(thrown)
        }
        return false
      } finally {
        // A stopped start has handed everything back already, and a later one may be under way.
        if (live(job)) {
          current.current = null
          setStarting(false)
          // Kept once the session opens, so the screen that started it never shows its composer again on the way.
          if (!done) {
            setProgress(null)
          }
        }
      }
    })()
    return Promise.race([attempted, stopped])
  }

  const stopStart = useCallback(() => {
    const job = current.current
    if (!job || job.step === 'sending') {
      return
    }
    current.current = null
    job.stop.abort()
    setStarting(false)
    setProgress(null)
  }, [])

  const [held, setHeld] = useState<{
    text: string
    on: string
    state: 'waiting' | 'sending' | 'failed'
  } | null>(() =>
    draft && !takenDrafts.has(draft)
      ? { text: draft.prompt, on: draft.machine, state: 'failed' }
      : null
  )
  const canHold =
    !machine && !!options.pending && !held && !starting && !options.waiting

  const start = async (prompt: string): Promise<boolean> => {
    if (ready && machine) {
      return begin(machine, prompt)
    }
    if (canHold && options.pending) {
      setHeld({ text: prompt, on: options.pending, state: 'waiting' })
      return true
    }
    return false
  }

  // biome-ignore lint/correctness/useExhaustiveDependencies: begin is new each render; the hold and its machine are what call for a send
  useEffect(() => {
    if (held?.state !== 'waiting') {
      return
    }
    // Never send a held prompt to a fallback machine.
    if ((machine?.id ?? options.pending) !== held.on) {
      setHeld({ ...held, state: 'failed' })
      return
    }
    if (!ready || !machine) {
      return
    }
    setHeld({ ...held, state: 'sending' })
    void begin(machine, held.text).then(done =>
      setHeld(done ? null : { ...held, state: 'failed' })
    )
  }, [held, ready, machine, options.pending])

  return {
    ready,
    starting,
    error,
    startedIn,
    blocked,
    progress,
    cancel: progress && progress.step !== 'sending' ? stopStart : undefined,
    start,
    canHold,
    held: held && held.state !== 'failed' ? held.text : null,
    heldFailed: held?.state === 'failed',
    takeHeld: () => {
      if (!held || held.state === 'sending') {
        return null
      }
      if (draft) {
        takenDrafts.add(draft)
        api.dropStartDraft(draft)
      }
      setHeld(null)
      return held.text
    },
  }
}
