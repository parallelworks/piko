import { useEffect, useMemo, useRef } from 'react'
import type { PwCodeApiError, Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import {
  isConnected,
  isMachineDown,
  isReachable,
  isReconnecting,
  type PwCodeMachine,
} from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { pastedPullRequestLabel, pullRequestLabel } from './pullRequest'
import {
  isActiveSession,
  isArchived,
  isSession,
  needsYou,
  newestCreatedFirst,
  newestFirst,
  type PwCodeSession,
  sessionKey,
  sessionVariant,
  spansMachines,
  waitsOnUsageLimit,
  withoutStoreCopies,
} from './session'
import {
  DELETE_KEYS,
  type NamePromptWords,
  nameToSave,
  type OpenSessionRef,
  PEEK_KEY,
  type SessionActions,
  type SessionMenuCommand,
  type SessionMenuItem,
  type SessionRowKey,
  type SessionSubmenu,
  menuCommand,
} from './sessionActions'
import {
  groupOf,
  inFlightFirst,
  isWorking,
  listGroups,
  type SessionGroup,
  type SessionGroups,
} from './sessionGroups'
import { sessionLabel, sessionStateText } from './wording'

type Session = Schemas['AgentSession']
type Translate = PwCodeTranslator<'agents'>
type Machines = ReadonlyMap<string, Pick<PwCodeMachine, 'status'>>
type Listed = Pick<
  PwCodeSession,
  | 'machineId'
  | 'id'
  | 'status'
  | 'waitingForUsageLimit'
  | 'liveHost'
  | 'archivedAt'
  | 'pinnedAt'
  | 'group'
  | 'createdAt'
  | 'updatedAt'
>

/** Where a session dropped on a section goes: with the pinned ones, into one
 *  of the reader's groups or out of any, or into the archive. */
export type SessionDropTarget =
  { pinned: true } | { groupId: string | null } | { archived: true }

const PINNED: SessionDropTarget = { pinned: true }
const UNGROUPED: SessionDropTarget = { groupId: null }
const ARCHIVED: SessionDropTarget = { archived: true }

export type SessionSectionKind =
  'pinned' | 'group' | 'needsYou' | 'active' | 'inactive' | 'archived'

export interface SessionSection<S> {
  /** The same on every visit, so a host can keep which sections are folded by it. */
  key: string
  kind: SessionSectionKind
  label: string
  sessions: S[]
  target: SessionDropTarget
  /** How many of its sessions wait on the reader and how many are working,
   *  for the pinned ones and the reader's groups, whose headings count them. */
  rollup?: { waiting: number; running: number }
  group?: SessionGroup
  /** Set on the sessions that wait on the reader, whose heading draws the eye. */
  tone?: 'attention' | undefined
}

export const groupSectionKey = (id: string) => `group:${id}`

function archiveSection<S>(sessions: S[], t: Translate): SessionSection<S> {
  return {
    key: 'archived',
    kind: 'archived',
    label: t('sidebar.groupArchived'),
    sessions,
    target: ARCHIVED,
  }
}

/** A reader scanning for what needs them, then what is live, should not have
 *  to read every mark. */
function statusSections<S extends Listed>(
  sessions: S[],
  waiting: S[],
  t: Translate
): SessionSection<S>[] {
  const needsYou = new Set(waiting)
  const rest = sessions.filter(s => !needsYou.has(s) && !isArchived(s))
  const sections: SessionSection<S>[] = [
    {
      key: 'needsYou',
      kind: 'needsYou',
      label: t('sidebar.groupNeedsYou'),
      sessions: waiting,
      target: UNGROUPED,
      tone: 'attention',
    },
    {
      key: 'active',
      kind: 'active',
      label: t('sidebar.groupActive'),
      sessions: newestCreatedFirst(rest.filter(isActiveSession)),
      target: UNGROUPED,
    },
    {
      key: 'inactive',
      kind: 'inactive',
      label: t('sidebar.groupInactive'),
      sessions: rest.filter(s => !isActiveSession(s)),
      target: UNGROUPED,
    },
    archiveSection(sessions.filter(isArchived), t),
  ]
  return sections.filter(g => g.sessions.length > 0)
}

/** The sections a list of sessions reads in: the pinned ones, each of the
 *  reader's groups, then the rest by whether they need the reader, are live,
 *  are at rest or are archived. A pinned session is listed with the pinned
 *  ones alone; it keeps its group and goes back to it once it is unpinned. */
export function sessionSections<S extends Listed>(
  sessions: S[],
  groups: readonly SessionGroup[],
  machineById: Machines,
  t: Translate
): SessionSection<S>[] {
  const visible = newestFirst(sessions)
  const waiting = sessions.filter(s =>
    needsYou(s, machineById.get(s.machineId))
  )
  const isPinned = (s: S) => !!s.pinnedAt && !isArchived(s)
  const pinned = inFlightFirst(visible.filter(isPinned), machineById)
  const { listed, ungrouped } = listGroups(
    groups,
    visible.filter(s => !isPinned(s)),
    machineById
  )
  return [
    ...(pinned.sessions.length > 0
      ? [
          {
            key: 'pinned',
            kind: 'pinned' as const,
            label: t('sidebar.pinned'),
            sessions: pinned.sessions,
            target: PINNED,
            rollup: { waiting: pinned.waiting, running: pinned.running },
          },
        ]
      : []),
    // With no session to list, empty groups would stand in for saying so, or
    // for why the listing failed.
    ...(visible.length > 0 ? listed : []).map(l => ({
      key: groupSectionKey(l.group.id),
      kind: 'group' as const,
      label: l.group.name,
      sessions: l.sessions,
      target: { groupId: l.group.id },
      rollup: { waiting: l.waiting, running: l.running },
      group: l.group,
    })),
    ...statusSections(
      ungrouped,
      waiting.filter(s => ungrouped.includes(s)),
      t
    ),
  ]
}

/** The archive is listed only while it holds a session, so a dragged one
 *  would otherwise have nowhere to be dropped until the first is archived. */
export function withArchiveSection<S>(
  sections: SessionSection<S>[],
  t: Translate
): SessionSection<S>[] {
  return sections.some(s => s.kind === 'archived')
    ? sections
    : [...sections, archiveSection([], t)]
}

export function isUngroupedTarget(target: SessionDropTarget): boolean {
  return 'groupId' in target && target.groupId === null
}

/** The sessions a search lists: archived ones stay out until a search reaches for them. */
export function searchedSessions<S extends Pick<PwCodeSession, 'archivedAt'>>(
  sessions: readonly S[],
  search: string
): S[] {
  const current = sessions.filter(s => !isArchived(s))
  return search ? [...current, ...sessions.filter(isArchived)] : current
}

/** What a search finds a session by: `value` its label, machine, directory,
 *  id and pull requests, and `keywords` the name it was given or gave itself. */
export function sessionSearchText(
  session: Pick<
    PwCodeSession,
    | 'machineId'
    | 'id'
    | 'name'
    | 'autoName'
    | 'preview'
    | 'workspace'
    | 'pullRequests'
  >,
  machine: Pick<PwCodeMachine, 'name'> | undefined,
  t: Translate
): { value: string; keywords: string[] } {
  const pullRequests = (session.pullRequests ?? []).flatMap(
    url => pullRequestLabel(url) ?? []
  )
  return {
    value: `${sessionLabel(session, t)} ${machine?.name ?? ''} ${session.workspace ?? ''} ${session.id} ${pullRequests.join(' ')}`,
    keywords: [session.name || session.autoName || session.preview || ''],
  }
}

/** Ranks a fuzzy match of `search` in `value` and its `keywords` from 0 to 1,
 *  on command-score's scale, as cmdk's `defaultFilter` and the
 *  `command-score` package do. */
export type PwCodeSearchScorer = (
  value: string,
  search: string,
  keywords: string[]
) => number

// command-score multiplies by 0.17 for every character skipped inside a word,
// so any scattered subsequence still scores above zero: "token" matches
// "Storage-Workspace Mounts". This keeps matches with at most one skipped
// character.
const MIN_SCORE = 0.1

/** How well `search` finds a session by its `sessionSearchText`, 0 for not at
 *  all: a pasted pull request link finds the sessions with that one, a number
 *  only text holding it as typed, and `score` ranks the rest. */
export function sessionSearchScore(
  { value, keywords }: { value: string; keywords: string[] },
  search: string,
  score: PwCodeSearchScorer
): number {
  const text = [value, ...keywords].join(' ')
  // A link names one pull request: a link to #2344 must not find #23444.
  const pr = pastedPullRequestLabel(search)?.toLowerCase()
  if (pr && text.toLowerCase().split(/\s+/).includes(pr)) {
    return 1
  }
  // Fuzzy matching would piece 23444 together from #23445 and a later 4.
  if (search.match(/\d+/g)?.some(number => !text.includes(number))) {
    return 0
  }
  const fuzzy = score(value, search, keywords)
  return fuzzy < MIN_SCORE ? 0 : fuzzy
}

/** The state a search result shows: that it is archived, or what a live one
 *  is doing. One at rest shows none. */
export function sessionSearchStatus(
  session: Parameters<typeof sessionStateText>[0] &
    Pick<PwCodeSession, 'archivedAt'>,
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  t: Translate
): { kind: 'archived' | 'active'; text: string } | undefined {
  if (isArchived(session)) {
    return { kind: 'archived', text: t('sidebar.groupArchived') }
  }
  return isActiveSession(session)
    ? { kind: 'active', text: sessionStateText(session, machine, t) }
    : undefined
}

/** What a session's mark on a collapsed list is called: its label, its
 *  machine and its state. */
export function sessionRailLabel(
  session: Parameters<typeof sessionLabel>[0] &
    Parameters<typeof sessionStateText>[0],
  machine: Pick<PwCodeMachine, 'name' | 'status'> | undefined,
  t: Translate,
  resumeClock?: (at: string) => string
): string {
  return [
    sessionLabel(session, t),
    machine?.name,
    sessionStateText(session, machine, t, resumeClock),
  ]
    .filter(Boolean)
    .join(' · ')
}

/** A second line costs a row its height, so the state takes one only when the
 *  mark cannot express it: not "idle" or "running", but "waiting on you", a
 *  usage limit and when it resets, and a dead machine. */
export function sessionRowState(
  session: Parameters<typeof sessionStateText>[0],
  machine: Pick<PwCodeMachine, 'status'> | undefined,
  t: Translate,
  resumeClock?: (at: string) => string
): {
  stateText: string
  /** The tone the state's words read in. */
  tone: ReturnType<typeof sessionVariant<'muted'>>
  showSecondLine: boolean
  live: boolean
} {
  const degraded = isMachineDown(machine)
  const held = waitsOnUsageLimit(session)
  return {
    stateText: sessionStateText(session, machine, t, resumeClock),
    tone:
      held && !degraded
        ? 'warning'
        : sessionVariant(session.status, machine, 'muted'),
    showSecondLine:
      degraded ||
      held ||
      (session.status !== 'idle' && session.status !== 'running'),
    live: isActiveSession(session) && !degraded,
  }
}

/** A pinned session is under the pinned ones' heading, which says so; only an
 *  archived one, listed with the archive, needs the mark. */
export function showsPinMark(
  session: Pick<PwCodeSession, 'pinnedAt' | 'archivedAt'>
): boolean {
  return !!session.pinnedAt && isArchived(session)
}

/** A session at work shows a turning mark, which tells it from one resting
 *  between turns by its shape and so holds with reduced motion. One held by a
 *  usage limit is still, and keeps a dot's tone for a host that draws only
 *  dots. Any other shows a dot in its state's tone, pulsing while it waits on
 *  the reader. */
export function sessionMark(
  session: Pick<PwCodeSession, 'status' | 'waitingForUsageLimit'>,
  machine: Pick<PwCodeMachine, 'status'> | undefined
):
  | { working: true }
  | {
      working: false
      usageLimit?: boolean
      tone: ReturnType<typeof sessionVariant<'success'>>
      pulse: boolean
    } {
  if (isWorking(session, machine)) {
    return { working: true }
  }
  if (waitsOnUsageLimit(session) && !isMachineDown(machine)) {
    return { working: false, usageLimit: true, tone: 'warning', pulse: false }
  }
  return {
    working: false,
    tone: sessionVariant(session.status, machine, 'success'),
    pulse: session.status === 'awaiting_approval',
  }
}

/** The server stores nothing, so a dropped machine contributes no sessions to
 *  the next poll; without this its sessions vanish instead of explaining themselves. */
export function useRetainedSessions<
  S extends Pick<PwCodeSession, 'machineId' | 'id' | 'status' | 'liveHost'>,
>(
  machines: readonly Pick<PwCodeMachine, 'id' | 'status' | 'storeId'>[],
  sessions: S[]
): S[] {
  const lastSeen = useRef<
    Map<string, { rows: S[]; store: string | undefined }>
  >(new Map())
  // Recorded after the render, not during it: a render React throws away must
  // not be what a later poll remembers.
  useEffect(() => {
    const byMachine = new Map<string, S[]>()
    for (const s of sessions) {
      const found = byMachine.get(s.machineId)
      if (found) {
        found.push(s)
      } else {
        byMachine.set(s.machineId, [s])
      }
    }
    const known = new Set(machines.map(m => m.id))
    for (const id of [...lastSeen.current.keys()]) {
      if (!known.has(id)) {
        lastSeen.current.delete(id)
      }
    }
    for (const machine of machines) {
      if (isConnected(machine)) {
        lastSeen.current.set(machine.id, {
          rows: byMachine.get(machine.id) ?? [],
          store: machine.storeId,
        })
      }
    }
  }, [machines, sessions])
  return useMemo(() => {
    const listed = new Set(sessions.map(s => s.machineId))
    const retained: S[] = []
    const stores = new Map(machines.map(m => [m.id, m.storeId]))
    // A reconnecting computer or a sandbox that isn't running can still list sessions.
    for (const machine of machines) {
      const seen = lastSeen.current.get(machine.id)
      if (!seen || isConnected(machine) || listed.has(machine.id)) {
        continue
      }
      retained.push(...seen.rows)
      stores.set(machine.id, seen.store)
    }
    if (retained.length === 0) {
      return sessions
    }
    const reconnecting = new Set(machines.filter(isReconnecting).map(m => m.id))
    return withoutStoreCopies(
      [...sessions, ...retained],
      id => reconnecting.has(id),
      id => stores.get(id)
    )
  }, [machines, sessions])
}

function foldedKeys(stored: unknown): string[] {
  return Array.isArray(stored) ? stored : []
}

export interface SessionListOptions<R> {
  api: Pick<PwCodeApi, 'useSessions'>
  machineById: ReadonlyMap<string, PwCodeMachine>
  groups: SessionGroups
  /** The keys of the folded sections as the host keeps them, which may hold
   *  anything an older copy stored, and how it keeps new ones. A change is an
   *  update from the kept keys, so a store that has not loaded them yet can
   *  apply it to them rather than to its fallback. */
  folded: readonly [unknown, (update: (previous: unknown) => string[]) => void]
  open: OpenSessionRef
  actions: Pick<
    SessionActions<R>,
    | 'menu'
    | 'shortcuts'
    | 'togglePin'
    | 'moveToGroup'
    | 'groupBlocked'
    | 'archiveBlocked'
    | 'requestArchive'
  >
  newSession: () => void
  /** Asks the reader to name a group: one just made, or one to rename. */
  promptGroupName: (group: SessionGroup) => void
  /** Asks the reader before a group goes; confirming calls `deleteGroup`.
   *  `fromKey` when a key pressed on its heading asked, so the next press may answer it. */
  confirmGroupDelete: (group: SessionGroup, fromKey?: boolean) => void
  /** Says why a dropped session stays where it was. */
  onBlocked: (reason: string) => void
  /** Opens the settings for what the list shows, for a host that has them. */
  openSettings?: (() => void) | undefined
  /** Peeks at a session from its row, as `useSessionPeek`'s `toggle` does,
   *  for a host that shows one. The row's menu and keys then offer it. */
  peek?: ((session: Session, row: R) => void) | undefined
}

export interface SessionGroupKey {
  keys: string | readonly string[]
  run: () => void
}

/** What asking before a group goes says. */
export interface GroupDeleteWords {
  title: string
  description: (group: SessionGroup) => string
  confirmLabel: string
}

export interface SessionList<R> {
  data: Schemas['AgentSessionsResponse'] | undefined
  error: PwCodeApiError | undefined
  /** The first listing has not answered yet. */
  loading: boolean
  /** Why no listing came, the error to show in the list's place. A poll that
   *  fails after one did keeps the last listing and says nothing. */
  loadError: PwCodeApiError | undefined
  /** The listing, with what a machine that stopped answering listed last. */
  sessions: Session[]
  sections: SessionSection<Session>[]
  /** There is something to search for, or soon may be. */
  searchable: boolean
  /** The sessions span machines, so each one's names its machine. */
  multiMachine: boolean
  openSession: Session | undefined
  /** What a collapsed list shows: what is live, and the open session so it
   *  keeps a place while it is idle. */
  rail: Session[]
  folded: string[]
  toggleFold: (key: string) => void
  /** Folded over the open session, which would otherwise have no mark. */
  holdsOpen: (
    section: Pick<SessionSection<Session>, 'key' | 'sessions'>
  ) => boolean
  /** An archived session stays with the archive, so its row is not dragged. */
  canDrag: (session: Session) => boolean
  /** `key` is the dropped session's `sessionKey`. One `canDrag` refuses stays where it was. */
  dropSession: (key: string, target: SessionDropTarget) => void
  /** Made first and named second: what joins it is in it either way. */
  newGroup: () => SessionGroup
  /** Saves the name without the spaces around it. A blank one is not saved,
   *  and false says so, for a prompt to stay open. */
  renameGroup: (group: SessionGroup, name: string) => boolean
  /** What the prompt `promptGroupName` asks for says. */
  groupNameWords: NamePromptWords
  /** What the question `confirmGroupDelete` asks says. */
  groupDeleteWords: GroupDeleteWords
  /** Its sessions stay in the list, in no group. */
  deleteGroup: (group: SessionGroup) => void
  /** The session's actions, with a choice of the reader's groups. */
  menu: (session: Session, row?: R) => SessionMenuItem[]
  groupMenu: (group: SessionGroup) => SessionMenuItem[]
  /** The keys a group's heading takes while it has focus, as its menu shows them. */
  groupShortcuts: (group: SessionGroup) => SessionGroupKey[]
  /** For the list's empty space. */
  listMenu: SessionMenuItem[]
  shortcuts: (session: Session) => SessionRowKey<R>[]
}

/** The sessions as a list shows them, in sections, with what the reader can
 *  do to a row, a group or the list. */
export function useSessionList<R = unknown>({
  api,
  machineById,
  groups,
  folded: [storedFolded, setFolded],
  open,
  actions,
  newSession,
  promptGroupName,
  confirmGroupDelete,
  onBlocked,
  openSettings,
  peek,
}: SessionListOptions<R>): SessionList<R> {
  const t = usePwCodeTranslations('agents')
  const { data, error, isLoading } = api.useSessions()
  const listed = useMemo(() => data?.machines ?? [], [data])
  const rawSessions = useMemo(() => data?.sessions ?? [], [data])
  // By the poll alone: a machine it lost sent no rows, even one a feed still reaches.
  const sessions = useRetainedSessions(listed, rawSessions)
  const folded = foldedKeys(storedFolded)
  const sections = sessionSections(sessions, groups.groups, machineById, t)
  const listedSessions = sections.flatMap(s => s.sessions)
  const openSession = listedSessions.find(s =>
    isSession(s, open.machine, open.sessionId)
  )
  const loading = isLoading && !data

  const newGroup = () => {
    const group = groups.create(t('sidebar.newGroupName'))
    promptGroupName(group)
    return group
  }
  const deleteGroup = (group: SessionGroup) => {
    groups.remove(group.id)
    const key = groupSectionKey(group.id)
    // The list keeps a folded group's key for its return, and this one has none.
    if (folded.includes(key)) {
      setFolded(previous => foldedKeys(previous).filter(k => k !== key))
    }
    // A session left naming the group is in none, so one that cannot be
    // reached now needs nothing later.
    for (const s of sessions) {
      if (s.group === group.id && !actions.groupBlocked(s)) {
        actions.moveToGroup(s, null)
      }
    }
  }
  const dropOnArchive = (session: Session) => {
    const blocked = actions.archiveBlocked(session)
    if (blocked) {
      onBlocked(blocked)
      return
    }
    actions.requestArchive(session)
  }
  const canDrag = (session: Session) => !isArchived(session)
  const dropSession = (key: string, target: SessionDropTarget) => {
    const session = sessions.find(s => sessionKey(s) === key)
    if (!session || !canDrag(session)) {
      return
    }
    if ('archived' in target) {
      dropOnArchive(session)
      return
    }
    const pin = 'pinned' in target
    if (pin !== !!session.pinnedAt) {
      actions.togglePin(session)
    }
    // A row let go where it was picked up is a drop too, and saves nothing.
    if (
      !pin &&
      (groupOf(groups.groups, session)?.id ?? null) !== target.groupId
    ) {
      const blocked = actions.groupBlocked(session)
      if (blocked) {
        onBlocked(blocked)
        return
      }
      actions.moveToGroup(session, target.groupId)
    }
  }
  const menu = (session: Session, row?: R): SessionMenuItem[] => {
    const items = [
      ...(peek && row !== undefined && session !== openSession
        ? [
            menuCommand(
              'peek',
              t('peek.action'),
              () => peek(session, row),
              undefined,
              PEEK_KEY
            ),
          ]
        : []),
      ...actions.menu(session, row),
    ]
    if (isArchived(session)) {
      return items
    }
    const current = groupOf(groups.groups, session)
    const blocked = actions.groupBlocked(session)
    const choices: SessionMenuItem[] = [
      ...groups.groups.map(
        (g): SessionMenuCommand => ({
          action: 'joinGroup',
          label: g.name,
          checked: g === current,
          run: () => actions.moveToGroup(session, g === current ? null : g.id),
        })
      ),
      ...(groups.groups.length > 0 ? ['divider' as const] : []),
      menuCommand('moveToNewGroup', t('sidebar.newGroup'), () =>
        actions.moveToGroup(session, newGroup().id)
      ),
    ]
    const move: SessionSubmenu = {
      action: 'moveToGroup',
      label: t('sidebar.moveToGroup'),
      ...(blocked ? { disabledReason: blocked } : {}),
      items: choices,
    }
    const at = items.lastIndexOf('divider')
    return at < 0
      ? [...items, move]
      : [...items.slice(0, at), move, ...items.slice(at)]
  }

  return {
    data,
    error,
    loading,
    loadError: data ? undefined : error,
    sessions,
    sections,
    // Nothing to find on a first run, but the field holds its place while
    // the list loads so it doesn't push the rows down when they arrive.
    searchable: loading || sections.length > 0,
    multiMachine: spansMachines(sessions),
    openSession,
    rail: listedSessions.filter(
      s =>
        (isActiveSession(s) && isReachable(machineById.get(s.machineId))) ||
        s === openSession
    ),
    folded,
    toggleFold: key =>
      setFolded(previous => {
        const keys = foldedKeys(previous)
        return keys.includes(key) ? keys.filter(k => k !== key) : [...keys, key]
      }),
    holdsOpen: section =>
      folded.includes(section.key) &&
      !!openSession &&
      section.sessions.includes(openSession),
    canDrag,
    dropSession,
    newGroup,
    renameGroup: (group, name) => {
      const saved = nameToSave(name)
      if (saved) {
        groups.patch(group.id, { name: saved })
      }
      return !!saved
    },
    groupNameWords: {
      title: t('sidebar.renameGroupTitle'),
      label: t('sidebar.groupNameLabel'),
      placeholder: t('sidebar.groupNamePlaceholder'),
      confirmLabel: t('sidebar.renameAction'),
    },
    groupDeleteWords: {
      title: t('sidebar.deleteGroupTitle'),
      description: group => t('sidebar.deleteGroupBody', { name: group.name }),
      confirmLabel: t('sidebar.deleteAction'),
    },
    deleteGroup,
    menu,
    groupMenu: group => [
      menuCommand('renameGroup', t('sidebar.renameGroup'), () =>
        promptGroupName(group)
      ),
      'divider',
      {
        ...menuCommand(
          'deleteGroup',
          t('sidebar.deleteGroup'),
          () => confirmGroupDelete(group),
          undefined,
          DELETE_KEYS[0]
        ),
        destructive: true,
      },
    ],
    groupShortcuts: group => [
      { keys: DELETE_KEYS, run: () => confirmGroupDelete(group, true) },
    ],
    listMenu: [
      menuCommand('newSession', t('sidebar.newSession'), newSession),
      // With no session listed its groups are not either, so one made then
      // would not show.
      ...(sessions.length > 0
        ? [
            menuCommand('newGroup', t('sidebar.newGroup'), () => {
              newGroup()
            }),
          ]
        : []),
      ...(openSettings
        ? [
            'divider' as const,
            menuCommand(
              'listSettings',
              t('sidebar.listSettings'),
              openSettings
            ),
          ]
        : []),
    ],
    shortcuts: session => [
      ...(peek && session !== openSession
        ? [{ keys: PEEK_KEY, run: (row: R) => peek(session, row) }]
        : []),
      ...actions.shortcuts(session),
      { keys: 'C', run: newSession },
    ],
  }
}
