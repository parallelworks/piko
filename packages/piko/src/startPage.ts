import { useEffect, useRef } from 'react'
import { type PwCodeHandoffChat, chatHandoffPrompt } from './chatHandoff'
import { isComputer } from './machine'
import type { PwCodeTranslator } from './messages'
import type { PwCodeSession } from './session'
import type { PwCodeStartLocation, PwCodeStartMachine } from './startSession'
import type { PwCodeApprovalRequest } from './types'
import { machineHint } from './wording'

type Translate = PwCodeTranslator<'agents'>

/** As many sessions as a new chat offers starters, so the page fits. */
export const START_SHORTLIST = 4

/** The sessions a start page offers to pick back up: the live ones, then the
 *  idle ones, each newest first as `triageSessions` orders them. */
export function startShortlist<S>(
  triage: { active: readonly S[]; idle: readonly S[] },
  size = START_SHORTLIST
): S[] {
  return [...triage.active, ...triage.idle].slice(0, size)
}

/** When a session began waiting on the reader: its first pending question,
 *  else its last change. */
export function waitingSince(
  s: Pick<PwCodeSession, 'updatedAt'> & {
    approvals?: readonly Pick<PwCodeApprovalRequest, 'createdAt'>[] | null
  }
): string | undefined {
  return s.approvals?.[0]?.createdAt ?? s.updatedAt
}

/** What a start page's address asks for: a session to open, named by the
 *  link pw code's /rc prints, or a chat to hand to a new session. */
export interface PwCodeStartSearch {
  session?: string | undefined
  fromChat?: string | undefined
}

/** The start page's parameters from its parsed query; any that is not a
 *  single string is left out. */
export function startSearch(
  search: Record<string, unknown>
): PwCodeStartSearch {
  const text = (value: unknown) =>
    typeof value === 'string' ? value : undefined
  return {
    session: text(search['session']),
    fromChat: text(search['fromChat']),
  }
}

/** How a link to a session stands: still being looked for, or missing from
 *  the listing; null without one. */
export type PwCodeSessionLinkState = 'resolving' | 'missing' | null

/** Follows a link that names only a session, since the machine listed with
 *  it is not known where the link was printed: once the listing names the
 *  session, `open` takes it to the session. */
export function useSessionLink<S extends Pick<PwCodeSession, 'id'>>(
  session: string | undefined,
  listing: { sessions: readonly S[]; loading: boolean },
  open: (found: S) => void
): PwCodeSessionLinkState {
  const found = session
    ? listing.sessions.find(s => s.id === session)
    : undefined
  const latest = useRef(open)
  latest.current = open
  useEffect(() => {
    if (found) {
      latest.current(found)
    }
  }, [found])
  if (!session) {
    return null
  }
  return found || listing.loading ? 'resolving' : 'missing'
}

/** A machine as the start page's menu offers it. */
export interface PwCodeMachineChoice {
  id: string
  label: string
  /** A computer or a resource, or for one not answering, why. */
  description: string | undefined
  checked: boolean
  disabled: boolean
}

/** The machines a session can start on, then the ones not answering, each
 *  saying why, so a missing machine can be traced. With both, the ones not
 *  answering go under `downLabel`; with one kind only, it stands alone. */
export interface PwCodeMachineMenu {
  startable: PwCodeMachineChoice[]
  down: PwCodeMachineChoice[]
  downLabel: string | undefined
  /** Picks a machine; the one picked already stays as it is. */
  pick: (id: string) => void
}

export function machineMenu<M extends PwCodeStartMachine>(
  location: Pick<
    PwCodeStartLocation<M>,
    'startable' | 'down' | 'machine' | 'pickMachine'
  >,
  t: Translate
): PwCodeMachineMenu {
  const picked = location.machine?.id
  const startable = location.startable.map(m => ({
    id: m.id,
    label: m.name,
    description: t(isComputer(m) ? 'machine.computer' : 'machine.resource'),
    checked: m.id === picked,
    disabled: false,
  }))
  const down = location.down.map(m => ({
    id: m.id,
    label: m.name,
    description: machineHint(m, t)?.text,
    checked: false,
    disabled: true,
  }))
  return {
    startable,
    down,
    downLabel:
      startable.length > 0 && down.length > 0
        ? t('start.notAnswering', { count: down.length })
        : undefined,
    pick: id => {
      if (id !== picked) {
        location.pickMachine(id)
      }
    },
  }
}

/** A chat handed to a new session, while it loads or once it failed to. */
export interface PwCodeStartHandoff {
  conversation: PwCodeHandoffChat | undefined
  error: unknown
}

/** How a start carries a chat handed to it: it waits until the chat has
 *  arrived, since starting sooner would quietly leave it behind, then sends
 *  the chat after what was typed. A chat that failed to load holds nothing
 *  back. */
export function chatHandoffStart(
  handoff: PwCodeStartHandoff | undefined,
  t: Translate
): {
  waiting: boolean
  firstPrompt: ((typed: string) => string) | undefined
} {
  const conversation = handoff?.conversation
  return {
    waiting: !!handoff && !conversation && !handoff.error,
    firstPrompt: conversation
      ? typed => chatHandoffPrompt(conversation, typed, t)
      : undefined,
  }
}
