// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import type { Schemas } from './apiClient'
import type { PwCodeTranslator } from './messages'
import { triageSessions } from './session'
import {
  chatHandoffStart,
  machineMenu,
  START_SHORTLIST,
  startSearch,
  startShortlist,
  useSessionLink,
  waitingSince,
} from './startPage'
import { startMachines } from './startSession'

const t = ((key: string, vars?: Record<string, string | number>) =>
  vars
    ? `${key}:${Object.values(vars).join(',')}`
    : key) as unknown as PwCodeTranslator<'agents'>

type Machine = Schemas['AgentMachine']
type Session = Schemas['AgentSession']

const machine = (over: Partial<Machine> = {}): Machine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  remoteStart: true,
  claudeCodeAllowed: false,
  ...over,
})

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 'a',
  name: '',
  preview: '',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

describe('startShortlist', () => {
  it('offers the live sessions, then the idle ones, as many as fit', () => {
    const at = (minute: number) =>
      `2026-11-12T10:${String(minute).padStart(2, '0')}:00Z`
    const sessions = [
      session({ id: 'idle-new', updatedAt: at(50) }),
      session({ id: 'run-old', status: 'running', updatedAt: at(10) }),
      session({ id: 'idle-1', updatedAt: at(40) }),
      session({ id: 'idle-2', updatedAt: at(30) }),
      session({ id: 'idle-3', updatedAt: at(20) }),
      session({ id: 'archived', updatedAt: at(55), archivedAt: at(56) }),
    ]
    const triage = triageSessions(sessions, new Map([['m1', machine()]]))
    expect(START_SHORTLIST).toBe(4)
    expect(startShortlist(triage).map(s => s.id)).toEqual([
      'run-old',
      'idle-new',
      'idle-1',
      'idle-2',
    ])
  })
})

describe('waitingSince', () => {
  it('is when the first question was asked, else when the session last changed', () => {
    expect(
      waitingSince({
        updatedAt: '2026-11-12T10:05:00Z',
        approvals: [
          { createdAt: '2026-11-12T10:01:00Z' },
          { createdAt: '2026-11-12T10:02:00Z' },
        ],
      })
    ).toBe('2026-11-12T10:01:00Z')
    expect(
      waitingSince({ updatedAt: '2026-11-12T10:05:00Z', approvals: [] })
    ).toBe('2026-11-12T10:05:00Z')
  })
})

describe('startSearch', () => {
  it('takes a session and a chat named as single strings, and nothing else', () => {
    expect(startSearch({ session: 'b', fromChat: 'c1', other: 'x' })).toEqual({
      session: 'b',
      fromChat: 'c1',
    })
    expect(startSearch({ session: 20261112, fromChat: ['c1'] })).toEqual({
      session: undefined,
      fromChat: undefined,
    })
  })
})

describe('useSessionLink', () => {
  const listed = [session({ id: 'a' }), session({ id: 'b', machineId: 'm2' })]

  it('has nothing to follow without a link', () => {
    const open = vi.fn()
    const { result } = renderHook(() =>
      useSessionLink(undefined, { sessions: listed, loading: false }, open)
    )
    expect(result.current).toBeNull()
    expect(open).not.toHaveBeenCalled()
  })

  it('looks while the listing loads, then opens the session it names', () => {
    const open = vi.fn()
    const { result, rerender } = renderHook(
      (props: { sessions: Session[]; loading: boolean }) =>
        useSessionLink('b', props, s => open(s.machineId, s.id)),
      { initialProps: { sessions: [] as Session[], loading: true } }
    )
    expect(result.current).toBe('resolving')
    expect(open).not.toHaveBeenCalled()
    rerender({ sessions: listed, loading: false })
    expect(result.current).toBe('resolving')
    rerender({ sessions: listed, loading: false })
    expect(open).toHaveBeenCalledExactlyOnceWith('m2', 'b')
  })

  it('says a session the listing does not name is missing', () => {
    const open = vi.fn()
    const { result } = renderHook(() =>
      useSessionLink('zzz', { sessions: listed, loading: false }, open)
    )
    expect(result.current).toBe('missing')
    expect(open).not.toHaveBeenCalled()
  })
})

describe('machineMenu', () => {
  const laptop = machine({ id: 'laptop', name: 'laptop' })
  const cluster = machine({ id: 'cluster', name: 'cluster', kind: 'cloud' })
  const away = machine({ id: 'away', name: 'away', status: 'unreachable' })

  function menu(machines: Machine[], picked: Machine | undefined = undefined) {
    const pickMachine = vi.fn()
    const { startable, down } = startMachines(machines)
    return {
      pickMachine,
      ...machineMenu({ startable, down, machine: picked, pickMachine }, t),
    }
  }

  it('offers each machine a session can start on, saying which kind it is', () => {
    const { startable, down, downLabel } = menu([cluster, laptop], laptop)
    expect(startable).toEqual([
      {
        id: 'laptop',
        label: 'laptop',
        description: 'machine.computer',
        checked: true,
        disabled: false,
      },
      {
        id: 'cluster',
        label: 'cluster',
        description: 'machine.resource',
        checked: false,
        disabled: false,
      },
    ])
    expect(down).toEqual([])
    expect(downLabel).toBeUndefined()
  })

  it('puts the ones not answering under a heading, each saying why', () => {
    const { down, downLabel } = menu([laptop, away])
    expect(down).toEqual([
      {
        id: 'away',
        label: 'away',
        description: 'machine.unreachableHint',
        checked: false,
        disabled: true,
      },
    ])
    expect(downLabel).toBe('start.notAnswering:1')
  })

  it('lists the ones not answering alone when none can start', () => {
    expect(menu([away]).downLabel).toBeUndefined()
  })

  it('picks another machine, and leaves the picked one as it is', () => {
    const { pick, pickMachine } = menu([laptop, cluster], laptop)
    pick('laptop')
    expect(pickMachine).not.toHaveBeenCalled()
    pick('cluster')
    expect(pickMachine).toHaveBeenCalledExactlyOnceWith('cluster')
  })
})

describe('chatHandoffStart', () => {
  it('sends the typed task as it is without a chat', () => {
    expect(chatHandoffStart(undefined, t)).toEqual({
      waiting: false,
      firstPrompt: undefined,
    })
  })

  it('waits for the chat, then sends it after the task', () => {
    expect(
      chatHandoffStart({ conversation: undefined, error: undefined }, t)
    ).toEqual({ waiting: true, firstPrompt: undefined })
    const { waiting, firstPrompt } = chatHandoffStart(
      {
        conversation: {
          title: 'Fix the build',
          messages: [{ role: 'user', content: 'it fails' }],
        },
        error: undefined,
      },
      t
    )
    expect(waiting).toBe(false)
    expect(firstPrompt?.('look into it')).toBe(
      [
        'look into it',
        'start.handoffIntro:Fix the build',
        '## start.handoffUser\n\nit fails',
      ].join('\n\n')
    )
  })

  it('no longer waits on a chat that failed to load', () => {
    expect(
      chatHandoffStart({ conversation: undefined, error: { code: 'x' } }, t)
    ).toEqual({ waiting: false, firstPrompt: undefined })
  })
})
