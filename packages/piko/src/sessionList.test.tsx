// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { type ReactNode, useState } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { machinesById, type PwCodeMachine } from './machine'
import type { PwCodeTranslator } from './messages'
import {
  type SessionConfirmation,
  type SessionMenuItem,
  useSessionActions,
} from './sessionActions'
import { type SessionGroup, useSessionGroups } from './sessionGroups'
import {
  isUngroupedTarget,
  type PwCodeSearchScorer,
  searchedSessions,
  sessionMark,
  sessionRailLabel,
  sessionRowState,
  type SessionListOptions,
  sessionSearchScore,
  sessionSearchStatus,
  sessionSearchText,
  sessionSections,
  showsPinMark,
  useRetainedSessions,
  useSessionList,
  withArchiveSection,
} from './sessionList'

type Session = Schemas['AgentSession']

const t = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
}) as unknown as PwCodeTranslator<'agents'>

const at = (minutesAgo: number) =>
  new Date(Date.UTC(2026, 10, 12, 12, 0) - minutesAgo * 60_000).toISOString()

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 's1',
  name: '',
  preview: '',
  createdAt: at(600),
  updatedAt: at(10),
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

const machine = (over: Partial<PwCodeMachine> = {}): PwCodeMachine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  status: 'connected',
  sessionGroups: true,
  ...over,
})

const byId = machinesById([
  machine(),
  machine({ id: 'm2', name: 'login1', status: 'unreachable' }),
])

type Command = Extract<SessionMenuItem, { run: unknown }>
type Submenu = Extract<SessionMenuItem, { items: unknown }>

function commandIn(items: SessionMenuItem[], action: string): Command {
  const found = items.find(
    (i): i is Command => i !== 'divider' && 'run' in i && i.action === action
  )
  if (!found) {
    throw new Error(`no ${action} entry`)
  }
  return found
}

function submenuIn(items: SessionMenuItem[], action: string): Submenu {
  const found = items.find(
    (i): i is Submenu => i !== 'divider' && 'items' in i && i.action === action
  )
  if (!found) {
    throw new Error(`no ${action} submenu`)
  }
  return found
}

const shape = (sections: ReturnType<typeof sessionSections<Session>>) =>
  sections.map(s => [s.label, s.sessions.map(x => x.id)])

describe('sessionSections', () => {
  it('lists the pinned ones, the reader’s groups, then the rest by state', () => {
    const groups: SessionGroup[] = [{ id: 'core', name: 'core' }]
    const sections = sessionSections(
      [
        session({ id: 'idle', updatedAt: at(1) }),
        session({ id: 'run', status: 'running', updatedAt: at(5) }),
        session({ id: 'ask', status: 'awaiting_approval', updatedAt: at(9) }),
        session({ id: 'pin', pinnedAt: at(30), group: 'core' }),
        session({ id: 'grouped', group: 'core', status: 'running' }),
        session({ id: 'old', archivedAt: at(60), pinnedAt: at(90) }),
      ],
      groups,
      byId,
      t
    )
    expect(shape(sections)).toEqual([
      ['Pinned', ['pin']],
      ['core', ['grouped']],
      ['Needs you', ['ask']],
      ['Active', ['run']],
      ['Inactive', ['idle']],
      ['Archived', ['old']],
    ])
    expect(sections.map(s => s.key)).toEqual([
      'pinned',
      'group:core',
      'needsYou',
      'active',
      'inactive',
      'archived',
    ])
    expect(sections[1]).toMatchObject({
      kind: 'group',
      group: groups[0],
      target: { groupId: 'core' },
      rollup: { waiting: 0, running: 1 },
    })
    expect(sections[0]?.target).toEqual({ pinned: true })
    expect(sections.at(-1)?.target).toEqual({ archived: true })
    expect(isUngroupedTarget(sections[2]?.target ?? { pinned: true })).toBe(
      true
    )
  })

  it('lists what needs the reader as the machines listed it, the rest newest first', () => {
    const sections = sessionSections(
      [
        session({ id: 'a', status: 'awaiting_approval', updatedAt: at(9) }),
        session({ id: 'b', status: 'awaiting_approval', updatedAt: at(1) }),
        session({ id: 'c', updatedAt: at(9) }),
        session({ id: 'd', updatedAt: at(1) }),
      ],
      [],
      byId,
      t
    )
    expect(shape(sections)).toEqual([
      ['Needs you', ['a', 'b']],
      ['Inactive', ['d', 'c']],
    ])
  })

  it('holds what is live in place as its messages arrive', () => {
    const live = (updated: [number, number]) =>
      shape(
        sessionSections(
          [
            session({
              id: 'first',
              status: 'running',
              createdAt: at(60),
              updatedAt: at(updated[0]),
            }),
            session({
              id: 'second',
              liveHost: 'mac-studio',
              createdAt: at(30),
              updatedAt: at(updated[1]),
            }),
          ],
          [],
          byId,
          t
        )
      )
    expect(live([1, 9])).toEqual([['Active', ['second', 'first']]])
    expect(live([9, 1])).toEqual(live([1, 9]))
  })

  it('draws the eye to what needs the reader, and to nothing else', () => {
    const sections = sessionSections(
      [
        session({ id: 'ask', status: 'awaiting_approval' }),
        session({ id: 'run', status: 'running' }),
        session({ id: 'pin', pinnedAt: at(1), status: 'awaiting_approval' }),
        session({ id: 'old', archivedAt: at(60) }),
      ],
      [],
      byId,
      t
    )
    expect(sections.map(s => [s.kind, s.tone])).toEqual([
      ['pinned', undefined],
      ['needsYou', 'attention'],
      ['active', undefined],
      ['archived', undefined],
    ])
  })

  it('lists no group while no session is listed', () => {
    expect(sessionSections([], [{ id: 'g', name: 'g' }], byId, t)).toEqual([])
  })

  it('leaves an approval on a machine that stopped answering out of what needs you', () => {
    const sections = sessionSections(
      [session({ machineId: 'm2', status: 'awaiting_approval' })],
      [],
      byId,
      t
    )
    expect(sections.map(s => s.kind)).toEqual(['active'])
  })

  it('keeps an approval on a computer reconnecting in what needs you', () => {
    const sections = sessionSections(
      [session({ machineId: 'm3', status: 'awaiting_approval' })],
      [],
      machinesById([machine({ id: 'm3', status: 'reconnecting' })]),
      t
    )
    expect(sections.map(s => s.kind)).toEqual(['needsYou'])
  })
})

describe('withArchiveSection', () => {
  it('adds the archive, empty, only when it is not listed', () => {
    const live = sessionSections([session()], [], byId, t)
    const withArchive = withArchiveSection(live, t)
    expect(withArchive.at(-1)).toMatchObject({
      key: 'archived',
      sessions: [],
      target: { archived: true },
    })
    expect(withArchiveSection(withArchive, t)).toBe(withArchive)
  })
})

describe('searchedSessions', () => {
  const sessions = [
    session({ id: 'old', archivedAt: at(1) }),
    session({ id: 'new' }),
  ]

  it('leaves archived sessions out until a search reaches for them', () => {
    expect(searchedSessions(sessions, '').map(s => s.id)).toEqual(['new'])
    expect(searchedSessions(sessions, 'fix').map(s => s.id)).toEqual([
      'new',
      'old',
    ])
  })
})

describe('sessionSearchText', () => {
  it('finds a session by its label, machine, directory, id and pull requests', () => {
    const { value, keywords } = sessionSearchText(
      session({
        id: '20240101-000000-a1a1',
        autoName: 'Cookie drop',
        pullRequests: [
          'https://github.com/example/repo/pull/23479',
          'https://example.com/not-a-pull-request',
        ],
      }),
      machine(),
      t
    )
    expect(value).toBe(
      'Cookie drop mac-studio /home/carol/core 20240101-000000-a1a1 example/repo#23479'
    )
    expect(keywords).toEqual(['Cookie drop'])
  })
})

describe('sessionSearchScore', () => {
  const text = sessionSearchText(
    session({
      id: '20240101-000000-a1a1',
      autoName: 'Links',
      pullRequests: [
        'https://github.com/example/repo/pull/23444',
        'https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7',
      ],
    }),
    machine(),
    t
  )
  const scoring = (fuzzy: number) => {
    const calls: Parameters<PwCodeSearchScorer>[] = []
    const score: PwCodeSearchScorer = (...args) => {
      calls.push(args)
      return fuzzy
    }
    return { calls, score }
  }

  it.each([
    'https://github.com/example/repo/pull/23444/files#diff-4f2a',
    ' github.com/example/repo/pull/23444 ',
    'https://GitHub.com/Example/Repo/pull/23444',
    'https://gitlab.example.com/hpc/solvers/mesh/-/merge_requests/7#note_41',
  ])('finds the session with a pasted pull request link: %s', search => {
    const { calls, score } = scoring(0)
    expect(sessionSearchScore(text, search, score)).toBe(1)
    expect(calls).toEqual([])
  })

  it('finds a number only in text that holds it as typed', () => {
    const { score } = scoring(0.9)
    expect(sessionSearchScore(text, '23445', score)).toBe(0)
    expect(sessionSearchScore(text, '2344', score)).toBe(0.9)
    expect(
      sessionSearchScore(
        {
          value: 'Links example/repo#23445',
          keywords: ['Retry 4 times'],
        },
        '23444',
        score
      )
    ).toBe(0)
  })

  it('ranks the rest by the fuzzy score, dropping a scattered match', () => {
    const { calls, score } = scoring(0.5)
    expect(sessionSearchScore(text, 'link', score)).toBe(0.5)
    expect(calls).toEqual([[text.value, 'link', ['Links']]])
    expect(sessionSearchScore(text, 'lnks', scoring(0.1).score)).toBe(0.1)
    expect(sessionSearchScore(text, 'lks', scoring(0.09).score)).toBe(0)
  })
})

describe('sessionSearchStatus', () => {
  it('says a session is archived, whatever it is doing', () => {
    expect(
      sessionSearchStatus(
        session({ archivedAt: at(1), status: 'running' }),
        machine(),
        t
      )
    ).toEqual({ kind: 'archived', text: 'Archived' })
  })

  it('says what a live session is doing, and nothing for one at rest', () => {
    expect(
      sessionSearchStatus(session({ status: 'running' }), machine(), t)
    ).toEqual({ kind: 'active', text: 'running' })
    expect(
      sessionSearchStatus(session({ liveHost: 'login1' }), machine(), t)
    ).toEqual({ kind: 'active', text: 'idle' })
    expect(
      sessionSearchStatus(
        session({ status: 'running' }),
        machine({ status: 'unreachable' }),
        t
      )
    ).toEqual({ kind: 'active', text: 'unreachable' })
    expect(sessionSearchStatus(session(), machine(), t)).toBeUndefined()
  })
})

describe('sessionRailLabel', () => {
  it('names the session, its machine and its state', () => {
    const running = session({ autoName: 'Cookie drop', status: 'running' })
    expect(sessionRailLabel(running, machine(), t)).toBe(
      'Cookie drop · mac-studio · running'
    )
    expect(sessionRailLabel(running, undefined, t)).toBe(
      'Cookie drop · running'
    )
  })
})

describe('sessionRowState', () => {
  it('leaves a resting or running session to its mark', () => {
    expect(sessionRowState(session(), machine(), t)).toEqual({
      stateText: 'idle',
      tone: 'muted',
      showSecondLine: false,
      live: false,
    })
    expect(
      sessionRowState(session({ status: 'running' }), machine(), t)
    ).toMatchObject({ showSecondLine: false, live: true })
  })

  it('spells out what waits on the reader and a machine that is down', () => {
    expect(
      sessionRowState(session({ status: 'awaiting_approval' }), machine(), t)
    ).toEqual({
      stateText: 'approval needed',
      tone: 'warning',
      showSecondLine: true,
      live: true,
    })
    expect(
      sessionRowState(
        session({ status: 'running' }),
        machine({ status: 'unreachable' }),
        t
      )
    ).toEqual({
      stateText: 'unreachable',
      tone: 'error',
      showSecondLine: true,
      live: false,
    })
  })

  it('says a turn waits on a usage limit, and when it resumes', () => {
    const held = session({ status: 'running', waitingForUsageLimit: true })
    expect(sessionRowState(held, machine(), t)).toEqual({
      stateText: 'usage limit reached',
      tone: 'warning',
      showSecondLine: true,
      live: true,
    })
    const clock = (iso: string) => `at ${iso}`
    expect(
      sessionRowState(
        { ...held, usageLimitResumeAt: '2026-11-12T15:40:00Z' },
        machine(),
        t,
        clock
      ).stateText
    ).toBe('limit resets at 2026-11-12T15:40:00Z')
    expect(
      sessionRowState(held, machine({ status: 'unreachable' }), t)
    ).toMatchObject({ stateText: 'unreachable', tone: 'error' })
    expect(
      sessionRowState(
        session({ status: 'idle', waitingForUsageLimit: true }),
        machine(),
        t
      )
    ).toMatchObject({ stateText: 'idle', showSecondLine: false })
  })
})

describe('showsPinMark', () => {
  it('marks only an archived pinned session, which no pinned heading names', () => {
    expect(showsPinMark(session({ pinnedAt: at(1) }))).toBe(false)
    expect(showsPinMark(session({ pinnedAt: at(1), archivedAt: at(0) }))).toBe(
      true
    )
    expect(showsPinMark(session({ archivedAt: at(0) }))).toBe(false)
  })
})

describe('sessionMark', () => {
  it('turns while at work and is a dot in its tone otherwise', () => {
    expect(sessionMark(session({ status: 'running' }), machine())).toEqual({
      working: true,
    })
    expect(sessionMark(session(), machine())).toEqual({
      working: false,
      tone: 'success',
      pulse: false,
    })
    expect(
      sessionMark(session({ status: 'awaiting_approval' }), machine())
    ).toEqual({ working: false, tone: 'warning', pulse: true })
    expect(
      sessionMark(
        session({ status: 'running' }),
        machine({ status: 'no_daemon' })
      )
    ).toEqual({ working: false, tone: 'error', pulse: false })
  })

  it('holds still while a usage limit holds the turn', () => {
    const held = session({ status: 'running', waitingForUsageLimit: true })
    expect(sessionMark(held, machine())).toEqual({
      working: false,
      usageLimit: true,
      tone: 'warning',
      pulse: false,
    })
    expect(sessionMark(held, machine({ status: 'no_daemon' }))).toEqual({
      working: false,
      tone: 'error',
      pulse: false,
    })
  })
})

describe('useRetainedSessions', () => {
  it('keeps what a machine listed last once it stops answering, until it is gone', () => {
    const a = session({ id: 'a' })
    const b = session({ id: 'b', machineId: 'm2' })
    const { result, rerender } = renderHook(
      ({ machines, sessions }) => useRetainedSessions(machines, sessions),
      {
        initialProps: {
          machines: [machine(), machine({ id: 'm2' })],
          sessions: [a, b],
        },
      }
    )
    expect(result.current).toEqual([a, b])
    rerender({
      machines: [machine(), machine({ id: 'm2', status: 'unreachable' })],
      sessions: [a],
    })
    expect(result.current).toEqual([a, b])
    rerender({ machines: [machine()], sessions: [a] })
    expect(result.current).toEqual([a])
  })

  it('lists once what a computer reconnecting still has listed', () => {
    const a = session({ id: 'a' })
    const { result, rerender } = renderHook(
      ({ machines, sessions }) => useRetainedSessions(machines, sessions),
      { initialProps: { machines: [machine()], sessions: [a] } }
    )
    rerender({ machines: [machine({ status: 'reconnecting' })], sessions: [a] })
    expect(result.current).toEqual([a])
  })

  it.each(['starting', 'stopped', 'failed'])(
    'lists once what a %s sandbox still has listed',
    status => {
      const a = session({ id: 'a', machineId: 'sandbox' })
      const b = session({ id: 'b', machineId: 'sandbox' })
      const sandbox = machine({ id: 'sandbox', kind: 'pod' })
      const { result, rerender } = renderHook(
        ({ machines, sessions }) => useRetainedSessions(machines, sessions),
        { initialProps: { machines: [sandbox], sessions: [a, b] } }
      )
      rerender({ machines: [{ ...sandbox, status }], sessions: [a, b] })
      expect(result.current).toEqual([a, b])
    }
  )

  it('keeps what a computer listed last while it reconnects after reading as down', () => {
    const a = session({ id: 'a' })
    const { result, rerender } = renderHook(
      ({ machines, sessions }) => useRetainedSessions(machines, sessions),
      { initialProps: { machines: [machine()], sessions: [a] } }
    )
    rerender({ machines: [machine({ status: 'unreachable' })], sessions: [] })
    rerender({ machines: [machine({ status: 'reconnecting' })], sessions: [] })
    expect(result.current).toEqual([a])
  })

  it('lists once a session a computer reconnecting kept that a machine sharing its store lists', () => {
    const a = session({ id: 'a', status: 'awaiting_approval' })
    const copy = session({ id: 'a', machineId: 'm2', status: 'live_elsewhere' })
    const login = machine({ id: 'm2', storeId: 'home' })
    const { result, rerender } = renderHook(
      ({ machines, sessions }) => useRetainedSessions(machines, sessions),
      {
        initialProps: {
          machines: [machine({ storeId: 'home' }), login],
          sessions: [a],
        },
      }
    )
    rerender({
      machines: [machine({ status: 'unreachable' }), login],
      sessions: [copy],
    })
    rerender({
      machines: [machine({ status: 'reconnecting' }), login],
      sessions: [copy],
    })
    expect(result.current).toEqual([a])
  })

  it('lists once a session two computers sharing a store kept while both reconnect', () => {
    const a = session({ id: 'a', status: 'awaiting_approval' })
    const copy = session({ id: 'a', machineId: 'm2', status: 'live_elsewhere' })
    const b = session({ id: 'b', machineId: 'm2' })
    const login = machine({ id: 'm2', storeId: 'home' })
    const { result, rerender } = renderHook(
      ({ machines, sessions }) => useRetainedSessions(machines, sessions),
      {
        initialProps: {
          machines: [machine({ storeId: 'home' }), login],
          sessions: [a, b],
        },
      }
    )
    rerender({
      machines: [machine({ status: 'unreachable' }), login],
      sessions: [copy, b],
    })
    rerender({
      machines: [
        machine({ status: 'reconnecting' }),
        machine({ id: 'm2', status: 'reconnecting' }),
      ],
      sessions: [],
    })
    expect(result.current).toEqual([a, b])
  })
})

describe('useSessionList', () => {
  function setup({
    sessions,
    groups = [],
    machines = [machine()],
    open = {},
    store,
    listing = { body: { machines, sessions } },
    openSettings,
    peek,
  }: {
    sessions: Session[]
    groups?: SessionGroup[]
    machines?: PwCodeMachine[]
    open?: { machine?: string; sessionId?: string }
    store?: SessionListOptions<string>['folded']
    listing?: Reply
    openSettings?: () => void
    peek?: SessionListOptions<string>['peek']
  }) {
    const fake = fakeApi((call: Call) => (call.method === 'GET' ? listing : {}))
    const api = createPwCodeApi(fake.client)
    const machineById = machinesById(machines)
    const asked: SessionConfirmation<string>[] = []
    const host = {
      newSession: vi.fn(),
      promptGroupName: vi.fn(),
      confirmGroupDelete: vi.fn(),
      onBlocked: vi.fn(),
    }
    let ids = 0
    const newId = () => `new${++ids}`
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig
        value={{
          provider: () => cache,
          shouldRetryOnError: false,
          dedupingInterval: 0,
        }}
      >
        <IntlProvider locale='en' messages={{ agents }} timeZone='UTC'>
          {children}
        </IntlProvider>
      </SWRConfig>
    )
    const hook = renderHook(
      () => {
        const custom = useSessionGroups(useState(groups), newId)
        const kept = useState<string[]>([])
        const folded = store ?? kept
        const actions = useSessionActions<string>({
          api,
          machineById,
          open,
          confirm: request => {
            asked.push(request)
          },
          onRefusal: () => {},
          onWarning: () => {},
          showStart: () => {},
          showSession: () => {},
        })
        const list = useSessionList<string>({
          api,
          machineById,
          groups: custom,
          folded,
          open,
          actions,
          ...host,
          openSettings,
          peek,
        })
        const { mutate: poll } = api.useSessions()
        return { list, custom, folded: folded[0], poll }
      },
      { wrapper }
    )
    const sent = () =>
      fake.calls
        .filter(c => c.method !== 'GET')
        .map(c => `${c.method} ${c.path}`)
    return { ...hook, fake, host, asked, sent }
  }

  const failed = { status: 503, body: { error: 'down', code: 'unavailable' } }

  it('shows why the first listing failed in the list’s place', async () => {
    const { result } = setup({ sessions: [], listing: failed })
    await loaded(result)
    expect(result.current.list.error).toMatchObject({ code: 'unavailable' })
    expect(result.current.list.loadError).toBe(result.current.list.error)
  })

  it('keeps the last listing and says nothing when a later poll fails', async () => {
    const { result, fake } = setup({ sessions: [session()] })
    await loaded(result)
    fake.answer(() => failed)
    await act(() => result.current.poll())
    await waitFor(() => expect(result.current.list.error).toBeDefined())
    expect(result.current.list.sessions).toHaveLength(1)
    expect(result.current.list.loadError).toBeUndefined()
  })

  const loaded = async (result: { current: { list: { loading: boolean } } }) =>
    waitFor(() => expect(result.current.list.loading).toBe(false))

  it('holds the search’s place while the first listing loads', async () => {
    const { result } = setup({ sessions: [] })
    expect(result.current.list.searchable).toBe(true)
    await loaded(result)
    expect(result.current.list.searchable).toBe(false)
    expect(result.current.list.sections).toEqual([])
  })

  it('finds the open session and keeps it on the rail with what is live', async () => {
    const { result } = setup({
      sessions: [
        session({ id: 'run', status: 'running' }),
        session({ id: 'open' }),
        session({ id: 'rest' }),
      ],
      open: { machine: 'm1', sessionId: 'open' },
    })
    await loaded(result)
    expect(result.current.list.openSession?.id).toBe('open')
    expect(result.current.list.rail.map(s => s.id)).toEqual(['run', 'open'])
    expect(result.current.list.multiMachine).toBe(false)
  })

  it('keeps what is live on a computer reconnecting on the rail', async () => {
    const { result } = setup({
      sessions: [session({ id: 'run', status: 'running' })],
      machines: [machine({ status: 'reconnecting' })],
    })
    await loaded(result)
    expect(result.current.list.rail.map(s => s.id)).toEqual(['run'])
  })

  it('moves a session into a group made from its menu, and names the group', async () => {
    const { result, host, sent } = setup({ sessions: [session()] })
    await loaded(result)
    const menu = result.current.list.menu(session(), 'row')
    const move = submenuIn(menu, 'moveToGroup')
    expect(menu[menu.indexOf(move) + 1]).toBe('divider')
    expect(move.label).toBe('Move to group')
    expect(move.items).toHaveLength(1)
    act(() => commandIn(move.items, 'moveToNewGroup').run())
    expect(result.current.custom.groups).toEqual([
      { id: 'new1', name: 'New group' },
    ])
    expect(host.promptGroupName).toHaveBeenCalledWith({
      id: 'new1',
      name: 'New group',
    })
    await waitFor(() =>
      expect(sent()).toEqual(['PUT /api/code/machines/m1/sessions/s1/group'])
    )
  })

  it('checks the group a session is in, and choosing it again takes it out', async () => {
    const groups = [{ id: 'core', name: 'core' }]
    const inCore = session({ group: 'core' })
    const { result, sent } = setup({ sessions: [inCore], groups })
    await loaded(result)
    const move = submenuIn(result.current.list.menu(inCore), 'moveToGroup')
    expect(move.items.map(i => (i === 'divider' ? i : i.action))).toEqual([
      'joinGroup',
      'divider',
      'moveToNewGroup',
    ])
    const choice = commandIn(move.items, 'joinGroup')
    expect(choice).toMatchObject({ label: 'core', checked: true })
    act(() => choice.run())
    await waitFor(() =>
      expect(sent()).toEqual(['DELETE /api/code/machines/m1/sessions/s1/group'])
    )
  })

  it('pins a session dropped on the pinned ones and asks before archiving one dropped on the archive', async () => {
    const { result, asked, sent } = setup({ sessions: [session()] })
    await loaded(result)
    act(() => result.current.list.dropSession('m1/s1', { pinned: true }))
    await waitFor(() =>
      expect(sent()).toEqual(['POST /api/code/machines/m1/sessions/s1/pin'])
    )
    act(() => result.current.list.dropSession('m1/s1', { archived: true }))
    expect(asked[0]?.action).toBe('archive')
  })

  it('says why a dropped session stays where it was', async () => {
    const sessions = [session({ status: 'live_elsewhere', liveHost: 'login1' })]
    const { result, host, asked } = setup({
      sessions,
      machines: [machine({ sessionGroups: false })],
    })
    await loaded(result)
    act(() => result.current.list.dropSession('m1/s1', { archived: true }))
    expect(host.onBlocked).toHaveBeenCalledWith('live on login1')
    act(() => result.current.list.dropSession('m1/s1', { groupId: 'g' }))
    expect(host.onBlocked).toHaveBeenLastCalledWith(
      'Update pw on mac-studio to keep its sessions in groups'
    )
    expect(asked).toEqual([])
  })

  it('keeps an archived session with the archive, whatever it is dropped on', async () => {
    const old = session({ archivedAt: at(60) })
    const { result, host, asked, sent } = setup({
      sessions: [old],
      groups: [{ id: 'core', name: 'core' }],
    })
    await loaded(result)
    expect(result.current.list.canDrag(old)).toBe(false)
    expect(result.current.list.canDrag(session())).toBe(true)
    act(() => {
      result.current.list.dropSession('m1/s1', { pinned: true })
      result.current.list.dropSession('m1/s1', { groupId: 'core' })
      result.current.list.dropSession('m1/s1', { archived: true })
    })
    expect(sent()).toEqual([])
    expect(asked).toEqual([])
    expect(host.onBlocked).not.toHaveBeenCalled()
  })

  it('deletes a group, forgetting its fold and taking its sessions out of it', async () => {
    const groups = [{ id: 'core', name: 'core' }]
    const { result, sent } = setup({
      sessions: [session({ group: 'core' })],
      groups,
    })
    await loaded(result)
    act(() => result.current.list.toggleFold('group:core'))
    expect(result.current.folded).toEqual(['group:core'])
    act(() => result.current.list.deleteGroup({ id: 'core', name: 'core' }))
    expect(result.current.custom.groups).toEqual([])
    expect(result.current.folded).toEqual([])
    await waitFor(() =>
      expect(sent()).toEqual(['DELETE /api/code/machines/m1/sessions/s1/group'])
    )
  })

  it('marks a folded section that holds the open session', async () => {
    const { result } = setup({
      sessions: [session({ id: 'open', pinnedAt: at(1) })],
      open: { machine: 'm1', sessionId: 'open' },
    })
    await loaded(result)
    const pinned = result.current.list.sections[0]
    if (!pinned) {
      throw new Error('no pinned section')
    }
    expect(result.current.list.holdsOpen(pinned)).toBe(false)
    act(() => result.current.list.toggleFold('pinned'))
    expect(result.current.list.holdsOpen(pinned)).toBe(true)
  })

  // A store that has not loaded the reader's folded keys shows its fallback.
  it('folds through an update from the kept keys, not the shown ones', async () => {
    const updates: ((previous: unknown) => string[])[] = []
    const groups = [{ id: 'core', name: 'core' }]
    const { result } = setup({
      sessions: [session({ group: 'core' })],
      groups,
      store: [[], update => updates.push(update)],
    })
    await loaded(result)
    act(() => result.current.list.toggleFold('group:core'))
    act(() => result.current.list.toggleFold('pinned'))
    expect(updates.map(update => update(['group:old', 'pinned']))).toEqual([
      ['group:old', 'pinned', 'group:core'],
      ['group:old'],
    ])
    expect(updates[0]?.('an older copy')).toEqual(['group:core'])
  })

  it('offers a new group from the list only while a session is listed', async () => {
    const empty = setup({ sessions: [] })
    await loaded(empty.result)
    expect(
      empty.result.current.list.listMenu.map(i => i !== 'divider' && i.action)
    ).toEqual(['newSession'])
    const listed = setup({ sessions: [session()] })
    await loaded(listed.result)
    expect(
      listed.result.current.list.listMenu.map(i => i !== 'divider' && i.action)
    ).toEqual(['newSession', 'newGroup'])
  })

  it("ends the list's menu with its settings, set apart, where the host has them", async () => {
    const openSettings = vi.fn()
    const { result } = setup({ sessions: [session()], openSettings })
    await loaded(result)
    const menu = result.current.list.listMenu
    expect(menu.map(i => (i === 'divider' ? i : i.label))).toEqual([
      'New session',
      'New group…',
      'divider',
      'List settings',
    ])
    const settings = menu.at(-1)
    if (settings && settings !== 'divider' && 'run' in settings) {
      settings.run()
    }
    expect(openSettings).toHaveBeenCalledOnce()
  })

  it('peeks at a session from its row’s menu and Space, where the host shows a peek, but not at the open one', async () => {
    const [a, b] = [session({ id: 'a' }), session({ id: 'b' })]
    const peek = vi.fn()
    const { result } = setup({
      sessions: [a, b],
      open: { machine: 'm1', sessionId: 'b' },
      peek,
    })
    await loaded(result)
    const { list } = result.current
    const command = commandIn(list.menu(a, 'row a'), 'peek')
    expect(command).toMatchObject({ label: 'Peek', shortcut: 'Space' })
    command.run()
    expect(peek).toHaveBeenLastCalledWith(a, 'row a')
    list
      .shortcuts(a)
      .find(k => k.keys === 'Space')
      ?.run('row a')
    expect(peek).toHaveBeenCalledTimes(2)

    const offers = (s: Session) => [
      ...list
        .menu(s, 'row')
        .filter(i => i !== 'divider' && i.action === 'peek'),
      ...list.shortcuts(s).filter(k => k.keys === 'Space'),
    ]
    expect(offers(list.sessions.find(s => s.id === 'b') ?? b)).toEqual([])
  })

  it('renames a group and asks before deleting one from its menu', async () => {
    const group = { id: 'core', name: 'core' }
    const { result, host } = setup({ sessions: [session()], groups: [group] })
    await loaded(result)
    const menu = result.current.list.groupMenu(group)
    expect(menu.map(i => (i === 'divider' ? i : i.label))).toEqual([
      'Rename group',
      'divider',
      'Delete group',
    ])
    commandIn(menu, 'renameGroup').run()
    expect(host.promptGroupName).toHaveBeenCalledWith(group)
    expect(commandIn(menu, 'deleteGroup').destructive).toBe(true)
    expect(commandIn(menu, 'deleteGroup').shortcut).toBe('Backspace')
    commandIn(menu, 'deleteGroup').run()
    expect(host.confirmGroupDelete).toHaveBeenCalledWith(group)
    act(() => result.current.list.renameGroup(group, 'Core'))
    expect(result.current.custom.groups).toEqual([{ id: 'core', name: 'Core' }])
  })

  it('names a group without the spaces around its name, and refuses a blank one', async () => {
    const group = { id: 'core', name: 'core' }
    const { result } = setup({ sessions: [session()], groups: [group] })
    await loaded(result)
    let saved: boolean | undefined
    act(() => {
      saved = result.current.list.renameGroup(group, '  Platform  ')
    })
    expect(saved).toBe(true)
    expect(result.current.custom.groups).toEqual([
      { id: 'core', name: 'Platform' },
    ])
    act(() => {
      saved = result.current.list.renameGroup(group, '   ')
    })
    expect(saved).toBe(false)
    expect(result.current.custom.groups).toEqual([
      { id: 'core', name: 'Platform' },
    ])
  })

  it('words the prompt for a group’s name and the question before it goes', async () => {
    const { result } = setup({ sessions: [session()] })
    await loaded(result)
    expect(result.current.list.groupNameWords).toEqual({
      title: 'Name group',
      label: 'Group name',
      placeholder: 'Enter a name',
      confirmLabel: 'Rename',
    })
    const { groupDeleteWords } = result.current.list
    expect(groupDeleteWords.title).toBe('Delete group')
    expect(groupDeleteWords.description({ id: 'core', name: 'core' })).toBe(
      '“core” will be removed. Its sessions stay in the list.'
    )
    expect(groupDeleteWords.confirmLabel).toBe('Delete')
  })

  it('asks to delete a group on Backspace or Delete from its heading', async () => {
    const group = { id: 'core', name: 'core' }
    const { result, host } = setup({ sessions: [session()], groups: [group] })
    await loaded(result)
    const keys = result.current.list.groupShortcuts(group)
    expect(keys.map(k => k.keys)).toEqual([['Backspace', 'Delete']])
    keys[0]?.run()
    expect(host.confirmGroupDelete).toHaveBeenCalledWith(group, true)
  })

  it('starts a new session on C from any row', async () => {
    const { result, host } = setup({ sessions: [session()] })
    await loaded(result)
    const keys = result.current.list.shortcuts(session())
    expect(keys.map(k => k.keys)).toEqual([['Backspace', 'Delete'], 'A', 'C'])
    keys.at(-1)?.run('row')
    expect(host.newSession).toHaveBeenCalled()
  })
})
