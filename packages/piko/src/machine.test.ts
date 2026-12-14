import { describe, expect, it } from 'vitest'
import {
  isMachineDown,
  machineUnreachable,
  type PwCodeMachine,
  terminalHandoff,
} from './machine'

const machine = (over: Partial<PwCodeMachine> = {}): PwCodeMachine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'instance',
  owner: 'carol',
  status: 'connected',
  ...over,
})

describe('terminalHandoff', () => {
  const id = '20261111-101500-ab12cd34'

  it('attaches to the caller’s own resource by its bare name', () => {
    expect(
      terminalHandoff(
        machine({ kind: 'cloud', name: 'my-cluster', owner: 'carol' }),
        id,
        'carol'
      )
    ).toEqual({
      on: 'resource',
      command: `pw piko attach my-cluster/${id}`,
      args: ['code', 'attach', `my-cluster/${id}`],
      resource: 'my-cluster',
    })
  })

  it('names the owner of a resource shared with the caller', () => {
    const handoff = terminalHandoff(
      machine({ kind: 'existing', name: 'hpc', owner: 'alice' }),
      id,
      'carol'
    )
    expect(handoff).toMatchObject({
      command: `pw piko attach pw://alice/hpc/${id}`,
      resource: 'pw://alice/hpc',
    })
  })

  it('resumes on the computer itself, named by its hostname', () => {
    expect(
      terminalHandoff(
        machine({
          kind: 'local',
          name: 'laptop',
          hostname: 'mac-studio',
        }),
        id,
        'carol'
      )
    ).toEqual({
      on: 'computer',
      command: `pw piko -r ${id}`,
      host: 'mac-studio',
    })
  })

  it('resumes in the workspace, where its own terminal can run it', () => {
    expect(
      terminalHandoff(
        machine({ id: 'workspace', kind: 'workspace', name: 'workspace' }),
        id,
        'carol'
      )
    ).toEqual({
      on: 'workspace',
      command: `pw piko -r ${id}`,
      args: ['code', '-r', id],
    })
  })
})

// A computer reconnecting is answered once it is back, so nothing says it is down meanwhile.
describe('a computer reconnecting', () => {
  it('is neither down nor unreachable', () => {
    const laptop = machine({ status: 'reconnecting' })
    expect(isMachineDown(laptop)).toBe(false)
    expect(machineUnreachable(laptop, false)).toBe(false)
    expect(isMachineDown(machine({ status: 'unreachable' }))).toBe(true)
  })
})
