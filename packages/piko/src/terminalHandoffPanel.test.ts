import { createTranslator } from 'use-intl'
import agents from '../locales/en/agents.json'
import type { PwCodeMachine } from './machine'
import type { PwCodeTranslator } from './messages'
import {
  handoffCommandParts,
  terminalHandoffPanel,
} from './terminalHandoffPanel'

const t = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
}) as unknown as PwCodeTranslator<'agents'>

const id = '20261111-101500-ab12cd34'

const machine = (over: Partial<PwCodeMachine> = {}): PwCodeMachine => ({
  id: 'm1',
  name: 'my-cluster',
  kind: 'cloud',
  owner: 'carol',
  status: 'connected',
  ...over,
})

const session = (over: { archivedAt?: string } = {}) => ({
  machineId: 'm1',
  id,
  ...over,
})

describe('terminalHandoffPanel', () => {
  it('attaches to a resource’s session from any terminal signed in to pw', () => {
    const panel = terminalHandoffPanel(
      { machines: [machine()], sessions: [session()] },
      'm1',
      id,
      'carol',
      t
    )
    expect(panel).toEqual({
      status: 'ready',
      handoff: {
        on: 'resource',
        command: `pw code attach my-cluster/${id}`,
        args: ['code', 'attach', `my-cluster/${id}`],
        resource: 'my-cluster',
      },
      body: 'Picks up this conversation in pw code. It keeps running on my-cluster, and this page follows along.',
      commandLabel: 'terminal command',
      anyTerminal: 'Works in any terminal signed in to pw.',
      archived: undefined,
    })
  })

  it('sends a computer’s session back to that computer', () => {
    const panel = terminalHandoffPanel(
      {
        machines: [machine({ kind: 'local', hostname: 'mac-studio' })],
        sessions: [session()],
      },
      'm1',
      id,
      'carol',
      t
    )
    expect(panel).toMatchObject({
      status: 'ready',
      handoff: { on: 'computer', command: `pw code -r ${id}` },
      body: 'This session runs on mac-studio. Run this in a terminal there to pick it up in pw code. This page follows along.',
      anyTerminal: undefined,
    })
  })

  it('sends a workspace’s session back to the workspace', () => {
    const panel = terminalHandoffPanel(
      {
        machines: [machine({ id: 'workspace', kind: 'workspace' })],
        sessions: [session()],
      },
      'workspace',
      id,
      'carol',
      t
    )
    expect(panel).toMatchObject({
      status: 'ready',
      handoff: { on: 'workspace', args: ['code', '-r', id] },
      body: 'This session runs in your workspace. Run this in a terminal there to pick it up in pw code. This page follows along.',
      anyTerminal: undefined,
    })
  })

  it('warns that picking up an archived session restores it', () => {
    const panel = terminalHandoffPanel(
      {
        machines: [machine()],
        sessions: [session({ archivedAt: '2026-11-10T12:00:00Z' })],
      },
      'm1',
      id,
      'carol',
      t
    )
    expect(panel).toMatchObject({
      archived: 'Picking it up brings it back from Archived.',
    })
  })

  it('waits for the listing before offering a command', () => {
    expect(terminalHandoffPanel(undefined, 'm1', id, 'carol', t)).toEqual({
      status: 'loading',
      note: 'Looking up this session’s machine…',
    })
  })

  it('says so when the listing has no such machine', () => {
    expect(
      terminalHandoffPanel(
        { machines: [machine({ id: 'm2' })], sessions: null },
        'm1',
        id,
        'carol',
        t
      )
    ).toMatchObject({ status: 'missing' })
  })
})

describe('handoffCommandParts', () => {
  it('splits the command before the session it names', () => {
    expect(handoffCommandParts(`pw code attach my-cluster/${id}`)).toEqual({
      head: 'pw code attach ',
      session: `my-cluster/${id}`,
    })
  })
})
