import { useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { isMachineDown, type PwCodeMachine } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { isArchived, isMidTurn, isSession } from './session'
import type { PwCodeWorktreeRef } from './sessionHeader'
import { useMounted } from './useMounted'
import { machineHint, sessionLabel, sessionStatusText } from './wording'

type Session = Schemas['AgentSession']
type Translate = PwCodeTranslator<'agents'>

export const DELETE_KEYS = ['Backspace', 'Delete'] as const
const ARCHIVE_KEY = 'A'
/** The key that peeks at the row in focus. */
export const PEEK_KEY = 'Space'

/** The session the reader has open, if any. */
export interface OpenSessionRef {
  machine?: string | undefined
  sessionId?: string | undefined
}

/** What a menu entry does, so a host can give it an icon of its own. */
export type SessionMenuAction =
  | 'peek'
  | 'rename'
  | 'restore'
  | 'pin'
  | 'unpin'
  | 'fork'
  | 'leaveWorktree'
  | 'stop'
  | 'archive'
  | 'delete'
  | 'moveToGroup'
  | 'joinGroup'
  | 'moveToNewGroup'
  | 'renameGroup'
  | 'deleteGroup'
  | 'newSession'
  | 'newGroup'
  | 'listSettings'

export interface SessionMenuCommand {
  action: SessionMenuAction
  label: string
  run: () => void
  /** Why it can't be chosen now, for a host that shows it disabled. */
  disabledReason?: string | undefined
  /** The key a focused row takes for it, as `shortcuts` binds it. */
  shortcut?: string | undefined
  destructive?: boolean | undefined
  /** An on/off choice, on while true. */
  checked?: boolean | undefined
}

export interface SessionSubmenu {
  action: SessionMenuAction
  label: string
  disabledReason?: string | undefined
  items: SessionMenuItem[]
}

/** A menu as data, which a host draws with its own components. */
export type SessionMenuItem = SessionMenuCommand | SessionSubmenu | 'divider'

/** A key that acts on a session's row while it has focus. */
export interface SessionRowKey<R> {
  keys: string | readonly string[]
  run: (row: R) => void
}

/** What the host asks the reader before an action. */
export type SessionConfirmation<R> = {
  action: 'delete' | 'archive' | 'leaveWorktree'
  session: Session
  title: string
  description: string
  confirmLabel: string
  destructive: boolean
  /** The row the action takes out of the list, as the host passed it in. */
  removes?: R | undefined
  /** Asked with a key pressed on the row, so the next press may answer it. */
  fromKey?: boolean | undefined
  /** Rejects with the machine's refusal, for the host to show while it still asks. */
  onConfirm: (removeWorktree?: string) => Promise<void>
} & (
  | {
      /** The host offers to remove the session's worktree too, and passes the
       *  root of the one the reader chose to remove to `onConfirm`. */
      offersWorktreeRemoval: true
      /** Names going ahead and removing the worktree too, beside `confirmLabel`. */
      removeWorktreeLabel: string
    }
  | { offersWorktreeRemoval: false; removeWorktreeLabel?: undefined }
)

/** What a prompt for a name says. */
export interface NamePromptWords {
  title: string
  label: string
  placeholder: string
  confirmLabel: string
}

/** A name as typed, without the spaces around it; undefined when nothing else was typed. */
export function nameToSave(name: string): string | undefined {
  return name.trim() || undefined
}

/** The session being renamed while the host's prompt for its name is up. */
export interface SessionRename extends NamePromptWords {
  session: Session | null
  name: string
  setName: (name: string) => void
  /** Saves the trimmed name and closes; a refusal goes to `onRefusal` and leaves it open. */
  confirm: () => Promise<void>
  close: () => void
}

export interface SessionActionsOptions<R> {
  api: Pick<PwCodeApi, 'useSessionMutations' | 'leaveWorktree'>
  machineById: ReadonlyMap<string, PwCodeMachine>
  open: OpenSessionRef
  confirm: (request: SessionConfirmation<R>) => void
  /** A refusal of an action taken without asking, or what was thrown when the request failed. */
  onRefusal: (refusal: unknown) => void
  onWarning: (message: string) => void
  /** Leaves the open session once it is deleted or archived, if this screen still shows it. */
  showStart: () => void
  /** Opens a session, as forking does with the copy if this screen still shows where it was forked. */
  showSession: (session: Pick<Session, 'machineId' | 'id'>) => void
  /** Given while the `rename` panel is open: the session to rename, and what closes the panel. */
  renamePanel?: { session: Session; close: () => void } | undefined
}

export interface SessionActions<R> {
  /** Given its row, a delete or archive names the row it removes, and the
   *  entries show the keys the row takes. Given its worktree, it offers to leave it. */
  menu: (
    session: Session,
    row?: R,
    worktree?: PwCodeWorktreeRef
  ) => SessionMenuItem[]
  /** The keys skip what the menu disables, as choosing a disabled entry does. */
  shortcuts: (session: Session) => SessionRowKey<R>[]
  rename: SessionRename
  requestRename: (session: Session) => void
  requestDelete: (session: Session, row?: R, fromKey?: boolean) => void
  requestArchive: (session: Session, row?: R) => void
  requestLeaveWorktree: (session: Session, worktree: PwCodeWorktreeRef) => void
  restore: (session: Session) => void
  stop: (session: Session) => void
  togglePin: (session: Session) => void
  fork: (session: Session) => void
  /** `group` null takes the session out of its group. */
  moveToGroup: (session: Session, group: string | null) => void
  /** Why the session's machine cannot record a group, if it cannot. */
  groupBlocked: (session: Session) => string | undefined
  /** Why the session cannot be archived, if it cannot. */
  archiveBlocked: (session: Session) => string | undefined
}

function machineBlocked(
  machine: PwCodeMachine | undefined,
  t: Translate
): string | undefined {
  return isMachineDown(machine) ? machineHint(machine, t)?.text : undefined
}

/** The daemon refuses these for a session another host holds. */
function sessionActionBlocked(
  session: Session,
  machine: PwCodeMachine | undefined,
  t: Translate
): string | undefined {
  if (isMachineDown(machine)) {
    return machineBlocked(machine, t)
  }
  if (session.status === 'live_elsewhere') {
    return sessionStatusText(session, t)
  }
  return undefined
}

function forkBlocked(
  session: Session,
  machine: PwCodeMachine | undefined,
  t: Translate
): string | undefined {
  return isMidTurn(session) && !machine?.forkMidTurn
    ? t('sidebar.forkMidTurn')
    : undefined
}

export function menuCommand(
  action: SessionMenuAction,
  label: string,
  run: () => void,
  disabledReason?: string | undefined,
  shortcut?: string | undefined
): SessionMenuCommand {
  return {
    action,
    label,
    run,
    ...(disabledReason ? { disabledReason } : {}),
    ...(shortcut ? { shortcut } : {}),
  }
}

/** A session's actions and the flows behind them: the list is patched as
 *  soon as the daemon agrees, and deleting or archiving the open session
 *  shows the start rather than a transcript that is gone or shut down. */
export function useSessionActions<R = unknown>({
  api,
  machineById,
  open,
  confirm,
  onRefusal,
  onWarning,
  showStart,
  showSession,
  renamePanel,
}: SessionActionsOptions<R>): SessionActions<R> {
  const t = usePwCodeTranslations('agents')
  const {
    archiveSession,
    deleteSession,
    forkSession,
    groupSession,
    pinSession,
    renameSession,
    restoreSession,
    stopSession,
  } = api.useSessionMutations()
  // An answer can come after the reader has opened another session or left,
  // and showing the start or the copy then would take them away from it.
  const inView = useRef(open)
  inView.current = open
  const mounted = useMounted()
  const [toRename, setToRename] = useState<Session | null>(null)
  const [typedName, setTypedName] = useState<string>()
  const renaming = toRename ?? renamePanel?.session ?? null
  const name = typedName ?? (renaming?.name || renaming?.autoName || '')
  const closeRename = () => {
    setToRename(null)
    setTypedName(undefined)
    renamePanel?.close()
  }
  const confirmRename = async () => {
    const saved = nameToSave(name)
    if (renaming === null || !saved) {
      return
    }
    const refusal = await renameSession(renaming, saved).catch(
      (thrown: unknown) => thrown
    )
    if (refusal) {
      onRefusal(refusal)
      return
    }
    closeRename()
  }
  const isOpen = (s: Session) =>
    isSession(s, inView.current.machine, inView.current.sessionId)
  const report = (refusal: unknown) => {
    if (refusal) {
      onRefusal(refusal)
    }
  }
  // Rejected too: a request that never reached the server is not a refusal.
  const settle = (action: Promise<unknown>) => void action.then(report, report)

  const requestRename = (s: Session) => {
    setTypedName(undefined)
    setToRename(s)
  }
  const requestDelete = (s: Session, row?: R, fromKey = false) =>
    confirm({
      action: 'delete',
      session: s,
      title: t('sidebar.deleteTitle'),
      description: t('sidebar.deleteBody', {
        name: sessionLabel(s, t),
        machine: machineById.get(s.machineId)?.name ?? '',
      }),
      confirmLabel: t('sidebar.deleteAction'),
      destructive: true,
      offersWorktreeRemoval: true,
      removeWorktreeLabel: t('sidebar.deleteAndRemoveWorktree'),
      removes: row,
      fromKey,
      onConfirm: async removeWorktree => {
        const refusal = await deleteSession(s, removeWorktree)
        if (refusal) {
          throw refusal
        }
        if (mounted.current && isOpen(s)) {
          showStart()
        }
      },
    })
  const requestArchive = (s: Session, row?: R) =>
    confirm({
      action: 'archive',
      session: s,
      title: t('sidebar.archiveTitle', { name: sessionLabel(s, t) }),
      description: t('sidebar.archiveBody'),
      confirmLabel: t('sidebar.archive'),
      destructive: false,
      offersWorktreeRemoval: false,
      removes: row,
      onConfirm: async () => {
        const refusal = await archiveSession(s)
        if (refusal) {
          throw refusal
        }
        if (mounted.current && isOpen(s)) {
          showStart()
        }
      },
    })
  const requestLeaveWorktree = (s: Session, worktree: PwCodeWorktreeRef) =>
    confirm({
      action: 'leaveWorktree',
      session: s,
      title: t('sidebar.leaveWorktreeTitle'),
      description: t('sidebar.leaveWorktreeBody', { workspace: s.workspace }),
      confirmLabel: t('sidebar.leaveWorktree'),
      destructive: false,
      offersWorktreeRemoval: true,
      removeWorktreeLabel: t('sidebar.leaveAndRemoveWorktree'),
      onConfirm: async removeWorktree => {
        const { left, refusal } = await api.leaveWorktree(s, removeWorktree)
        if (refusal) {
          throw refusal
        }
        worktree.refresh()
        if (left?.outcome === 'remove_failed') {
          onWarning(t('sidebar.leaveWorktreeKept'))
        }
      },
    })
  const restore = (s: Session) => settle(restoreSession(s))
  const stop = (s: Session) => settle(stopSession(s))
  const togglePin = (s: Session) => settle(pinSession(s, !s.pinnedAt))
  const moveToGroup = (s: Session, group: string | null) =>
    settle(groupSession(s, group))
  const fork = (s: Session) => {
    const from = inView.current
    settle(
      forkSession(s).then(({ forked, refusal }) => {
        const stayed =
          inView.current.machine === from.machine &&
          inView.current.sessionId === from.sessionId
        if (forked && mounted.current && stayed) {
          showSession(forked)
        }
        return refusal
      })
    )
  }

  const menu = (
    session: Session,
    row?: R,
    worktree?: PwCodeWorktreeRef
  ): SessionMenuItem[] => {
    const machine = machineById.get(session.machineId)
    const disabledReason = sessionActionBlocked(session, machine, t)
    const machineDown = machineBlocked(machine, t)
    const rowKey = (key: string) => (row === undefined ? undefined : key)
    const rename = menuCommand(
      'rename',
      t('sidebar.renameAction'),
      () => requestRename(session),
      disabledReason
    )
    const remove: SessionMenuCommand = {
      ...menuCommand(
        'delete',
        t('sidebar.deleteAction'),
        () => requestDelete(session, row),
        disabledReason,
        rowKey(DELETE_KEYS[0])
      ),
      destructive: true,
    }
    if (isArchived(session)) {
      return [
        menuCommand(
          'restore',
          t('sidebar.restore'),
          () => restore(session),
          machineDown
        ),
        rename,
        'divider',
        remove,
      ]
    }
    const midTurn = isMidTurn(session)
      ? t('sidebar.leaveWorktreeMidTurn')
      : undefined
    return [
      rename,
      menuCommand(
        session.pinnedAt ? 'unpin' : 'pin',
        session.pinnedAt ? t('sidebar.unpin') : t('sidebar.pin'),
        () => togglePin(session),
        machineDown
      ),
      menuCommand(
        'fork',
        t('sidebar.fork'),
        () => fork(session),
        disabledReason ?? forkBlocked(session, machine, t)
      ),
      ...(worktree
        ? [
            menuCommand(
              'leaveWorktree',
              t('sidebar.leaveWorktree'),
              () => requestLeaveWorktree(session, worktree),
              disabledReason ?? midTurn
            ),
          ]
        : []),
      ...(isMidTurn(session)
        ? [
            menuCommand(
              'stop',
              t('sidebar.stop'),
              () => stop(session),
              machineDown
            ),
          ]
        : []),
      menuCommand(
        'archive',
        t('sidebar.archive'),
        () => requestArchive(session, row),
        disabledReason,
        rowKey(ARCHIVE_KEY)
      ),
      'divider',
      remove,
    ]
  }

  const shortcuts = (session: Session): SessionRowKey<R>[] => {
    if (sessionActionBlocked(session, machineById.get(session.machineId), t)) {
      return []
    }
    return [
      { keys: DELETE_KEYS, run: row => requestDelete(session, row, true) },
      ...(isArchived(session)
        ? []
        : [
            {
              keys: ARCHIVE_KEY,
              run: (row: R) => requestArchive(session, row),
            },
          ]),
    ]
  }

  return {
    menu,
    shortcuts,
    rename: {
      session: renaming,
      name,
      setName: setTypedName,
      confirm: confirmRename,
      close: closeRename,
      title: t('sidebar.renameTitle'),
      label: t('sidebar.renameLabel'),
      placeholder: t('sidebar.renamePlaceholder'),
      confirmLabel: t('sidebar.renameAction'),
    },
    requestRename,
    requestDelete,
    requestArchive,
    requestLeaveWorktree,
    restore,
    stop,
    togglePin,
    fork,
    moveToGroup,
    groupBlocked: session => {
      const machine = machineById.get(session.machineId)
      return (
        machineBlocked(machine, t) ??
        (machine?.sessionGroups
          ? undefined
          : t('sidebar.groupsNeedUpdate', { machine: machine?.name ?? '' }))
      )
    },
    archiveBlocked: session =>
      sessionActionBlocked(session, machineById.get(session.machineId), t),
  }
}
