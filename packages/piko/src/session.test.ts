import { DateTime } from 'luxon'
import { describe, expect, it, vi } from 'vitest'
import { machinesById, type PwCodeMachine } from './machine'
import {
  isActiveSession,
  isMidTurn,
  newestCreatedFirst,
  newestFirst,
  pathBasename,
  type PwCodeSession,
  sessionClock,
  sessionVariant,
  sharedStoreCopy,
  triageSessions,
  waitsOnAnswer,
} from './session'

const machine = (status: string, id = 'm1') =>
  ({ id, name: id, status }) as PwCodeMachine

describe('session row tone', () => {
  const statuses: PwCodeSession['status'][] = ['running', 'idle']
  it('reads a dropped machine as the machine problem, not the session state', () => {
    for (const status of statuses) {
      expect(sessionVariant(status, machine('unreachable'), 'success')).toBe(
        'error'
      )
      expect(sessionVariant(status, machine('unreachable'), 'muted')).toBe(
        'error'
      )
    }
  })

  it('keeps the session state while the machine is connected', () => {
    const connected = machine('connected')
    expect(sessionVariant('running', connected, 'muted')).toBe('info')
    expect(sessionVariant('awaiting_approval', connected, 'success')).toBe(
      'warning'
    )
  })

  it('rests an idle session on the tone its caller asks for', () => {
    expect(sessionVariant('idle', machine('connected'), 'success')).toBe(
      'success'
    )
    expect(sessionVariant('idle', undefined, 'muted')).toBe('muted')
  })
})

describe('waitsOnAnswer', () => {
  it('reads a session held only by questions as waiting on an answer', () => {
    expect(waitsOnAnswer([{ kind: 'ask' }])).toBe(true)
    expect(waitsOnAnswer([{ kind: 'ask' }, { kind: 'plan' }])).toBe(false)
    expect(waitsOnAnswer([])).toBe(false)
    expect(waitsOnAnswer(undefined)).toBe(false)
  })

  it('refuses a transcript part, which names what it waits on elsewhere', () => {
    const part = { kind: 'approval', approvalKind: 'ask' } as const
    // @ts-expect-error a part's kind is the part's own, never ask
    expect(waitsOnAnswer([part])).toBe(false)
  })
})

describe('pathBasename', () => {
  it('reads the last segment, ignoring a trailing slash', () => {
    expect(pathBasename('/home/me/core/')).toBe('core')
    expect(pathBasename('/')).toBe('/')
  })
})

describe('ordering and triage', () => {
  const s = (over: Partial<PwCodeSession>) =>
    ({ machineId: 'm1', status: 'idle', ...over }) as PwCodeSession

  it('sorts newest first and keeps an unparseable time last', () => {
    const sorted = newestFirst([
      s({ id: 'bad', updatedAt: 'not a date' }),
      s({ id: 'old', updatedAt: '2026-09-01T00:00:00Z' }),
      s({ id: 'new', updatedAt: '2026-09-02T00:00:00+02:00' }),
    ])
    expect(sorted.map(x => x.id)).toEqual(['new', 'old', 'bad'])
  })

  it('keeps the order it was given among sessions updated at the same moment', () => {
    const sorted = newestFirst([
      s({ id: 'first', updatedAt: '2026-09-01T00:00:00Z' }),
      s({ id: 'newest', updatedAt: '2026-09-03T00:00:00Z' }),
      s({ id: 'second', updatedAt: '2026-09-01T02:00:00+02:00' }),
      s({ id: 'third', updatedAt: '2026-09-01T00:00:00.000Z' }),
      s({ id: 'undated' }),
      s({ id: 'unreadable', updatedAt: 'soon' }),
    ])
    expect(sorted.map(x => x.id)).toEqual([
      'newest',
      'first',
      'second',
      'third',
      'undated',
      'unreadable',
    ])
  })

  it('reads each time once, however often it sorts', () => {
    const items = Array.from({ length: 50 }, (_, i) =>
      s({
        id: String(i),
        createdAt: `2031-09-01T00:${String(i % 7).padStart(2, '0')}:00Z`,
        updatedAt: `2031-09-01T01:${String((i * 13) % 50).padStart(2, '0')}:00Z`,
      })
    )
    const read = vi.spyOn(DateTime, 'fromISO')
    try {
      newestFirst(items)
      expect(read).toHaveBeenCalledTimes(50)
      newestCreatedFirst(items)
      expect(read).toHaveBeenCalledTimes(57)
      newestFirst(items.slice(1))
      newestCreatedFirst(items.slice(1))
      expect(read).toHaveBeenCalledTimes(57)
    } finally {
      read.mockRestore()
    }
  })

  it('forgets the times it read once it has read a few thousand', () => {
    const at = (n: number) =>
      DateTime.fromMillis(Date.UTC(2032, 0, 1) + n * 1000)
        .toUTC()
        .toISO() ?? ''
    const items = Array.from({ length: 3000 }, (_, n) =>
      s({ id: String(n), updatedAt: at(n) })
    )
    const read = vi.spyOn(DateTime, 'fromISO')
    try {
      newestFirst(items.slice(0, 1))
      newestFirst(items)
      read.mockClear()
      newestFirst(items.slice(0, 1))
      expect(read).toHaveBeenCalledTimes(1)
    } finally {
      read.mockRestore()
    }
  })

  it('orders by when each began, whatever updated since, and breaks a tie by key', () => {
    const sorted = newestCreatedFirst([
      s({
        id: 'old',
        createdAt: '2026-09-01T00:00:00Z',
        updatedAt: '2026-09-05T00:00:00Z',
      }),
      s({ id: 'b', machineId: 'm2', createdAt: '2026-09-02T00:00:00Z' }),
      s({ id: 'b', createdAt: '2026-09-02T00:00:00Z' }),
      s({ id: 'new', createdAt: '2026-09-03T00:00:00Z' }),
    ])
    expect(sorted.map(x => `${x.machineId}/${x.id}`)).toEqual([
      'm1/new',
      'm1/b',
      'm2/b',
      'm1/old',
    ])
  })

  it('asks for the reader only where the machine can take the answer', () => {
    const byId = machinesById([
      machine('connected', 'm1'),
      machine('unreachable', 'm2'),
    ])
    const triage = triageSessions(
      [
        s({ id: 'a', status: 'awaiting_approval' }),
        s({ id: 'b', status: 'awaiting_approval', machineId: 'm2' }),
        s({ id: 'c', status: 'running' }),
      ],
      byId
    )
    expect(triage.blocked.map(x => x.id)).toEqual(['a'])
    expect(triage.active.map(x => x.id)).toEqual(['c'])
    expect(triage.idle.map(x => x.id)).toEqual(['b'])
  })

  // What a host counts and lists from this never shows archived work.
  it('leaves archived sessions out of every bucket', () => {
    const triage = triageSessions(
      [
        s({ id: 'a', status: 'awaiting_approval', archivedAt: 'x' }),
        s({ id: 'b', status: 'running', archivedAt: 'x' }),
        s({ id: 'c', archivedAt: 'x' }),
        s({ id: 'd' }),
      ],
      machinesById([machine('connected', 'm1')])
    )
    expect(triage.blocked).toEqual([])
    expect(triage.active).toEqual([])
    expect(triage.idle.map(x => x.id)).toEqual(['d'])
  })

  it.each([
    ['running', true],
    ['awaiting_approval', true],
    ['idle', false],
    ['live_elsewhere', false],
  ] as const)('reads %s as mid-turn: %s', (status, expected) => {
    expect(isMidTurn(s({ status }))).toBe(expected)
  })
})

describe('sessionClock', () => {
  const compact = (iso: string | undefined) => `since:${iso ?? ''}`
  const undated = { updatedAt: '2026-09-22T09:00:00.000Z' } as PwCodeSession
  const row = { ...undated, turnStartedAt: '2026-09-22T10:00:00.000Z' }

  it('counts the running turn, not the last transcript write', () => {
    expect(sessionClock({ ...row, status: 'running' }, compact)).toBe(
      'since:2026-09-22T10:00:00.000Z'
    )
  })

  it('falls back to the last change when the turn is undated or over', () => {
    expect(sessionClock({ ...row, status: 'idle' }, compact)).toBe(
      'since:2026-09-22T09:00:00.000Z'
    )
    expect(sessionClock({ ...undated, status: 'running' }, compact)).toBe(
      'since:2026-09-22T09:00:00.000Z'
    )
  })
})

describe('isActiveSession', () => {
  const base = {
    machineId: 'm1',
    id: '20240101-000000-a1a1',
    updatedAt: '',
    workspace: '/w',
  }
  it('counts a leased session as active even between turns', () => {
    expect(
      isActiveSession({ ...base, status: 'idle', liveHost: 'mac-studio' })
    ).toBe(true)
  })
  it('counts a session no client holds as inactive', () => {
    expect(isActiveSession({ ...base, status: 'idle' })).toBe(false)
  })
  it('counts a running or waiting session as active without a lease', () => {
    expect(isActiveSession({ ...base, status: 'running' })).toBe(true)
    expect(isActiveSession({ ...base, status: 'awaiting_approval' })).toBe(true)
  })
})

describe('sharedStoreCopy', () => {
  const list = (
    machines: Partial<PwCodeMachine>[],
    sessions: Partial<PwCodeSession>[]
  ) =>
    ({ machines, sessions }) as {
      machines: PwCodeMachine[]
      sessions: PwCodeSession[]
    }
  const nodes = [
    { id: 'login1', storeId: 'home' },
    { id: 'login2', storeId: 'home' },
    { id: 'other', storeId: 'elsewhere' },
  ]

  it('follows a session the listing moved to a node sharing the store', () => {
    const copy = sharedStoreCopy(
      list(nodes, [{ id: 's1', machineId: 'login2' }]),
      'login1',
      's1'
    )
    expect(copy?.machineId).toBe('login2')
  })

  it('stays while the listing still has the session here', () => {
    const sessions = [
      { id: 's1', machineId: 'login1' },
      { id: 's1', machineId: 'other' },
    ]
    expect(sharedStoreCopy(list(nodes, sessions), 'login1', 's1')).toBe(
      undefined
    )
  })

  // A session id is a timestamp, so another store can hold an unrelated one.
  it('never follows an id into a different store', () => {
    const sessions = [{ id: 's1', machineId: 'other' }]
    expect(sharedStoreCopy(list(nodes, sessions), 'login1', 's1')).toBe(
      undefined
    )
  })

  it('follows from a computer the listing shows only as its resource', () => {
    const machines = [
      { id: 'cluster', daemonId: 'login1', storeId: 'home' },
      { id: 'login2', storeId: 'home' },
    ]
    const sessions = [{ id: 's1', machineId: 'login2' }]
    const copy = sharedStoreCopy(list(machines, sessions), 'login1', 's1')
    expect(copy?.machineId).toBe('login2')
  })

  it('stays on a computer reconnecting, which lists none of its sessions', () => {
    const machines = [
      { id: 'login1', storeId: 'home', status: 'reconnecting' },
      { id: 'login2', storeId: 'home', status: 'connected' },
    ]
    const sessions = [{ id: 's1', machineId: 'login2' }]
    expect(sharedStoreCopy(list(machines, sessions), 'login1', 's1')).toBe(
      undefined
    )
  })

  it('does not redirect to a copy retained for a reconnecting computer', () => {
    const machines = [
      { id: 'login1', storeId: 'home', status: 'connected' },
      { id: 'login2', storeId: 'home', status: 'reconnecting' },
    ]
    const sessions = [{ id: 's1', machineId: 'login2' }]
    expect(sharedStoreCopy(list(machines, sessions), 'login1', 's1')).toBe(
      undefined
    )
  })

  it('stays when this machine reports no store', () => {
    const machines = [{ id: 'login1' }, { id: 'login2', storeId: 'home' }]
    const sessions = [{ id: 's1', machineId: 'login2' }]
    expect(sharedStoreCopy(list(machines, sessions), 'login1', 's1')).toBe(
      undefined
    )
  })
})
