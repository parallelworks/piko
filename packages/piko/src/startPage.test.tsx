// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { startMachineMenu } from './sandboxes'
import type { PwCodeTranslator } from './messages'
import { triageSessions } from './session'
import {
  chatHandoffStart,
  heldCard,
  machineChip,
  startAwayNotice,
  machineMenu,
  START_SHORTLIST,
  sessionLinkNotice,
  shortlistMark,
  startCommands,
  startShortlist,
  useSessionLink,
  useStartScreen,
  waitingQuestions,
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

describe('shortlistMark', () => {
  it('marks a live session with its state, and leaves one at rest bare', () => {
    expect(shortlistMark(session({ status: 'running' }), machine(), t)).toEqual(
      { label: 'status.running:' }
    )
    expect(
      shortlistMark(session({ liveHost: 'hpc-01' }), machine(), t)
    ).toEqual({ label: 'status.idle:hpc-01' })
    expect(shortlistMark(session(), machine(), t)).toBeNull()
  })

  it("names a live session's dropped machine in place of its state", () => {
    expect(
      shortlistMark(
        session({ status: 'running' }),
        machine({ status: 'no_daemon' }),
        t
      )
    ).toEqual({ label: 'machine.no_daemon' })
    expect(
      shortlistMark(session(), machine({ status: 'no_daemon' }), t)
    ).toBeNull()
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

describe('sessionLinkNotice', () => {
  it('says the session is being looked for, then warns once it is missing', () => {
    expect(sessionLinkNotice('resolving', 'b', t)).toEqual({
      text: 'start.linkResolving:b',
      tone: 'neutral',
    })
    expect(sessionLinkNotice('missing', 'zzz', t)).toEqual({
      text: 'start.linkMissing:zzz',
      tone: 'warning',
    })
  })

  it('shows nothing without a link', () => {
    expect(sessionLinkNotice(null, undefined, t)).toBeNull()
  })
})

describe('startCommands', () => {
  const accounts = { name: 'accounts', description: 'aiAccounts.command' }
  const palette = {
    commands: [
      { name: 'review', description: 'Review a change', usage: '/review' },
      { name: 'claude-code', description: 'old' },
    ],
    mcpPrompts: [{ name: 'mcp__docs__search', description: 'Search' }],
  }

  it('offers the picker once and never advertises a persistent grant', () => {
    const withFolder = {
      commands: [{ name: 'add-dir', usage: '/add-dir [--remember] [path]' }],
    }
    for (const source of [null, withFolder]) {
      expect(startCommands(source, machine(), t, true)).toEqual([
        accounts,
        {
          name: 'add-dir',
          description: 'start.addFolderCommand',
          usage: '/add-dir',
        },
      ])
    }
  })

  it('leads with AI accounts and omits archive whether or not Claude Code runs', () => {
    for (const on of [
      machine({ claudeInstalled: true, claudeCodeAllowed: true }),
      machine({ claudeInstalled: true, claudeCodeAllowed: false }),
      machine({ claudeInstalled: false, claudeCodeAllowed: true }),
      undefined,
    ]) {
      expect(startCommands(palette, on, t)).toEqual([
        accounts,
        { name: 'review', description: 'Review a change', usage: '/review' },
        { name: 'mcp__docs__search', description: 'Search' },
      ])
    }
    expect(startCommands(null, undefined, t)).toEqual([accounts])
  })
})

describe('machineMenu', () => {
  const laptop = machine({ id: 'laptop', name: 'laptop' })
  const cluster = machine({ id: 'cluster', name: 'cluster', kind: 'cloud' })
  const away = machine({ id: 'away', name: 'away', status: 'unreachable' })

  function menu(machines: Machine[], picked: Machine | undefined = undefined) {
    const pickMachine = vi.fn()
    const { startable, down, closed } = startMachines(machines)
    return {
      pickMachine,
      ...machineMenu(
        { startable, down, closed, machine: picked, pickMachine },
        t
      ),
    }
  }

  it('lists a computer that answers but lets no session start here, saying how to let it', () => {
    const shut = machine({ id: 'shut', name: 'shut', remoteStart: false })
    const shutCluster = machine({
      id: 'shut-cluster',
      name: 'shut-cluster',
      kind: 'cloud',
      remoteStart: false,
    })
    const { startable, closed } = menu([laptop, shut, shutCluster])
    expect(startable.map(m => m.id)).toEqual(['laptop'])
    expect(closed).toEqual([
      {
        id: 'shut',
        label: 'shut',
        description: 'machine.startOffHint:/rc setup',
        checked: false,
        disabled: true,
      },
    ])
  })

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

  it('says which pw a machine runs, or that a newer one is out', () => {
    const current = machine({ id: 'a', name: 'a', pwVersion: 'v7.142.0' })
    const behind = machine({
      id: 'b',
      name: 'b',
      kind: 'cloud',
      pwVersion: 'v7.140.0',
      pwUpdate: { version: 'v7.142.0', state: 'available' },
    })
    const { startable } = menu([current, behind])
    expect(startable.map(m => [m.id, m.description])).toEqual([
      ['a', 'machine.withVersion:machine.computer,v7.142.0'],
      ['b', 'machine.withUpdate:machine.resource'],
    ])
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

  // Its own page is the only place a sandbox that failed before any session can be reached.
  it('offers a sandbox that starts, stopped or failed, saying which, apart from the ones not answering', () => {
    const sandbox = (id: string, status: Machine['status']) =>
      machine({ id, name: id, kind: 'pod', status, remoteStart: false })
    const lost = sandbox('lost', 'unreachable')
    const startMenu = (machines: Machine[]) =>
      startMachineMenu(
        {
          ...startMachines(machines),
          machine: undefined,
          pickMachine: vi.fn(),
        },
        t
      )
    const { startable, sandboxes, down, downLabel } = startMenu([
      laptop,
      sandbox('failed', 'failed'),
      sandbox('stopped', 'stopped'),
      sandbox('starting', 'starting'),
      lost,
    ])
    expect(startable.map(m => m.id)).toEqual(['laptop'])
    expect(sandboxes).toEqual(
      ['failed', 'stopped', 'starting'].map(state => ({
        id: state,
        label: state,
        description: `machine.withState:machine.sandbox,machine.${state}`,
        checked: false,
        disabled: false,
      }))
    )
    expect(down.map(m => [m.id, m.disabled])).toEqual([['lost', true]])
    expect(downLabel).toBe('start.notAnswering:1')
    expect(startMenu([sandbox('stopped', 'stopped'), lost]).downLabel).toBe(
      'start.notAnswering:1'
    )
  })

  it('lists a sandbox a start waits for once, as the choice made', () => {
    const starting = machine({ id: 'box', kind: 'pod', status: 'starting' })
    const { startable, sandboxes } = startMachineMenu(
      {
        ...startMachines([laptop, starting]),
        machine: undefined,
        pending: starting,
        pickMachine: vi.fn(),
      },
      t
    )
    expect(startable.map(m => m.id)).toEqual(['box', 'laptop'])
    expect(sandboxes).toEqual([])
  })

  it('offers the workspace a start waits for as the choice made, saying it is starting', () => {
    const starting = machine({
      id: 'workspace',
      name: 'workspace',
      kind: 'workspace',
      status: 'starting',
      remoteStart: false,
    })
    const pickMachine = vi.fn()
    const { startable, down } = startMachines([laptop, starting, away])
    const shown = machineMenu(
      { startable, down, machine: undefined, pending: starting, pickMachine },
      t
    )
    expect(shown.startable.map(m => [m.id, m.checked, m.description])).toEqual([
      ['workspace', true, 'machine.workspaceStartingHint'],
      ['laptop', false, 'machine.computer'],
    ])
    expect(shown.down.map(m => m.id)).toEqual(['away'])
    shown.pick('workspace')
    expect(pickMachine).not.toHaveBeenCalled()
  })

  it('names the workspace as the reader’s own, and says when it is starting', () => {
    const workspace = machine({
      id: 'workspace',
      name: 'workspace',
      kind: 'workspace',
    })
    expect(menu([laptop, workspace]).startable[0]).toMatchObject({
      id: 'workspace',
      description: 'machine.workspace',
    })
    expect(
      menu([laptop, { ...workspace, status: 'unreachable' }]).down[0]
    ).toMatchObject({
      id: 'workspace',
      description: 'machine.workspaceDownHint',
    })
  })

  it('picks another machine, and leaves the picked one as it is', () => {
    const pickMachine = vi.fn()
    const stay = vi.fn()
    const { pick } = machineMenu(
      {
        ...startMachines([laptop, cluster]),
        machine: laptop,
        pickMachine,
        stay,
      },
      t
    )
    pick('laptop')
    expect(pickMachine).not.toHaveBeenCalled()
    expect(stay).toHaveBeenCalledOnce()
    pick('cluster')
    expect(pickMachine).toHaveBeenCalledExactlyOnceWith('cluster')
  })
})

describe('machineChip', () => {
  it('names the machine chosen after a dot of one that answers', () => {
    expect(machineChip(machine({ name: 'laptop' }), t)).toEqual({
      text: 'laptop',
      label: 'start.chooseMachine',
      dot: 'success',
      waiting: false,
    })
  })

  it('asks for a machine, with no dot, until one is chosen', () => {
    expect(machineChip(undefined, t)).toEqual({
      text: 'start.chooseMachine',
      label: 'start.chooseMachine',
      dot: null,
      waiting: false,
    })
  })

  it('says the machines are still being found, with no dot, while they are', () => {
    expect(machineChip(machine({ name: 'laptop' }), t, true)).toEqual({
      text: 'start.findingMachines',
      label: 'start.findingMachines',
      dot: null,
      waiting: true,
    })
  })

  it('says the workspace is starting while a start waits for it, and still offers the others', () => {
    expect(machineChip(undefined, t, false, true)).toEqual({
      text: 'start.workspaceStarting',
      label: 'start.chooseMachine',
      dot: null,
      waiting: true,
    })
    expect(
      machineChip(
        undefined,
        t,
        false,
        machine({ kind: 'workspace', status: 'starting' })
      ).text
    ).toBe('start.workspaceStarting')
  })

  it('names the workspace a start waits for while it is down, which is not starting', () => {
    expect(
      machineChip(
        undefined,
        t,
        false,
        machine({ name: 'workspace', kind: 'workspace', status: 'no_daemon' })
      ).text
    ).toBe('start.waitingFor:workspace')
  })

  it('names the computer a start waits for while it reconnects', () => {
    expect(
      machineChip(
        undefined,
        t,
        false,
        machine({ name: 'laptop', status: 'reconnecting' })
      )
    ).toEqual({
      text: 'start.waitingFor:laptop',
      label: 'start.chooseMachine',
      dot: null,
      waiting: true,
    })
  })
})

describe('startAwayNotice', () => {
  const laptop = machine({ name: 'laptop', status: 'unreachable' })
  const workspace = machine({ kind: 'workspace', status: 'unreachable' })

  it('says a machine that is down is not answering, and that the start is kept for it', () => {
    expect(startAwayNotice({ pending: laptop, holdsFor: undefined }, t)).toBe(
      'start.awayCard:laptop'
    )
    expect(
      startAwayNotice({ pending: workspace, holdsFor: undefined }, t)
    ).toBe('machine.workspaceDownHint')
  })

  it('says nothing while a prompt can be sent, or held', () => {
    expect(
      startAwayNotice({ pending: undefined, holdsFor: undefined }, t)
    ).toBeNull()
    expect(
      startAwayNotice({ pending: laptop, holdsFor: laptop.id }, t)
    ).toBeNull()
  })
})

describe('heldCard', () => {
  it('says a held prompt goes once the machine it waits for is back', () => {
    const laptop = machine({ name: 'laptop' })
    expect(heldCard({ pending: machine({ kind: 'workspace' }) }, t)).toBe(
      'start.heldCard'
    )
    expect(heldCard({}, t)).toBe('start.heldCard')
    expect(heldCard({ pending: laptop }, t)).toBe(
      'start.heldCardMachine:laptop'
    )
    expect(heldCard({ machine: laptop }, t)).toBe(
      'start.heldCardMachine:laptop'
    )
  })
})

describe('chatHandoffStart', () => {
  const describeError = (error: unknown) =>
    `said:${(error as { code: string }).code}`

  it('sends the typed task as it is without a chat', () => {
    expect(chatHandoffStart(undefined, t, describeError)).toEqual({
      waiting: false,
      firstPrompt: undefined,
      placeholder: 'start.composerPlaceholder',
      notice: null,
    })
  })

  it('waits for the chat, saying so, then sends it after the task', () => {
    expect(
      chatHandoffStart(
        { conversation: undefined, error: undefined },
        t,
        describeError
      )
    ).toEqual({
      waiting: true,
      firstPrompt: undefined,
      placeholder: 'start.composerPlaceholder',
      notice: { text: 'start.handoffLoading', failed: false, tone: 'neutral' },
    })
    const { waiting, firstPrompt, placeholder, notice } = chatHandoffStart(
      {
        conversation: {
          title: 'Fix the build',
          messages: [{ role: 'user', content: 'it fails' }],
        },
        error: undefined,
      },
      t,
      describeError
    )
    expect(waiting).toBe(false)
    expect(placeholder).toBe('start.handoffPlaceholder')
    expect(notice).toEqual({
      text: 'start.handoffCard:Fix the build',
      failed: false,
      tone: 'neutral',
    })
    expect(firstPrompt?.('look into it')).toBe(
      [
        'look into it',
        'start.handoffIntro:Fix the build',
        '## start.handoffUser\n\nit fails',
      ].join('\n\n')
    )
  })

  it('names a chat without a title as untitled', () => {
    expect(
      chatHandoffStart(
        { conversation: { title: '', messages: [] }, error: undefined },
        t,
        describeError
      ).notice?.text
    ).toBe('start.handoffCard:start.handoffUntitled')
  })

  it('says why a chat failed to load, as a warning, and no longer waits on it', () => {
    expect(
      chatHandoffStart(
        { conversation: undefined, error: { code: 'not_found' } },
        t,
        describeError
      )
    ).toEqual({
      waiting: false,
      firstPrompt: undefined,
      placeholder: 'start.composerPlaceholder',
      notice: { text: 'said:not_found', failed: true, tone: 'warning' },
    })
  })
})

describe('waitingQuestions', () => {
  const words = { allowDirectory: () => 'allow' }

  it('offers the questions a session waits on, to answer where it is listed', () => {
    const { questions, inSession } = waitingQuestions(
      {
        approvals: [
          {
            id: 'ap1',
            kind: 'confirm',
            createdAt: '2026-11-12T10:01:00Z',
            command: 'rm -rf ./build',
          },
        ],
      },
      words,
      t
    )
    expect(questions).toEqual([
      expect.objectContaining({
        kind: 'approval',
        id: 'ap1',
        command: 'rm -rf ./build',
      }),
    ])
    expect(inSession).toBeNull()
  })

  it('sends the reader into a session whose questions the listing does not carry', () => {
    expect(waitingQuestions({ approvals: null }, words, t)).toEqual({
      questions: [],
      inSession: 'dash.answerInSession',
    })
  })
})

describe('useStartScreen', () => {
  const describeError = (error: unknown) =>
    `said:${(error as { code: string }).code}`
  const none = { startable: [], down: [] }

  function wrapper({ children }: { children: ReactNode }) {
    return (
      <SWRConfig
        value={{
          provider: () => new Map(),
          shouldRetryOnError: false,
          dedupingInterval: 0,
        }}
      >
        {children}
      </SWRConfig>
    )
  }

  function screenOver(
    answer: (call: Call) => Reply | Promise<Reply>,
    location: Parameters<typeof useStartScreen>[1]['location'] = none
  ) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const view = renderHook(
      () => useStartScreen(api, { location, describeError }),
      { wrapper }
    )
    return { ...fake, ...view }
  }

  it('offers the composer and explains nothing while the listing loads', () => {
    const { result } = screenOver(() => new Promise<Reply>(() => {}))
    expect(result.current).toMatchObject({
      loading: true,
      failed: null,
      showComposer: true,
      setup: null,
      explainEmpty: false,
    })
  })

  const workspace = machine({
    id: 'workspace',
    name: 'workspace',
    kind: 'workspace',
  })

  function screenWith(
    machines: Machine[],
    options: {
      location?: { startable: unknown[]; down: unknown[] }
      setupHidden?: boolean
      sandboxOffered?: boolean
    } = {}
  ) {
    const fake = fakeApi(() => ({ body: { machines, sessions: [] } }))
    const api = createPwCodeApi(fake.client)
    return renderHook(
      () =>
        useStartScreen(api, {
          location: options.location ?? { startable: [workspace], down: [] },
          describeError,
          setupHidden: options.setupHidden,
          sandboxOffered: options.sandboxOffered,
        }),
      { wrapper }
    )
  }

  it('guides the setup under the composer while no computer lets a session start here', async () => {
    const { result } = screenWith([
      workspace,
      machine({ id: 'm2', remoteStart: false }),
    ])
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current).toMatchObject({
      showComposer: true,
      setup: { hideable: true },
      explainEmpty: false,
      failed: null,
    })
  })

  it('explains how sessions appear instead once a computer lets one start, or the guide is hidden', async () => {
    const ready = screenWith([workspace, machine()])
    await waitFor(() => expect(ready.result.current.loading).toBe(false))
    expect(ready.result.current.setup).toBeNull()
    expect(ready.result.current.explainEmpty).toBe(true)

    const hidden = screenWith([workspace], { setupHidden: true })
    await waitFor(() => expect(hidden.result.current.loading).toBe(false))
    expect(hidden.result.current.setup).toBeNull()
    expect(hidden.result.current.explainEmpty).toBe(true)
  })

  it('keeps the guide, which cannot be hidden, while there is no composer', async () => {
    const { result } = screenWith([], { location: none, setupHidden: true })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.showComposer).toBe(false)
    expect(result.current.setup).toEqual({ hideable: false })
  })

  it('offers the composer while a sandbox can be started, though no machine can', async () => {
    const { result } = screenWith([], { location: none, sandboxOffered: true })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.showComposer).toBe(true)
    expect(result.current.setup).toEqual({ hideable: true })
  })

  it('leaves the composer out only when no machine can start, is down or is waited for', async () => {
    const listed = () => ({
      body: { machines: [machine()], sessions: [session()] },
    })
    const closed = screenOver(listed)
    await waitFor(() => expect(closed.result.current.loading).toBe(false))
    expect(closed.result.current.showComposer).toBe(false)
    expect(closed.result.current.explainEmpty).toBe(false)

    const down = screenOver(listed, { startable: [], down: [machine()] })
    await waitFor(() => expect(down.result.current.loading).toBe(false))
    expect(down.result.current.showComposer).toBe(true)

    const gone = screenOver(listed, {
      startable: [],
      down: [],
      pending: machine(),
    })
    await waitFor(() => expect(gone.result.current.loading).toBe(false))
    expect(gone.result.current.showComposer).toBe(true)

    const open = screenOver(listed, { startable: [machine()], down: [] })
    await waitFor(() => expect(open.result.current.loading).toBe(false))
    expect(open.result.current.showComposer).toBe(true)
  })

  it('says why a listing never loaded, by its code', async () => {
    const { result } = screenOver(() => ({
      status: 403,
      body: {
        status: 403,
        code: 'forbidden',
        message: 'not while impersonating',
      },
    }))
    await waitFor(() => expect(result.current.failed).not.toBeNull())
    expect(result.current.failed).toEqual({ message: 'said:forbidden' })
    expect(result.current.explainEmpty).toBe(false)
  })

  it("leaves a failure nothing is known of to the host's own line", async () => {
    const { result } = screenOver(() => ({ status: 500, body: {} }))
    await waitFor(() => expect(result.current.failed).not.toBeNull())
    expect(result.current.failed).toEqual({ message: undefined })
  })

  it('answers a question, then reads the listing again', async () => {
    const { result, calls } = screenOver(call =>
      call.method === 'POST'
        ? { body: {} }
        : { body: { machines: [machine()], sessions: [session()] } }
    )
    await waitFor(() => expect(result.current.loading).toBe(false))
    const listings = () =>
      calls.filter(c => c.path === '/api/code/sessions').length
    const before = listings()
    let refused: string | null = 'unset'
    await act(async () => {
      refused = await result.current.answer(
        { machineId: 'm1', id: 'a' },
        'ap1',
        { kind: 'confirm', allowed: true }
      )
    })
    expect(refused).toBeNull()
    expect(calls).toContainEqual(
      expect.objectContaining({
        method: 'POST',
        path: '/api/code/machines/m1/sessions/a/approvals/ap1',
        body: { allowed: true },
      })
    )
    await waitFor(() => expect(listings()).toBe(before + 1))
  })

  it('words a refused answer, and leaves the listing as it is', async () => {
    const { result, calls } = screenOver(call =>
      call.method === 'POST'
        ? { status: 409, body: { code: 'conflict', message: 'gone' } }
        : { body: { machines: [machine()], sessions: [session()] } }
    )
    await waitFor(() => expect(result.current.loading).toBe(false))
    const before = calls.length
    let refused: string | null = null
    await act(async () => {
      refused = await result.current.answer(
        { machineId: 'm1', id: 'a' },
        'ap1',
        { kind: 'confirm', allowed: false }
      )
    })
    expect(refused).toBe('said:conflict')
    expect(calls.slice(before).map(c => c.method)).toEqual(['POST'])
  })
})
