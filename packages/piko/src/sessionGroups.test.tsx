// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { useState } from 'react'
import { machinesById, type PwCodeMachine } from './machine'
import type { PwCodeSession } from './session'
import {
  groupOf,
  inFlightFirst,
  isWorking,
  listGroups,
  patchGroup,
  type SessionGroup,
  useSessionGroups,
} from './sessionGroups'

const s = (over: Partial<PwCodeSession>): PwCodeSession => ({
  machineId: 'm1',
  id: '',
  status: 'idle',
  ...over,
})
const byId = machinesById<PwCodeMachine>([
  { id: 'm1', name: 'm1', kind: 'local', status: 'connected' },
  { id: 'm2', name: 'm2', kind: 'local', status: 'unreachable' },
])
const groups: SessionGroup[] = [
  { id: 'core', name: 'core' },
  { id: 'docs', name: 'docs' },
]

describe('groupOf', () => {
  it('reads the group off the session', () => {
    expect(groupOf(groups, s({ id: 'a', group: 'docs' }))?.name).toBe('docs')
    expect(groupOf(groups, s({ id: 'a' }))).toBeUndefined()
  })

  it('puts a session naming a group since deleted in none', () => {
    expect(groupOf(groups, s({ id: 'a', group: 'gone' }))).toBeUndefined()
  })
})

describe('patchGroup', () => {
  it('renames one group and leaves the others', () => {
    const patched = patchGroup(groups, 'docs', { name: 'DOCS' })
    expect(patched[1]).toMatchObject({ id: 'docs', name: 'DOCS' })
    expect(patched[0]).toBe(groups[0])
  })
})

describe('isWorking', () => {
  it('counts a running turn only on a machine that answers', () => {
    expect(isWorking(s({ status: 'running' }), byId.get('m1'))).toBe(true)
    expect(isWorking(s({ status: 'running' }), undefined)).toBe(true)
    expect(isWorking(s({ status: 'running' }), byId.get('m2'))).toBe(false)
    expect(isWorking(s({ status: 'awaiting_approval' }), undefined)).toBe(false)
  })

  it('leaves out a turn a usage limit holds', () => {
    expect(
      isWorking(
        s({ status: 'running', waitingForUsageLimit: true }),
        byId.get('m1')
      )
    ).toBe(false)
  })
})

describe('inFlightFirst', () => {
  it('keeps what it was given when nothing is in flight', () => {
    const idle = [s({ id: 'a' }), s({ id: 'b' })]
    expect(inFlightFirst(idle, byId)).toEqual({
      sessions: idle,
      waiting: 0,
      running: 0,
    })
  })
})

describe('listGroups', () => {
  it('splits the sessions into the groups and what is left', () => {
    const sessions = [
      s({ id: 'a', group: 'core' }),
      s({ id: 'b', group: 'core', machineId: 'm2' }),
      s({ id: 'c' }),
      s({ id: 'd', group: 'gone' }),
    ]
    const { listed, ungrouped } = listGroups(groups, sessions, byId)
    expect(listed.map(l => l.sessions.map(x => x.id))).toEqual([['a', 'b'], []])
    expect(ungrouped.map(x => x.id)).toEqual(['c', 'd'])
  })

  it('lists what waits on the reader, then what is live by when it began, then the rest', () => {
    const all: SessionGroup[] = [{ id: 'g', name: 'g' }]
    const { listed } = listGroups(
      all,
      [
        s({ group: 'g', id: 'idle' }),
        s({
          group: 'g',
          id: 'held',
          liveHost: 'mac-studio',
          createdAt: '2026-09-01T00:00:00Z',
          updatedAt: '2026-09-03T00:00:00Z',
        }),
        s({
          group: 'g',
          id: 'run',
          status: 'running',
          createdAt: '2026-09-02T00:00:00Z',
          updatedAt: '2026-09-02T00:00:00Z',
        }),
        s({ group: 'g', id: 'ask', status: 'awaiting_approval' }),
      ],
      byId
    )
    expect(listed[0]?.sessions.map(x => x.id)).toEqual([
      'ask',
      'run',
      'held',
      'idle',
    ])
    expect(listed[0]).toMatchObject({ waiting: 1, running: 1 })
  })

  it('leaves an archived session with the archive', () => {
    const archived = s({
      id: 'a',
      group: 'core',
      archivedAt: '2026-09-01T00:00:00Z',
    })
    const { listed, ungrouped } = listGroups(groups, [archived], byId)
    expect(listed[0]?.sessions).toEqual([])
    expect(ungrouped).toEqual([archived])
  })

  it('counts nothing on a machine that stopped answering', () => {
    const down: SessionGroup[] = [{ id: 'g', name: 'g' }]
    const { listed } = listGroups(
      down,
      [
        s({ id: 'a', group: 'g', machineId: 'm2', status: 'running' }),
        s({
          id: 'b',
          group: 'g',
          machineId: 'm2',
          status: 'awaiting_approval',
        }),
      ],
      byId
    )
    expect(listed[0]).toMatchObject({ waiting: 0, running: 0 })
  })
})

describe('useSessionGroups', () => {
  const groupsIn = (initial: SessionGroup[] = []) => {
    let next = 0
    const newId = () => `g${++next}`
    return renderHook(() => useSessionGroups(useState(initial), newId))
  }

  it('makes a group under a new id and keeps it in the host’s state', () => {
    const { result } = groupsIn()
    let made: SessionGroup | undefined
    act(() => {
      made = result.current.create('core')
    })
    expect(made).toEqual({ id: 'g1', name: 'core' })
    expect(result.current.groups).toEqual([{ id: 'g1', name: 'core' }])
  })

  it('renames and removes a group by its id', () => {
    const { result } = groupsIn(groups)
    act(() => result.current.patch('docs', { name: 'Docs' }))
    expect(result.current.groups.map(g => g.name)).toEqual(['core', 'Docs'])
    act(() => result.current.remove('core'))
    expect(result.current.groups).toEqual([{ id: 'docs', name: 'Docs' }])
  })

  it('makes two groups in one go, each from the one before', () => {
    const { result } = groupsIn()
    act(() => {
      result.current.create('a')
      result.current.create('b')
    })
    expect(result.current.groups.map(g => g.id)).toEqual(['g1', 'g2'])
  })
})
