// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import {
  agentMark,
  type PwCodeSwitcherAgent,
  switcherAgent,
  useAgentTypeLabel,
  usePwCodeAgentLine,
  usePwCodeAgentSwitcher,
} from './agentSwitcher'
import en from './locales/en'
import ja from './locales/ja'
import type { PwCodeConversationState } from './useConversation'

const agent = (
  over: Partial<PwCodeSwitcherAgent> & { id: string }
): PwCodeSwitcherAgent => ({
  description: 'Map ingress routes',
  agentType: 'explore',
  status: 'running',
  awaitingApproval: false,
  current: true,
  startedAt: '2026-11-13T10:00:00Z',
  tokens: 0,
  ...over,
})

const fleet = [
  agent({ id: 'task-1' }),
  agent({
    id: 'task-2',
    agentType: 'default',
    description: 'Fix stop',
    awaitingApproval: true,
  }),
  agent({
    id: 'task-3',
    description: 'Regenerate types',
    status: 'failed',
    endedAt: '2026-11-13T10:02:10Z',
    tokens: 39_000,
  }),
  agent({
    id: 'task-0',
    description: 'Find the session list',
    status: 'done',
    current: false,
    endedAt: '2026-11-13T09:41:00Z',
  }),
]

function wrapperIn(locale: 'en' | 'ja') {
  return ({ children }: { children: ReactNode }) => (
    <IntlProvider
      locale={locale}
      timeZone='UTC'
      messages={locale === 'en' ? en : ja}
    >
      {children}
    </IntlProvider>
  )
}

interface SwitcherProps {
  agents: PwCodeSwitcherAgent[]
  mainState: PwCodeConversationState
  viewing: string | null
  open: boolean
  earlierOpen: boolean
}

function renderSwitcher(
  over: Partial<SwitcherProps> = {},
  locale: 'en' | 'ja' = 'en'
) {
  return renderHook((props: SwitcherProps) => usePwCodeAgentSwitcher(props), {
    wrapper: wrapperIn(locale),
    initialProps: {
      agents: fleet,
      mainState: 'running',
      viewing: null,
      open: true,
      earlierOpen: false,
      ...over,
    },
  })
}

const switcher = (over: Partial<SwitcherProps> = {}) =>
  renderSwitcher(over).result.current

describe('switcherAgent', () => {
  it('counts the context once, from the feed’s latest usage over the listing’s', () => {
    const listed = {
      id: 'task-1',
      status: 'running' as const,
      usage: { latestInputTokens: 10, outputTokens: 2, inputTokens: 900 },
    }
    expect(switcherAgent(listed).tokens).toBe(12)
    expect(
      switcherAgent(listed, { latestInputTokens: 30, outputTokens: 5 }).tokens
    ).toBe(35)
    expect(switcherAgent({ id: 'task-1', status: 'done' }).tokens).toBe(0)
  })

  it('names a task with no description by its id', () => {
    expect(
      switcherAgent({ id: 'task-9', status: 'done', description: '' })
    ).toEqual({
      id: 'task-9',
      agentType: undefined,
      description: 'task-9',
      status: 'done',
      awaitingApproval: false,
      current: false,
      startedAt: undefined,
      endedAt: undefined,
      tokens: 0,
    })
  })
})

describe('agentMark', () => {
  it('turns while the agent runs', () => {
    expect(agentMark('running')).toEqual({ working: true })
  })

  it.each([
    ['approval', 'warning', true, false],
    ['failed', 'error', false, false],
    ['done', 'success', false, false],
    ['stopped', 'muted', false, true],
    ['idle', 'muted', false, true],
  ] as const)('shows %s as a %s dot', (state, tone, pulse, off) => {
    expect(agentMark(state)).toEqual({ working: false, tone, pulse, off })
  })
})

describe('useAgentTypeLabel', () => {
  it('reads an unset or default type as a task, and any other as given', () => {
    const typeLabel = renderHook(() => useAgentTypeLabel(), {
      wrapper: wrapperIn('en'),
    }).result.current
    expect(typeLabel(undefined)).toBe(en.agentTranscript.transcript.subagent)
    expect(typeLabel('')).toBe(en.agentTranscript.transcript.subagent)
    expect(typeLabel('default')).toBe(en.agentTranscript.transcript.subagent)
    expect(typeLabel('explore\n\u0007agent')).toBe('explore agent')
  })
})

describe('usePwCodeAgentLine', () => {
  const line = () =>
    renderHook(() => usePwCodeAgentLine(), { wrapper: wrapperIn('en') }).result
      .current

  it('says an agent waiting on an approval needs one, whatever its status', () => {
    expect(line()(agent({ id: 'a', awaitingApproval: true }))).toMatchObject({
      type: 'explore',
      description: 'Map ingress routes',
      state: 'approval',
      stateWord: 'Approval needed',
      stateTone: 'warning',
      flagged: true,
      stoppable: true,
      stopLabel: 'Stop explore: Map ingress routes',
    })
  })

  it('flags a failed agent, and offers no stop once it ended', () => {
    expect(
      line()(agent({ id: 'a', status: 'failed', description: 'Fix\tstop' }))
    ).toMatchObject({
      description: 'Fix stop',
      state: 'failed',
      stateWord: 'Failed',
      stateTone: 'error',
      flagged: true,
      stoppable: false,
      dismissLabel: 'Remove explore: Fix stop from the list',
    })
    expect(line()(agent({ id: 'a', status: 'done' }))).toMatchObject({
      state: 'done',
      flagged: false,
    })
  })

  it('mutes the word of a state that needs nothing of the reader', () => {
    const shown = line()
    for (const status of ['running', 'done', 'stopped'] as const) {
      expect(shown(agent({ id: 'a', status }))).toMatchObject({
        stateTone: 'muted',
        flagged: false,
      })
    }
  })
})

describe('usePwCodeAgentSwitcher', () => {
  it('lists this turn’s agents before earlier ones, folding those away', () => {
    const { agents, earlier } = switcher()
    expect(
      agents.map(r => [r.agent.id, r.agent.current, r.folded, r.viewing])
    ).toEqual([
      ['task-1', true, false, false],
      ['task-2', true, false, false],
      ['task-3', true, false, false],
      ['task-0', false, true, false],
    ])
    expect(earlier).toEqual({ count: 1, label: 'Show 1 earlier agent' })
  })

  it('keeps the earlier agent in view unfolded', () => {
    const { agents, main } = switcher({ viewing: 'task-0' })
    expect(agents.find(r => r.agent.id === 'task-0')).toMatchObject({
      folded: false,
      viewing: true,
    })
    expect(main.viewing).toBe(false)
  })

  it('unfolds every earlier agent once opened', () => {
    const { agents, earlier } = switcher({ earlierOpen: true })
    expect(agents.some(r => r.folded)).toBe(false)
    expect(earlier?.label).toBe('Hide 1 earlier agent')
  })

  it('names each agent, how it stands, how long it ran and what it used', () => {
    const [, waiting, failed] = switcher().agents
    expect(waiting).toMatchObject({
      type: 'Task',
      description: 'Fix stop',
      state: 'approval',
      flagged: true,
      tokens: null,
    })
    expect(failed).toMatchObject({
      type: 'explore',
      state: 'failed',
      elapsed: '2m 10s',
      tokens: '39K tokens',
    })
  })

  it('counts the turn’s agents in its summary, leaving out those the header counts', () => {
    const { summary, approvals, failed, working, running } = switcher()
    expect(summary).toBe('1 running')
    expect(approvals).toEqual({
      count: 1,
      label: '1 approval needed',
      first: 'task-2',
    })
    expect(failed).toEqual({ count: 1, label: '1 failed', first: 'task-3' })
    expect(working).toBe(true)
    expect(running).toBe(2)
  })

  it('counts approvals from any turn, but failures from this one only', () => {
    const { approvals, failed } = switcher({
      agents: [
        agent({ id: 'a', current: false, awaitingApproval: true }),
        agent({ id: 'b', current: false, status: 'failed' }),
        agent({ id: 'c', awaitingApproval: true }),
      ],
    })
    expect(approvals).toMatchObject({ count: 2, first: 'a' })
    expect(failed).toBeNull()
  })

  it('counts a finished turn’s agents by how they ended', () => {
    const { summary, working, running } = switcher({
      mainState: 'idle',
      agents: [
        agent({ id: 'a', status: 'done' }),
        agent({ id: 'b', status: 'stopped' }),
        agent({ id: 'c', status: 'done' }),
      ],
    })
    expect(summary).toBe('2 done · 1 stopped')
    expect(working).toBe(false)
    expect(running).toBe(0)
  })

  it('leaves an agent awaiting approval out of the work under way', () => {
    const { summary, working, running } = switcher({
      agents: [agent({ id: 'a', awaitingApproval: true })],
    })
    expect(summary).toBe('')
    expect(working).toBe(false)
    expect(running).toBe(1)
  })

  it('says how many earlier agents there are when this turn has none', () => {
    const { summary } = switcher({
      agents: [agent({ id: 'a', current: false, status: 'done' })],
    })
    expect(summary).toBe('1 earlier agent')
  })

  it('says nothing of a session with no agents', () => {
    expect(switcher({ agents: [] }).summary).toBe('')
  })

  it('says how the main conversation stands, in words beside its mark only while it waits on an approval', () => {
    expect(switcher({ mainState: 'approval' }).main).toEqual({
      state: 'approval',
      stateWord: 'Approval needed',
      stateTone: 'warning',
      flagged: true,
      viewing: true,
    })
    expect(switcher({ mainState: 'idle' }).main).toMatchObject({
      stateWord: 'Idle',
      stateTone: 'muted',
      flagged: false,
    })
    expect(switcher({ mainState: 'running' }).main).toMatchObject({
      stateWord: 'Running',
      stateTone: 'muted',
      flagged: false,
    })
  })

  it('says it in the reader’s language', () => {
    const { summary, agents } = renderSwitcher({}, 'ja').result.current
    expect(summary).toBe(
      ja.agents.switcher.runningCount.replace('{count}', '1')
    )
    expect(agents[1]?.type).toBe(ja.agentTranscript.transcript.subagent)
  })

  describe('while an agent runs', () => {
    beforeEach(() => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date('2026-11-13T10:00:42Z'))
    })
    afterEach(() => vi.useRealTimers())

    const only = [agent({ id: 'task-1' })]

    it('keeps its elapsed time current while the list is open', () => {
      const { result } = renderSwitcher({ agents: only })
      act(() => vi.advanceTimersByTime(1000))
      expect(result.current.agents[0]?.elapsed).toBe('43s')
      act(() => vi.advanceTimersByTime(2000))
      expect(result.current.agents[0]?.elapsed).toBe('45s')
    })

    it('leaves the clock alone while the list is closed', () => {
      const { result } = renderSwitcher({ agents: only, open: false })
      const before = result.current.agents[0]?.elapsed
      act(() => vi.advanceTimersByTime(5000))
      expect(result.current.agents[0]?.elapsed).toBe(before)
    })
  })
})
