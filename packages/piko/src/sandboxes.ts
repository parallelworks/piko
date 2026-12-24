// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PermissionMode } from '@parallelworks/ui/ai/headless'
import { useState } from 'react'
import type { PwCodeClient, PwCodeResult, Schemas } from './apiClient'
import { isSandbox, type PwCodeMachine } from './machine'
import type { PwCodeTranslator } from './messages'
import { createQuery } from './query'
import {
  machineMenu,
  type PwCodeMachineChoice,
  type PwCodeMachineMenu,
} from './startPage'
import type { PwCodeStartMachine } from './startSession'

type Translate = PwCodeTranslator<'agents'>

/** A cluster with pw code on, and the namespaces in it the reader may start a sandbox in. */
export type PwCodeSandboxCluster = Schemas['AgentSandboxCluster']
export type PwCodeSandboxStatus = Schemas['AgentSandboxStatus']
/** A repository, bucket or shared volume in a folder of a sandbox's work directory. */
export type PwCodeSandboxSource = Schemas['AgentSandboxSource']
/** A source to add to a sandbox, when it starts or while it runs. */
export type PwCodeSandboxSourceBody = Schemas['SandboxSourceBody']
export type PwCodeSharedVolume = Schemas['AgentSandboxSharedVolume']

/** A namespace a new sandbox can start in, with the sizes it offers, the first the default. */
export interface PwCodeSandboxTarget {
  cluster: string
  namespace: string
  sizes: Schemas['AgentSandboxSize'][]
  /** The widest mode a session runs in there. */
  permissionCeiling: string
  /** The volume claims a sandbox there may mount when it starts. */
  sharedVolumes: PwCodeSharedVolume[]
  /** The groups whose members can reach a sandbox there, with its files and credentials; undefined when the
   *  platform couldn't check. */
  groups: string[] | undefined
  /** Someone besides the platform's groups and the reader can reach it too, such as a service account. */
  others: boolean
}

/** How often a starting sandbox is asked how far it is. */
export const SANDBOX_PROGRESS_MS = 2000

/** The modes a sandbox's session can start in, as its start route takes
 *  them; its namespace's ceiling caps them further. */
export const SANDBOX_PERMISSION_MODES: readonly PermissionMode[] = [
  'read-only',
  'accept-edits',
  'auto',
  'bypass-permissions',
]

/** The namespaces a reader can start a sandbox in, one per cluster and namespace. */
export function sandboxTargets(
  clusters: readonly PwCodeSandboxCluster[] | null | undefined
): PwCodeSandboxTarget[] {
  return (clusters ?? []).flatMap(c =>
    (c.namespaces ?? []).map(n => ({
      cluster: c.name,
      namespace: n.name,
      sizes: n.sizes ?? [],
      permissionCeiling: n.permissionCeiling,
      sharedVolumes: n.sharedVolumes ?? [],
      groups: n.groups ?? undefined,
      others: n.others,
    }))
  )
}

/** The clusters that didn't say which namespaces the reader may use, so a
 *  menu can say why they offer none. */
export function sandboxClustersDown(
  clusters: readonly PwCodeSandboxCluster[] | null | undefined
): string[] {
  return (clusters ?? []).filter(c => c.error).map(c => c.name)
}

/** Names a sandbox target, so a menu can tell it from a machine's id. */
export function sandboxTargetKey(
  target: Pick<PwCodeSandboxTarget, 'cluster' | 'namespace'>
): string {
  return `sandbox:${target.cluster}/${target.namespace}`
}

/** What can be done to a sandbox in `state` besides deleting it: stop one
 *  that runs or starts, and start one that stopped or failed again. */
export function sandboxActions(state: string | undefined): {
  stop: boolean
  resume: boolean
} {
  return {
    stop: state === 'running' || state === 'starting',
    resume: state === 'stopped' || state === 'failed',
  }
}

/** The steps a starting sandbox's page shows, as `sandbox.` keys of `agents`. */
export const SANDBOX_STEPS = [
  'phaseScheduling',
  'phasePulling',
  'phaseStarting',
  'phaseSession',
] as const

/** The step of `SANDBOX_STEPS` a starting sandbox is on, from how far its pod
 *  is. A phase that says no step, or none from a cluster that didn't answer,
 *  keeps `last`, so the page never steps back. */
export function sandboxStep(phase: string | undefined, last: number): number {
  switch (phase) {
    case 'scheduling':
      return 0
    case 'pulling':
      return 1
    case 'starting':
      return 2
    case 'running':
      return 3
    default:
      return last
  }
}

/** `sandboxStep` across reads of the sandbox. */
export function useSandboxStep(
  status: Pick<PwCodeSandboxStatus, 'progress'> | undefined
): number {
  const [last, setLast] = useState(0)
  const step = sandboxStep(status?.progress?.phase, last)
  if (step !== last) {
    setLast(step)
  }
  return step
}

/** What a sandbox's page says of it: `starting` while it starts, `opening`
 *  while its first session opens, `gone` once it no longer exists, and
 *  otherwise how it settled. */
export interface PwCodeSandboxPage {
  kind:
    | 'starting'
    | 'opening'
    | 'failed'
    | 'stopped'
    | 'ready'
    | 'sessionFailed'
    | 'gone'
  tone: 'danger' | 'info'
  title: string
  /** Kubernetes' reason for its pod, such as Unschedulable, as it wrote it. */
  reason: string | undefined
  /** Under the title: Kubernetes' message for its pod as it wrote it, else the
   *  platform's record of why it or its session failed, or what to do next. */
  detail: string | undefined
  /** Said while it starts and its cluster didn't say how far it is. */
  unanswered: string | undefined
  /** What a screen reader is told as it changes: the step while it starts. */
  announcement: string
  /** It can be started again. */
  resumable: boolean
}

export function sandboxPage(
  status: PwCodeSandboxStatus,
  step: number,
  t: Translate
): PwCodeSandboxPage {
  const sandbox = status.machine.sandbox
  const { progress } = status
  const page = (
    kind: PwCodeSandboxPage['kind'],
    tone: PwCodeSandboxPage['tone'],
    title: string,
    more: Partial<PwCodeSandboxPage> = {}
  ): PwCodeSandboxPage => ({
    kind,
    tone,
    title,
    reason: undefined,
    detail: undefined,
    unanswered: undefined,
    announcement: title,
    resumable: false,
    ...more,
  })
  if (!sandbox || progress?.phase === 'gone') {
    return page('gone', 'info', t('sandbox.goneTitle'))
  }
  switch (sandbox.state) {
    case 'failed':
      // A start that timed out says only that; the scheduler's own reason says why.
      return page('failed', 'danger', t('sandbox.failedTitle'), {
        reason: progress?.reason,
        detail:
          progress?.reason || progress?.message
            ? progress.message
            : sandbox.error,
        resumable: true,
      })
    case 'stopped':
      return page('stopped', 'info', t('sandbox.stoppedTitle'), {
        resumable: true,
      })
    case 'running':
      if (sandbox.sessionId) {
        return page('opening', 'info', t('sandbox.readyTitle'), {
          announcement: t('sandbox.phaseSession'),
        })
      }
      return sandbox.error
        ? page('sessionFailed', 'danger', t('sandbox.sessionFailedTitle'), {
            detail: sandbox.error,
          })
        : page('ready', 'info', t('sandbox.readyTitle'), {
            detail: t('sandbox.readyBody'),
          })
    default:
      return page('starting', 'info', t('sandbox.title'), {
        reason: progress?.reason,
        detail: progress?.message,
        unanswered: progress ? undefined : t('sandbox.clusterUnanswered'),
        announcement: t(`sandbox.${SANDBOX_STEPS[step] ?? 'phaseScheduling'}`),
      })
  }
}

/** A read of a sandbox refused because the reader has none by that id. */
export function sandboxGone(error: unknown): boolean {
  return (
    (error as { code?: unknown } | null | undefined)?.code ===
    'agents_machine_not_found'
  )
}

/** A sandbox is done starting once it runs, failed or was stopped: the
 *  platform marks it running only once its first session, if any, was created
 *  or refused. */
export function sandboxSettled(
  status: PwCodeSandboxStatus | undefined
): boolean {
  switch (status?.machine.sandbox?.state) {
    case 'running':
    case 'failed':
    case 'stopped':
      return true
    default:
      return status?.progress?.phase === 'gone'
  }
}

/** Where a file or folder of a sandbox's work directory downloads from, as itself or a tar of the folder, and
 *  where a file uploads to with PUT; an empty path is the whole work directory. */
export function sandboxFilesPath(machine: string, path: string): string {
  const query = new URLSearchParams({ path: path.replace(/^\/+/, '') })
  return `/api/code/sandboxes/${encodeURIComponent(machine)}/files?${query}`
}

/** Where an uploaded file lands: its name in `folder` of the work directory, or at its top. */
export function sandboxUploadPath(folder: string, name: string): string {
  const base = folder.trim().replace(/^\/+|\/+$/g, '')
  return base ? `${base}/${name}` : name
}

/** A source added for writing that the session can't write to, or a repository it can't push to. */
export function sourceReadOnly(source: PwCodeSandboxSource): boolean {
  return !source.writable && !!source.readOnlyReason
}

export function sandboxesApi(client: PwCodeClient) {
  const useQuery = createQuery(client)

  /** The buckets the reader can reach, to add to a sandbox. */
  function useBuckets() {
    return useQuery('/api/storage', {
      params: { query: { category: 'buckets' } },
    })
  }

  /** The clusters and namespaces a sandbox can start in. */
  function useSandboxTargets(enabled = true) {
    // Each read asks every cluster with pw code on whether the reader may use each namespace.
    return useQuery('/api/code/sandbox-targets', enabled ? {} : null, {
      revalidateOnFocus: false,
      revalidateIfStale: false,
    })
  }

  /** The sandbox and how far it is from running, asked again until it
   *  settles, and after a failed read as often, while it is shown. */
  function useSandbox(machine: string | undefined) {
    return useQuery(
      '/api/code/sandboxes/{machine}',
      machine ? { params: { path: { machine } } } : null,
      {
        refreshInterval: latest =>
          sandboxSettled(latest) ? 0 : SANDBOX_PROGRESS_MS,
        // SWR's own retries back off into minutes, and stop the poll meanwhile.
        onErrorRetry: (error, _key, _config, revalidate, attempt) => {
          if (sandboxGone(error)) {
            return
          }
          setTimeout(() => void revalidate(attempt), SANDBOX_PROGRESS_MS)
        },
      }
    )
  }

  function startSandbox(
    body: Schemas['StartSandboxBody']
  ): Promise<PwCodeResult<Schemas['AgentMachine']>> {
    return client.POST('/api/code/sandboxes', { body })
  }

  function stopSandbox(
    machine: string
  ): Promise<PwCodeResult<Schemas['AgentMachine']>> {
    return client.POST('/api/code/sandboxes/{machine}/stop', {
      params: { path: { machine } },
    })
  }

  function resumeSandbox(
    machine: string
  ): Promise<PwCodeResult<Schemas['AgentMachine']>> {
    return client.POST('/api/code/sandboxes/{machine}/resume', {
      params: { path: { machine } },
    })
  }

  function deleteSandbox(machine: string): Promise<PwCodeResult<unknown>> {
    return client.DELETE('/api/code/sandboxes/{machine}', {
      params: { path: { machine } },
    })
  }

  /** Adds repositories and buckets to a running sandbox, answering once they're in. */
  function addSandboxSources(
    machine: string,
    sources: PwCodeSandboxSourceBody[]
  ): Promise<PwCodeResult<Schemas['AgentMachine']>> {
    return client.POST('/api/code/sandboxes/{machine}/sources', {
      params: { path: { machine } },
      body: { sources },
    })
  }

  /** Takes a source off a sandbox and its credential out of the pod; its files stay. */
  function removeSandboxSource(
    machine: string,
    source: string
  ): Promise<PwCodeResult<Schemas['AgentMachine']>> {
    return client.DELETE('/api/code/sandboxes/{machine}/sources/{source}', {
      params: { path: { machine, source } },
    })
  }

  /** What /diff shows in the session, read when `enabled`. */
  function useSessionDiff(machine: string, id: string, enabled: boolean) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/diff',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false }
    )
  }

  return {
    useBuckets,
    useSandboxTargets,
    useSandbox,
    startSandbox,
    stopSandbox,
    resumeSandbox,
    deleteSandbox,
    addSandboxSources,
    removeSandboxSource,
    useSessionDiff,
  }
}

/** Why a sandbox's composer is locked, when the sandbox isn't running. */
export function sandboxComposerLock(
  state: string | undefined,
  machine: string,
  t: Translate
): string | null {
  switch (state) {
    case 'starting':
      return t('detail.composerSandboxStarting', { machine })
    case 'stopped':
      return t('detail.composerSandboxStopped', { machine })
    case 'failed':
      return t('detail.composerSandboxFailed', { machine })
    default:
      return null
  }
}

const SANDBOX_AWAY = ['starting', 'stopped', 'failed'] as const
type SandboxAway = (typeof SANDBOX_AWAY)[number]

/** A sandbox the platform starts, stopped or failed to start, rather than one
 *  whose pw code doesn't answer. */
function sandboxAway(m: Pick<PwCodeMachine, 'kind' | 'status'>): boolean {
  return isSandbox(m) && (SANDBOX_AWAY as readonly string[]).includes(m.status)
}

/** The start page's machine menu, with the reader's sandboxes that are
 *  starting, stopped or failed listed apart from the machines not answering,
 *  each saying which; choosing one opens its own page, where it can be
 *  followed, started again or deleted. */
export interface PwCodeStartMachineMenu extends PwCodeMachineMenu {
  sandboxes: PwCodeMachineChoice[]
}

export function startMachineMenu<M extends PwCodeStartMachine>(
  location: Parameters<typeof machineMenu<M>>[0],
  t: Translate
): PwCodeStartMachineMenu {
  const menu = machineMenu(
    { ...location, down: location.down.filter(m => !sandboxAway(m)) },
    t
  )
  const away = location.down.filter(
    m => sandboxAway(m) && m.id !== location.pending?.id
  )
  const sandboxes = away.map(m => ({
    id: m.id,
    label: m.name,
    description: t('machine.withState', {
      kind: t('machine.sandbox'),
      state: t(`machine.${m.status as SandboxAway}`),
    }),
    checked: false,
    disabled: false,
  }))
  return {
    ...menu,
    sandboxes,
    downLabel:
      menu.downLabel ??
      (sandboxes.length > 0 && menu.down.length > 0
        ? t('start.notAnswering', { count: menu.down.length })
        : undefined),
  }
}
