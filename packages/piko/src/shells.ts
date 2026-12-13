import { sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { useClock } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useMemo } from 'react'
import type { Schemas } from './apiClient'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { turnDuration } from './notices'

type Shell = Schemas['Shell']

/** One background command as the status row lists it. */
export interface PwCodeShellRow {
  id: string
  /** As the model wrote it, made safe to show on one line. */
  command: string
  /** How long it has run. */
  elapsed: string
  stopLabel: string
}

/** What the status row shows of the session's background commands. */
export interface PwCodeBackgroundShells {
  /** How many run, and of what kind, as the terminal counts them. */
  label: string
  rows: PwCodeShellRow[]
}

// The daemon names a Monitor tool's script monitor-N, and every other command bash-N.
function isMonitor(shell: Shell): boolean {
  return shell.id.startsWith('monitor-')
}

/** How many run and how many of those are monitors, as the session's state frames count them. */
export function shellCount(shells: readonly Shell[]): string {
  return `${shells.length}/${shells.filter(isMonitor).length}`
}

function tasksLabel(
  t: PwCodeTranslator<'agents'>,
  shells: readonly Shell[]
): string {
  const monitors = shells.filter(isMonitor).length
  const kind =
    monitors === 0 ? 'shell' : monitors === shells.length ? 'monitor' : 'mixed'
  return t('shells.count', { kind, count: shells.length })
}

/** The session's background commands still running, for the status row; null
 *  while none is. While the list is open, their run times tick each second. */
export function usePwCodeBackgroundShells({
  shells,
  open,
}: {
  shells: readonly Shell[]
  open: boolean
}): PwCodeBackgroundShells | null {
  const t = usePwCodeTranslations('agents')
  const now = useClock(ms => Math.floor(ms / 1000), open && shells.length > 0)
  return useMemo(() => {
    if (shells.length === 0) {
      return null
    }
    return {
      label: tasksLabel(t, shells),
      rows: shells.map(shell => {
        const command = sanitizeLabel(shell.command) || shell.id
        const started = DateTime.fromISO(shell.started).toMillis()
        return {
          id: shell.id,
          command,
          elapsed: turnDuration(t, Math.max(0, now * 1000 - started)),
          stopLabel: t('shells.stop', { command }),
        }
      }),
    }
  }, [shells, now, t])
}

/** What the last turn's line says once the commands still running are noted
 *  on it, as the terminal notes them; null while none is. */
export function useShellsNote(
  shells: readonly Shell[]
): ((line: string) => string) | null {
  const t = usePwCodeTranslations('agents')
  return useMemo(
    () =>
      shells.length === 0
        ? null
        : (line: string) =>
            t('detail.turnEndShells', { line, tasks: tasksLabel(t, shells) }),
    [shells, t]
  )
}
