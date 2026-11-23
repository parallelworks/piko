import {
  type PwCodeMachine,
  type TerminalHandoff,
  terminalHandoff,
} from './machine'
import type { PwCodeTranslator } from './messages'
import { isArchived, isSession, type PwCodeSession } from './session'

/** What picking a session up in a terminal shows: a note until its machine
 *  is listed, then the command to copy and what running it does. */
export type TerminalHandoffPanel =
  | { status: 'loading' | 'missing'; note: string }
  | {
      status: 'ready'
      handoff: TerminalHandoff
      /** What running the command does, and where. */
      body: string
      /** What the copied command is announced as. */
      commandLabel: string
      /** That a resource's session picks up from any terminal signed in to pw. */
      anyTerminal: string | undefined
      /** That picking an archived session up restores it. */
      archived: string | undefined
    }

export function terminalHandoffPanel(
  listing:
    | {
        machines?: readonly PwCodeMachine[] | null | undefined
        sessions?:
          | readonly Pick<PwCodeSession, 'machineId' | 'id' | 'archivedAt'>[]
          | null
          | undefined
      }
    | undefined,
  machine: string,
  sessionId: string,
  username: string | undefined,
  t: PwCodeTranslator<'agents'>
): TerminalHandoffPanel {
  const found = listing?.machines?.find(m => m.id === machine)
  if (!found) {
    return listing
      ? { status: 'missing', note: t('terminal.machineMissing') }
      : { status: 'loading', note: t('terminal.machineLoading') }
  }
  const session = listing?.sessions?.find(s => isSession(s, machine, sessionId))
  const handoff = terminalHandoff(found, sessionId, username)
  return {
    status: 'ready',
    handoff,
    body: handoffBody(handoff, found, t),
    commandLabel: t('terminal.commandLabel'),
    anyTerminal:
      handoff.on === 'resource' ? t('terminal.anyTerminal') : undefined,
    archived:
      session && isArchived(session) ? t('terminal.archived') : undefined,
  }
}

function handoffBody(
  handoff: TerminalHandoff,
  machine: PwCodeMachine,
  t: PwCodeTranslator<'agents'>
): string {
  switch (handoff.on) {
    case 'resource':
      return t('terminal.resourceBody', { machine: machine.name })
    case 'workspace':
      return t('terminal.workspaceBody')
    case 'computer':
      return t('terminal.computerBody', { host: handoff.host })
  }
}

/** A handoff command split before the session it names, which a narrow
 *  panel keeps whole rather than breaking at a hyphen in its id. */
export function handoffCommandParts(command: string): {
  head: string
  session: string
} {
  const at = command.lastIndexOf(' ') + 1
  return { head: command.slice(0, at), session: command.slice(at) }
}
