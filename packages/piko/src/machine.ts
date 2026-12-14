import type { Schemas } from './apiClient'

/** A machine as the sessions listing has it, as far as the shared logic reads
 *  it. A host that types its API from a spec asserts its type extends this. */
export interface PwCodeMachine {
  id: string
  name: string
  /** `local` for a computer, `workspace` for the reader's own workspace,
   *  `pod` for a session sandbox; anything else is a resource. */
  kind: string
  /** `connected`, or why the machine cannot be reached. */
  status: string
  /** What reaching the machine failed with, in its own words. */
  error?: string | undefined
  /** The version of the pw agent the machine runs. */
  agentVersion?: string | undefined
  owner?: string | undefined
  hostname?: string | undefined
  daemonId?: string | undefined
  storeId?: string | undefined
  /** The daemon stores which of the reader's groups a session is in. */
  sessionGroups?: boolean | undefined
  /** The daemon lists the machine's folders, for choosing where a session starts. */
  directories?: boolean | undefined
  /** The daemon forks a session while a turn runs; an older one refuses. */
  forkMidTurn?: boolean | undefined
  remoteStart?: boolean | undefined
  /** Where a session starts when the machine has no recent directory. */
  home?: string | undefined
  /** The operating system its daemon reported, as Go names it. */
  os?: string | undefined
  /** The pw release its daemon runs. */
  pwVersion?: string | undefined
  /** The pw build its daemon runs, which alone tells canary builds apart. */
  pwBuild?: string | undefined
  /** A newer pw than its daemon runs, and how far installing it got. */
  pwUpdate?: Schemas['PwUpdate'] | undefined
  /** A session's /upgrade installs the newest pw on it. */
  pwUpgrade?: boolean | undefined
  /** Where a session sandbox runs, for kind `pod`. */
  sandbox?: PwCodeSandbox | undefined
}

/** A pw code session's sandbox on a Kubernetes cluster. */
export interface PwCodeSandbox {
  cluster: string
  namespace: string
  size: string
  /** `starting`, `running`, `stopped` or `failed`. */
  state: string
  /** Why it failed to start, or why its first session didn't. */
  error?: string | undefined
  /** The session it started with, once its daemon created it. */
  sessionId?: string | undefined
  /** When a stopped sandbox is deleted, unless it starts again first. */
  deleteAt?: string | undefined
  /** What's in its work directory's folders. */
  sources?: Schemas['AgentSandboxSource'][] | null | undefined
}

/** A computer's daemon connected itself; every other machine is a resource
 *  reached through its pw agent. */
export function isComputer(machine: Pick<PwCodeMachine, 'kind'>): boolean {
  return machine.kind === 'local'
}

/** A session sandbox on one of the organization's Kubernetes clusters, which
 *  the platform starts and stops. */
export function isSandbox(machine: Pick<PwCodeMachine, 'kind'>): boolean {
  return machine.kind === 'pod'
}

/** The reader's own workspace, which is always listed. */
export function isWorkspace(machine: Pick<PwCodeMachine, 'kind'>): boolean {
  return machine.kind === 'workspace'
}

export type TerminalHandoff =
  | { on: 'resource'; command: string; args: string[]; resource: string }
  | { on: 'workspace'; command: string; args: string[] }
  | { on: 'computer'; command: string; host: string }

/** The pw code command that picks a session up. A resource's daemon answers
 *  any terminal signed in to pw; a computer's or a workspace's only one on it. */
export function terminalHandoff(
  machine: PwCodeMachine,
  sessionId: string,
  username: string | undefined
): TerminalHandoff {
  // The terminal runs `code`, the name older pw knows too.
  if (isWorkspace(machine)) {
    const args = ['code', '-r', sessionId]
    return { on: 'workspace', command: `pw piko -r ${sessionId}`, args }
  }
  if (isComputer(machine)) {
    return {
      on: 'computer',
      command: `pw piko -r ${sessionId}`,
      host: machine.hostname || machine.name,
    }
  }
  // A bare name resolves against the caller's own resources.
  const resource =
    machine.owner && machine.owner !== username
      ? `pw://${machine.owner}/${machine.name}`
      : machine.name
  const args = ['code', 'attach', `${resource}/${sessionId}`]
  return {
    on: 'resource',
    command: `pw piko attach ${resource}/${sessionId}`,
    args,
    resource,
  }
}

export function splitMachines<M extends Pick<PwCodeMachine, 'kind'>>(
  machines: readonly M[]
): {
  computers: M[]
  resources: M[]
} {
  return {
    computers: machines.filter(isComputer),
    resources: machines.filter(m => !isComputer(m)),
  }
}

/** The reader's own workspace while it starts, which the web app's ping does
 *  while the app is open. */
export function isStarting(
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return machine?.status === 'starting'
}

export function isConnected(
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return machine?.status === 'connected'
}

/** Requests wait while the daemon reconnects. */
export function isReconnecting(
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return machine?.status === 'reconnecting'
}

/** A machine a request reaches: connected, or reconnecting. */
export function isReachable(
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return isConnected(machine) || isReconnecting(machine)
}

/** Missing from the listing doesn't mean down. */
export function isMachineDown<M extends Pick<PwCodeMachine, 'status'>>(
  machine: M | undefined
): machine is M {
  return !!machine && !isConnected(machine) && !isReconnecting(machine)
}

/** An open feed is the machine answering: the polled listing can lose one a
 *  session still reads from. */
export function machineUnreachable(
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  feedOpen: boolean
): boolean {
  return isMachineDown(machine) && !feedOpen
}

const unreachableCodes = new Set([
  'agents_unreachable',
  'agents_no_daemon',
  'agents_no_agent',
  'agents_sandbox_starting',
  'agents_sandbox_stopped',
  // A computer whose daemon said goodbye or has been gone a while is not found until it is back.
  'agents_machine_not_found',
])

/** A request that failed because pw code on the machine could not be reached. */
export function isUnreachableError(error: unknown): boolean {
  const code = (error as { code?: unknown } | null)?.code
  return typeof code === 'string' && unreachableCodes.has(code)
}

export function machinesById<M extends Pick<PwCodeMachine, 'id'>>(
  machines: readonly M[]
): Map<string, M> {
  return new Map(machines.map(m => [m.id, m]))
}

/** Only a machine whose owner turned on starting from another client lets one
 *  start a session; every other machine only shows what its owner opened. */
export function canStartHere(
  machine: Pick<PwCodeMachine, 'status' | 'remoteStart'>
): boolean {
  return isConnected(machine) && !!machine.remoteStart
}
