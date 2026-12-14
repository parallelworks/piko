import { DateTime } from 'luxon'
import {
  isMachineDown,
  isReachable,
  isReconnecting,
  machinesById,
  type PwCodeMachine,
} from './machine'
import type { PwCodeApprovalRequest, PwCodeSessionStatus } from './types'

/** A session as the sessions listing has it, as far as the shared logic reads
 *  it. A host that types its API from a spec asserts its type extends this. */
export interface PwCodeSession {
  machineId: string
  id: string
  status: PwCodeSessionStatus
  /** The name the reader gave the session. */
  name?: string | undefined
  /** The name the session gave itself. */
  autoName?: string | undefined
  /** The start of its first prompt, once the model has answered it. */
  preview?: string | undefined
  /** The host whose client holds the session, while one does. */
  liveHost?: string | undefined
  archivedAt?: string | undefined
  pinnedAt?: string | undefined
  /** The id of the reader's group the session is in. */
  group?: string | undefined
  /** Links to the pull requests the session opened or was pointed at. */
  pullRequests?: string[] | null | undefined
  createdAt?: string | undefined
  updatedAt?: string | undefined
  turnStartedAt?: string | undefined
  /** The running turn waits for a usage limit to reset. */
  waitingForUsageLimit?: boolean | undefined
  /** When that usage limit resets, once the machine knows. */
  usageLimitResumeAt?: string | undefined
  workspace?: string | undefined
}

/** The approvals a session waits on, as far as their kinds. */
export type PwCodePendingApprovals =
  | readonly Pick<PwCodeApprovalRequest, 'kind'>[]
  | null
  | undefined

/** The tone a session's status shows in; a web host passes it to a status badge. */
export function sessionStatusVariant(
  status: PwCodeSessionStatus
): 'info' | 'warning' | 'muted' {
  switch (status) {
    case 'running':
    case 'live_elsewhere':
      return 'info'
    case 'awaiting_approval':
      return 'warning'
    default:
      return 'muted'
  }
}

export function sessionKey(s: Pick<PwCodeSession, 'machineId' | 'id'>): string {
  return `${s.machineId}/${s.id}`
}

export function isSession(
  s: Pick<PwCodeSession, 'machineId' | 'id'>,
  machine: string | undefined,
  id: string | undefined
): boolean {
  return s.machineId === machine && s.id === id
}

/** Match a resource by daemonId, but never redirect to or from a reconnecting computer. */
export function sharedStoreCopy<
  S extends Pick<PwCodeSession, 'machineId' | 'id'>,
>(
  list:
    | {
        machines?:
          | readonly Pick<
              PwCodeMachine,
              'id' | 'status' | 'daemonId' | 'storeId'
            >[]
          | null
          | undefined
        sessions?: readonly S[] | null | undefined
      }
    | undefined,
  machine: string,
  id: string
): S | undefined {
  const machines = list?.machines ?? []
  const sessions = list?.sessions ?? []
  const here = machines.find(m => m.id === machine || m.daemonId === machine)
  const store = here?.storeId
  if (
    !store ||
    isReconnecting(here) ||
    sessions.some(s => isSession(s, machine, id))
  ) {
    return undefined
  }
  const byId = machinesById(machines)
  return sessions.find(s => {
    const on = byId.get(s.machineId)
    return s.id === id && on?.storeId === store && !isReconnecting(on)
  })
}

// As the platform ranks a store's copies of a session: only the lease holder drives it.
function leaseRank(s: Pick<PwCodeSession, 'status' | 'liveHost'>): number {
  if (s.status === 'live_elsewhere') {
    return 0
  }
  return s.status === 'idle' && !s.liveHost ? 1 : 2
}

/** `sessions` with each session a machine `holds` in a store listed once, by its copy that drives it best, a holder's on a tie, as the platform lists a store's sessions. */
export function withoutStoreCopies<
  S extends Pick<PwCodeSession, 'machineId' | 'id' | 'status' | 'liveHost'>,
>(
  sessions: S[],
  holds: (machineId: string) => boolean,
  storeOf: (machineId: string) => string | undefined
): S[] {
  const key = (s: S) => {
    const store = storeOf(s.machineId)
    return store ? `${store}/${s.id}` : undefined
  }
  const best = new Map<string, S>()
  for (const s of sessions) {
    const k = key(s)
    if (k !== undefined && !best.has(k) && holds(s.machineId)) {
      best.set(k, s)
    }
  }
  if (best.size === 0) {
    return sessions
  }
  for (const s of sessions) {
    const k = key(s)
    const kept = k === undefined ? undefined : best.get(k)
    if (k !== undefined && kept && leaseRank(s) > leaseRank(kept)) {
      best.set(k, s)
    }
  }
  return sessions.filter(s => {
    const k = key(s)
    return k === undefined || (best.get(k) ?? s) === s
  })
}

/** A session held only by its questions wants an answer, not an approval. */
export function waitsOnAnswer(approvals: PwCodePendingApprovals): boolean {
  return !!approvals?.length && approvals.every(a => a.kind === 'ask')
}

/** Machines with nothing on them do not earn a name on every row. */
export function spansMachines(
  sessions: readonly Pick<PwCodeSession, 'machineId'>[]
): boolean {
  return new Set(sessions.map(s => s.machineId)).size > 1
}

export function pathBasename(path: string): string {
  return path.split('/').filter(Boolean).pop() ?? path
}

/** A running row's clock is how long its turn has run, not when its transcript
 *  last changed; a turn the daemon could not date falls back to the latter. */
export function sessionClock(
  s: Pick<PwCodeSession, 'status' | 'turnStartedAt' | 'updatedAt'>,
  compact: (iso: string | undefined) => string
): string {
  return compact(
    s.status === 'running' && s.turnStartedAt ? s.turnStartedAt : s.updatedAt
  )
}

/** The status alone misses a session that is attached but resting between
 *  turns, which the daemon reports as idle. */
export function isActiveSession(
  s: Pick<PwCodeSession, 'status' | 'liveHost'>
): boolean {
  return !!s.liveHost || s.status !== 'idle'
}

/** The daemon lists archived sessions too and leaves hiding them to its clients. */
export function isArchived(s: Pick<PwCodeSession, 'archivedAt'>): boolean {
  return !!s.archivedAt
}

/** The running turn is held until a usage limit resets, and goes on by itself then. */
export function waitsOnUsageLimit(
  s: Pick<PwCodeSession, 'status' | 'waitingForUsageLimit'>
): boolean {
  return s.status === 'running' && !!s.waitingForUsageLimit
}

/** A turn is in flight: there is work to stop, and the session can't leave its worktree. */
export function isMidTurn(s: Pick<PwCodeSession, 'status'>): boolean {
  return s.status === 'running' || s.status === 'awaiting_approval'
}

/** A dropped machine outranks the session state: it reads as the machine's
 *  problem, not the session's. `idle` is what a resting session shows, the
 *  live green for its dot and the muted ink for its text. */
export function sessionVariant<T extends string>(
  status: PwCodeSessionStatus,
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  idle: T
): T | 'error' | ReturnType<typeof sessionStatusVariant> {
  if (isMachineDown(machine)) {
    return 'error'
  }
  return status === 'idle' ? idle : sessionStatusVariant(status)
}

/** An approval on a machine that stopped answering cannot be acted on. */
export function needsYou(
  s: Pick<PwCodeSession, 'status' | 'archivedAt'>,
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return (
    !isArchived(s) && s.status === 'awaiting_approval' && isReachable(machine)
  )
}

export interface RecentDirectory {
  path: string
  name: string
  sessions: number
  updatedAt: string
}

/** The directories the machine's sessions worked in, newest first. */
export function recentDirectories(
  sessions: readonly Pick<
    PwCodeSession,
    'machineId' | 'workspace' | 'updatedAt'
  >[],
  machineId: string | undefined
): RecentDirectory[] {
  if (!machineId) {
    return []
  }
  const byPath = new Map<string, RecentDirectory>()
  for (const s of sessions) {
    if (s.machineId !== machineId || !s.workspace) {
      continue
    }
    const found = byPath.get(s.workspace)
    if (found) {
      found.sessions += 1
      if (millis(s.updatedAt) > millis(found.updatedAt)) {
        found.updatedAt = s.updatedAt ?? ''
      }
      continue
    }
    byPath.set(s.workspace, {
      path: s.workspace,
      name: pathBasename(s.workspace),
      sessions: 1,
      updatedAt: s.updatedAt ?? '',
    })
  }
  return newestFirst([...byPath.values()])
}

// Every listing update sorts and draws the same few hundred times, and a luxon
// parse costs far more than the rest of either.
const parsed = new Map<string, number>()
const PARSED_KEPT = 2000

/** Epoch milliseconds of an ISO time, NaN for one that doesn't parse. */
export function isoMillis(iso: string): number {
  let ms = parsed.get(iso)
  if (ms === undefined) {
    if (parsed.size >= PARSED_KEPT) {
      parsed.clear()
    }
    ms = DateTime.fromISO(iso).toMillis()
    parsed.set(iso, ms)
  }
  return ms
}

/** An unparseable timestamp would make the comparator return NaN, which leaves
 *  the sort order up to the engine. */
function millis(iso: string | undefined): number {
  const ms = isoMillis(iso ?? '')
  return Number.isFinite(ms) ? ms : 0
}

/** Newest `at` first; a tie keeps the order `items` had unless `tie` breaks it. */
function latestFirst<T>(
  items: readonly T[],
  at: (item: T) => string | undefined,
  tie?: (a: T, b: T) => number
): T[] {
  return items
    .map(item => ({ item, ms: millis(at(item)) }))
    .sort((a, b) => b.ms - a.ms || (tie ? tie(a.item, b.item) : 0))
    .map(({ item }) => item)
}

export function newestFirst<T extends { updatedAt?: string | undefined }>(
  items: readonly T[]
): T[] {
  return latestFirst(items, item => item.updatedAt)
}

/** Live sessions update with every message, so ordering them by that would
 *  move a row out from under the reader's pointer; when each began holds still. */
export function newestCreatedFirst<
  T extends Pick<PwCodeSession, 'machineId' | 'id' | 'createdAt'>,
>(items: readonly T[]): T[] {
  return latestFirst(
    items,
    item => item.createdAt,
    (a, b) => sessionKey(a).localeCompare(sessionKey(b))
  )
}

/** An approval blocks the agent and goes first; a running turn is context;
 *  everything else is what the reader last touched, newest first. */
export function triageSessions<
  S extends Pick<
    PwCodeSession,
    'machineId' | 'status' | 'archivedAt' | 'updatedAt'
  >,
>(
  sessions: readonly S[],
  machineById: ReadonlyMap<string, Pick<PwCodeMachine, 'status'>>
): {
  blocked: S[]
  active: S[]
  idle: S[]
} {
  const ordered = newestFirst(sessions.filter(s => !isArchived(s)))
  const blocked = ordered.filter(s => needsYou(s, machineById.get(s.machineId)))
  const rest = ordered.filter(s => !blocked.includes(s))
  return {
    blocked,
    active: rest.filter(s => s.status === 'running'),
    idle: rest.filter(s => s.status !== 'running'),
  }
}
