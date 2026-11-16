import { sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { useClock } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useMemo, useRef } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { turnDuration } from './notices'
import type { PwCodeSubagentUsage } from './types'
import type {
  PwCodeConversation,
  PwCodeConversationState,
} from './useConversation'
import { useMounted } from './useMounted'

/** One subagent as the switcher lists it. */
export interface PwCodeSwitcherAgent {
  id: string
  /** As the daemon names it; unset for a plain task. */
  agentType?: string | undefined
  description: string
  status: 'running' | 'done' | 'failed' | 'stopped'
  awaitingApproval: boolean
  /** Started in the turn under way or the last one, not an earlier one. */
  current: boolean
  startedAt?: string | undefined
  endedAt?: string | undefined
  tokens: number
}

/** `usage` is the feed's latest count, which the listing trails. As in the
 *  terminal, the context is counted once, not each request's rereading of it. */
export function switcherAgent(
  sub: Schemas['Subagent'],
  usage?: PwCodeSubagentUsage
): PwCodeSwitcherAgent {
  const used = usage ?? sub.usage
  return {
    id: sub.id,
    agentType: sub.agentType,
    description: sub.description || sub.id,
    status: sub.status,
    awaitingApproval: sub.awaitingApproval === true,
    current: sub.current === true,
    startedAt: sub.startedAt,
    endedAt: sub.endedAt,
    tokens: (used?.latestInputTokens ?? 0) + (used?.outputTokens ?? 0),
  }
}

/** How a subagent stands: an approval it waits on outranks its status. */
export type PwCodeAgentState = PwCodeSwitcherAgent['status'] | 'approval'

function agentState(agent: PwCodeSwitcherAgent): PwCodeAgentState {
  return agent.awaitingApproval ? 'approval' : agent.status
}

/** The tone a state's word is said in, which the host maps to its own colors. */
export type PwCodeStateTone = 'warning' | 'error' | 'muted'

function stateTone(
  state: PwCodeConversationState | PwCodeAgentState
): PwCodeStateTone {
  return state === 'approval'
    ? 'warning'
    : state === 'failed'
      ? 'error'
      : 'muted'
}

/** An agent at work shows a turning mark, as a session does. Any other shows
 *  a dot in its state's tone, pulsing while it waits on the reader and unlit
 *  once it was stopped or rests. */
export function agentMark(state: PwCodeAgentState | PwCodeConversationState):
  | { working: true }
  | {
      working: false
      tone: 'warning' | 'error' | 'success' | 'muted'
      pulse: boolean
      off: boolean
    } {
  if (state === 'running') {
    return { working: true }
  }
  return {
    working: false,
    tone: state === 'done' ? 'success' : stateTone(state),
    pulse: state === 'approval',
    off: state === 'stopped' || state === 'idle',
  }
}

/** `explore`, or the transcript's word for a task with no type of its own. */
export function useAgentTypeLabel(): (agentType: string | undefined) => string {
  const t = usePwCodeTranslations('agentTranscript')
  return useCallback(
    agentType =>
      agentType && agentType !== 'default'
        ? sanitizeLabel(agentType)
        : t('transcript.subagent'),
    [t]
  )
}

const flagged = (state: PwCodeConversationState | PwCodeAgentState) =>
  state === 'approval' || state === 'failed'

function stateWord(
  state: PwCodeConversationState | PwCodeAgentState,
  t: PwCodeTranslator<'agents'>
): string {
  switch (state) {
    case 'approval':
      return t('switcher.approval')
    case 'running':
      return t('switcher.running')
    case 'failed':
      return t('switcher.failed')
    case 'stopped':
      return t('switcher.stopped')
    case 'done':
      return t('switcher.done')
    default:
      return t('switcher.idle')
  }
}

/** One subagent wherever it is named: its type, what it was asked, and how it stands. */
export interface PwCodeAgentLine {
  agent: PwCodeSwitcherAgent
  type: string
  description: string
  state: PwCodeAgentState
  stateWord: string
  stateTone: PwCodeStateTone
  /** The state needs the reader, so it is said in words beside its mark. */
  flagged: boolean
  /** Still running, so it can be stopped; once it is not, it can be taken off the list instead. */
  stoppable: boolean
  /** Names the agent, for a stop button among others. */
  stopLabel: string
  /** Names the agent, for a button among others that takes it off the list. */
  dismissLabel: string
}

export function usePwCodeAgentLine(): (
  agent: PwCodeSwitcherAgent
) => PwCodeAgentLine {
  const t = usePwCodeTranslations('agents')
  const typeLabel = useAgentTypeLabel()
  return useCallback(
    agent => {
      const state = agentState(agent)
      const type = typeLabel(agent.agentType)
      const description = sanitizeLabel(agent.description)
      const name = t('switcher.agentName', { type, description })
      return {
        agent,
        type,
        description,
        state,
        stateWord: stateWord(state, t),
        stateTone: stateTone(state),
        flagged: flagged(state),
        stoppable: agent.status === 'running',
        stopLabel: t('switcher.stop', { name }),
        dismissLabel: t('switcher.dismiss', { name }),
      }
    },
    [t, typeLabel]
  )
}

/** Takes an agent that is not running off the session's list, resolving to
 *  whether it went. The main conversation comes back into view when the agent
 *  that went is the one in view by then, since the reader may have opened
 *  another meanwhile, and only while the screen that asked is still open. */
export function useDismissSubagent(
  conversation: Pick<PwCodeConversation, 'dismissSubagent'>,
  {
    viewing,
    showMain,
  }: {
    /** The subagent in view; null for the main conversation. */
    viewing: string | null
    showMain: () => void
  }
): (id: string) => Promise<boolean> {
  const inView = useRef(viewing)
  inView.current = viewing
  // A removal can finish after the reader has left, and showing the main
  // conversation then would take them back.
  const mounted = useMounted()
  const { dismissSubagent } = conversation
  return useCallback(
    async id => {
      const taken = await dismissSubagent(id)
      if (taken && mounted.current && id === inView.current) {
        showMain()
      }
      return taken
    },
    [dismissSubagent, mounted, showMain]
  )
}

/** A subagent's row in the switcher's list. */
export interface PwCodeSwitcherRow extends PwCodeAgentLine {
  /** How long it has run, or ran; null before it started. */
  elapsed: string | null
  /** Its tokens, compact; null while it has used none. */
  tokens: string | null
  viewing: boolean
  /** From an earlier turn and folded away with the rest of them. */
  folded: boolean
}

/** A count in the switcher's header, and the agent its button opens. */
export interface PwCodeSwitcherCount {
  count: number
  label: string
  first: string
}

export interface PwCodeAgentSwitcher {
  main: {
    state: PwCodeConversationState
    stateWord: string
    stateTone: PwCodeStateTone
    /** Waits on an approval, so it is said in words beside its mark. */
    flagged: boolean
    viewing: boolean
  }
  /** This turn's agents, then earlier ones. */
  agents: PwCodeSwitcherRow[]
  /** The row that unfolds the earlier agents; null when there are none. */
  earlier: { count: number; label: string } | null
  /** What the turn's agents are doing, in one line. */
  summary: string
  /** An agent runs without waiting on the reader. */
  working: boolean
  /** Agents waiting on an approval, from any turn. */
  approvals: PwCodeSwitcherCount | null
  /** This turn's agents that failed. */
  failed: PwCodeSwitcherCount | null
  /** Agents still running, approvals pending or not, which stopping all would stop. */
  running: number
}

function elapsedMs(
  agent: PwCodeSwitcherAgent,
  nowSeconds: number
): number | null {
  if (!agent.startedAt) {
    return null
  }
  const started = DateTime.fromISO(agent.startedAt).toMillis()
  const ended = agent.endedAt
    ? DateTime.fromISO(agent.endedAt).toMillis()
    : nowSeconds * 1000
  return Math.max(0, ended - started)
}

/** Failed agents and those awaiting approval are left out: the header counts
 *  them on their own. */
function turnSummary(
  current: PwCodeSwitcherAgent[],
  t: PwCodeTranslator<'agents'>
): string {
  const tally = (status: PwCodeSwitcherAgent['status']) =>
    current.filter(a => a.status === status && !a.awaitingApproval).length
  const running = tally('running')
  const done = tally('done')
  const stopped = tally('stopped')
  return [
    running > 0 && t('switcher.runningCount', { count: running }),
    done > 0 && t('switcher.doneCount', { count: done }),
    stopped > 0 && t('switcher.stoppedCount', { count: stopped }),
  ]
    .filter(Boolean)
    .join(' · ')
}

function switcherCount(
  agents: PwCodeSwitcherAgent[],
  label: (count: number) => string
): PwCodeSwitcherCount | null {
  const [first] = agents
  return first
    ? { count: agents.length, label: label(agents.length), first: first.id }
    : null
}

/** A session's subagents as a switcher shows them, beside its main
 *  conversation. While the list is open and an agent runs, the elapsed times
 *  tick each second. */
export function usePwCodeAgentSwitcher({
  agents,
  mainState,
  viewing,
  open,
  earlierOpen,
}: {
  agents: readonly PwCodeSwitcherAgent[]
  mainState: PwCodeConversationState
  /** The subagent in view; null for the main conversation. */
  viewing: string | null
  /** Whether the list is shown. */
  open: boolean
  /** Whether the earlier turns' agents are unfolded. */
  earlierOpen: boolean
}): PwCodeAgentSwitcher {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const line = usePwCodeAgentLine()
  const anyRunning = agents.some(a => a.status === 'running')
  const now = useClock(ms => Math.floor(ms / 1000), open && anyRunning)
  return useMemo(() => {
    const current = agents.filter(a => a.current)
    const earlier = agents.filter(a => !a.current)
    const running = agents.filter(a => a.status === 'running')
    const row = (agent: PwCodeSwitcherAgent): PwCodeSwitcherRow => {
      const elapsed = elapsedMs(agent, now)
      return {
        ...line(agent),
        elapsed: elapsed === null ? null : turnDuration(t, elapsed),
        tokens:
          agent.tokens > 0
            ? t('switcher.tokens', {
                tokens: format.number(agent.tokens, {
                  notation: 'compact',
                  maximumFractionDigits: 1,
                }),
              })
            : null,
        viewing: agent.id === viewing,
        folded: !agent.current && !earlierOpen && agent.id !== viewing,
      }
    }
    return {
      main: {
        state: mainState,
        stateWord: stateWord(mainState, t),
        stateTone: stateTone(mainState),
        flagged: flagged(mainState),
        viewing: viewing === null,
      },
      agents: [...current, ...earlier].map(row),
      earlier:
        earlier.length > 0
          ? {
              count: earlier.length,
              label: earlierOpen
                ? t('switcher.hideEarlier', { count: earlier.length })
                : t('switcher.showEarlier', { count: earlier.length }),
            }
          : null,
      summary:
        current.length === 0 && earlier.length > 0
          ? t('switcher.earlierOnly', { count: earlier.length })
          : turnSummary(current, t),
      working: running.some(a => !a.awaitingApproval),
      approvals: switcherCount(
        agents.filter(a => a.awaitingApproval),
        count => t('switcher.approvals', { count })
      ),
      failed: switcherCount(
        current.filter(a => a.status === 'failed'),
        count => t('switcher.failedCount', { count })
      ),
      running: running.length,
    }
  }, [agents, mainState, viewing, earlierOpen, now, t, format, line])
}
