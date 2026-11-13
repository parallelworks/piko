import { describe, expect, it } from 'vitest'
import type { AgentMachine, AgentSession } from './-agentsApi'
import { machinesById } from './-agentsShared'
import {
  groupOf,
  listGroups,
  patchGroup,
  type SessionGroup,
} from './-sessionGroups'

const s = (over: Partial<AgentSession>) =>
  ({ machineId: 'm1', status: 'idle', ...over }) as AgentSession
const byId = machinesById([
  { id: 'm1', name: 'm1', status: 'connected' },
  { id: 'm2', name: 'm2', status: 'unreachable' },
] as AgentMachine[])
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
  it('renames and folds one group and leaves the others', () => {
    const patched = patchGroup(groups, 'docs', { name: 'DOCS', folded: true })
    expect(patched[1]).toMatchObject({ name: 'DOCS', folded: true })
    expect(patched[0]).toBe(groups[0])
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

  it('lists what waits on the reader, then what is live, then the rest', () => {
    const all: SessionGroup[] = [{ id: 'g', name: 'g' }]
    const { listed } = listGroups(
      all,
      [
        s({ group: 'g', id: 'idle' }),
        s({ group: 'g', id: 'run', status: 'running' }),
        s({ group: 'g', id: 'held', liveHost: 'mac-studio' }),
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
