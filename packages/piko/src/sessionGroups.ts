import { type Dispatch, type SetStateAction, useCallback, useMemo } from 'react'
import { isMachineDown, type PwCodeMachine } from './machine'
import {
  isActiveSession,
  isArchived,
  needsYou,
  newestCreatedFirst,
  type PwCodeSession,
  waitsOnUsageLimit,
} from './session'

/** A group the reader made. Its name is theirs, so the host keeps it with
 *  their preferences; which group a session is in is on the session, kept by
 *  its machine's daemon. */
export interface SessionGroup {
  id: string
  name: string
}

export interface ListedGroup<S = PwCodeSession> {
  group: SessionGroup
  sessions: S[]
  waiting: number
  running: number
}

type Grouped = Pick<
  PwCodeSession,
  | 'machineId'
  | 'id'
  | 'status'
  | 'waitingForUsageLimit'
  | 'liveHost'
  | 'archivedAt'
  | 'group'
  | 'createdAt'
>

type Machines = ReadonlyMap<string, Pick<PwCodeMachine, 'status'>>

export function patchGroup(
  groups: readonly SessionGroup[],
  id: string,
  patch: Partial<Omit<SessionGroup, 'id'>>
): SessionGroup[] {
  return groups.map(g => (g.id === id ? { ...g, ...patch } : g))
}

/** The reader's group a session is in. One naming a group since deleted is in none. */
export function groupOf(
  groups: readonly SessionGroup[],
  session: Pick<PwCodeSession, 'group'>
): SessionGroup | undefined {
  return session.group ? groups.find(g => g.id === session.group) : undefined
}

/** A turn is running on a machine that still answers, and not held by a usage limit. */
export function isWorking(
  session: Pick<PwCodeSession, 'status' | 'waitingForUsageLimit'>,
  machine: Pick<PwCodeMachine, 'status'> | undefined
): boolean {
  return (
    session.status === 'running' &&
    !waitsOnUsageLimit(session) &&
    !isMachineDown(machine)
  )
}

/** Sessions as a group lists them: what waits on the reader, then what is
 *  live, newest begun first, then the rest, with how many wait and how many
 *  are working. */
export function inFlightFirst<S extends Grouped>(
  sessions: readonly S[],
  machineById: Machines
): { sessions: S[]; waiting: number; running: number } {
  const waiting = sessions.filter(s =>
    needsYou(s, machineById.get(s.machineId))
  )
  const rest = sessions.filter(s => !waiting.includes(s))
  const live = newestCreatedFirst(rest.filter(isActiveSession))
  return {
    sessions: [...waiting, ...live, ...rest.filter(s => !isActiveSession(s))],
    waiting: waiting.length,
    running: live.filter(s => isWorking(s, machineById.get(s.machineId)))
      .length,
  }
}

/** Each group's sessions, and the ones in none. Archived sessions stay with
 *  the archive. */
export function listGroups<S extends Grouped>(
  groups: readonly SessionGroup[],
  sessions: readonly S[],
  machineById: Machines
): { listed: ListedGroup<S>[]; ungrouped: S[] } {
  const grouped = (s: S) => (isArchived(s) ? undefined : groupOf(groups, s))
  return {
    listed: groups.map(group => ({
      group,
      ...inFlightFirst(
        sessions.filter(s => grouped(s) === group),
        machineById
      ),
    })),
    ungrouped: sessions.filter(s => !grouped(s)),
  }
}

export interface SessionGroups {
  groups: SessionGroup[]
  create: (name: string) => SessionGroup
  patch: (id: string, change: Partial<Omit<SessionGroup, 'id'>>) => void
  remove: (id: string) => void
}

/** The reader's groups, over state the host keeps for them, as `useState`
 *  returns it. `newId` names a group as it is made. */
export function useSessionGroups(
  [groups, setGroups]: readonly [
    SessionGroup[],
    Dispatch<SetStateAction<SessionGroup[]>>,
  ],
  newId: () => string
): SessionGroups {
  const create = useCallback(
    (name: string): SessionGroup => {
      const group = { id: newId(), name }
      setGroups(current => [...current, group])
      return group
    },
    [setGroups, newId]
  )
  const patch = useCallback(
    (id: string, change: Partial<Omit<SessionGroup, 'id'>>) =>
      setGroups(current => patchGroup(current, id, change)),
    [setGroups]
  )
  const remove = useCallback(
    (id: string) => setGroups(current => current.filter(g => g.id !== id)),
    [setGroups]
  )
  return useMemo(
    () => ({ groups, create, patch, remove }),
    [groups, create, patch, remove]
  )
}
