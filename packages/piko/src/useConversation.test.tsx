// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { StrictMode } from 'react'
import { lastSocket } from '../test/fakeSocket'
import {
  detail,
  frames,
  hostApi,
  machine,
  openSession,
  opened,
  session,
} from '../test/sessionHost'
import { useDismissSubagent } from './agentSwitcher'
import { transcriptMessages } from './useConversation'
import { bashRunning, initialTranscript } from './transcript'

type Open = ReturnType<typeof openSession>

const conversation = (open: Open) => open.hook.result.current.conversation
const subagents = '/api/code/machines/m1/sessions/s1/subagents'

const dismissing = (open: Open, showMain: () => void) =>
  renderHook(
    ({ viewing }: { viewing: string | null }) =>
      useDismissSubagent(conversation(open), { viewing, showMain }),
    { initialProps: { viewing: 'task-1' as string | null } }
  )

describe('transcriptMessages', () => {
  it('draws the streaming message after those held, then those waiting', () => {
    const state = initialTranscript(
      { status: 'idle', history: [{ kind: 'user', text: 'hello' }] },
      {}
    )
    const streaming = { id: 'live', role: 'assistant' as const, content: '' }
    const queued = { id: 'q1', role: 'user' as const, content: 'next' }
    const {
      messages,
      queued: waiting,
      all,
    } = transcriptMessages({
      ...state,
      streaming,
      queued: [queued],
    })
    expect(messages.map(m => m.content)).toEqual(['hello'])
    expect(waiting).toEqual([queued])
    expect(all.map(m => m.id)).toEqual([messages[0]?.id, 'live', 'q1'])
    expect(
      transcriptMessages({ ...state, streaming, queued: [queued] }).streaming
    ).toBe(streaming)
    expect(transcriptMessages(null)).toEqual({
      messages: [],
      queued: [],
      all: [],
      streaming: null,
    })
  })
})

describe('usePwCodeConversation', () => {
  // Over a slow connection the transcript is most of the wait, and where the
  // conversation stands is at its end.
  it('draws the end of a conversation while the rest of its transcript arrives, then the whole of it', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    const history = Array.from({ length: 204 }, (_, i) =>
      i % 2
        ? { kind: 'assistant' as const, text: `answer ${i}` }
        : { kind: 'user' as const, text: `ask ${i}` }
    )
    host.state.detail = detail({ history })
    let arrive = () => {}
    const rest = new Promise<void>(resolve => {
      arrive = resolve
    })
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = () => ({
      body: host.state.detail,
      rest,
    })
    const drawn: number[] = []
    const open = openSession(host, {
      onRender: view => drawn.push(view.conversation.messages.length),
    })
    await waitFor(() => expect(conversation(open).messages).toHaveLength(200))
    // Nothing is live yet: the feed opens on the whole transcript.
    expect(conversation(open).transcript).toBeNull()
    expect(conversation(open).detail).toBeUndefined()
    expect(conversation(open).messages[0]?.content).toBe('ask 4')
    expect(conversation(open).all).toHaveLength(200)
    expect(conversation(open).queued).toEqual([])
    expect(conversation(open).endOnly).toBe(true)
    // It is drawn to be read: nothing is sent to a session that is not live yet.
    expect(open.hook.result.current.composer.composer.disabled).toBe(true)

    arrive()
    await waitFor(() => expect(conversation(open).transcript).not.toBeNull())
    // The end stays drawn until the whole is: no render between the two is empty.
    expect(drawn.slice(drawn.indexOf(200))).not.toContain(0)
    expect(conversation(open).endOnly).toBe(false)
    expect(open.hook.result.current.composer.composer.disabled).toBe(false)
    expect(conversation(open).messages).toHaveLength(204)
    expect(conversation(open).messages[0]?.content).toBe('ask 0')
    expect(conversation(open).detail?.history).toHaveLength(204)
  })

  // A message named anew is a row drawn anew, and the reader loses what they opened in it.
  it('names each message of the end it drew as the whole conversation names it', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    host.state.detail = detail({
      history: Array.from({ length: 204 }, (_, i) =>
        i % 2
          ? { kind: 'assistant' as const, text: `answer ${i}` }
          : { kind: 'user' as const, text: `ask ${i}` }
      ),
    })
    let arrive = () => {}
    const rest = new Promise<void>(resolve => {
      arrive = resolve
    })
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = () => ({
      body: host.state.detail,
      rest,
    })
    const open = openSession(host)
    await waitFor(() => expect(conversation(open).endOnly).toBe(true))
    const end = conversation(open).all.map(m => m.id)
    expect(end).toHaveLength(200)

    arrive()
    await waitFor(() => expect(conversation(open).endOnly).toBe(false))
    expect(
      conversation(open)
        .all.slice(4)
        .map(m => m.id)
    ).toEqual(end)
  })

  // A host draws the reply in flight apart from the messages before it, and one moved between the two is drawn anew.
  it('keeps the reply in flight apart in the end it draws, as in the whole conversation', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    host.state.detail = detail({
      status: 'running',
      turnId: 't1',
      history: [
        ...Array.from({ length: 203 }, (_, i) => ({
          kind: 'user' as const,
          text: `ask ${i}`,
        })),
        { kind: 'assistant', text: 'Checking.' },
        {
          kind: 'tool_call',
          toolName: 'Bash',
          toolArgs: '{"command":"df -h"}',
          callId: 'c1',
        },
      ],
    })
    let arrive = () => {}
    const rest = new Promise<void>(resolve => {
      arrive = resolve
    })
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = () => ({
      body: host.state.detail,
      rest,
    })
    const open = openSession(host)
    await waitFor(() => expect(conversation(open).endOnly).toBe(true))
    const early = conversation(open).streaming
    expect(early?.parts?.[0]).toMatchObject({ text: 'Checking.' })
    expect(conversation(open).messages).not.toContain(early)
    expect(conversation(open).all.at(-1)).toBe(early)

    arrive()
    await waitFor(() => expect(conversation(open).endOnly).toBe(false))
    expect(conversation(open).streaming?.id).toBe(early?.id)
    expect(conversation(open).streaming).toBe(
      conversation(open).transcript?.streaming
    )
  })

  // An answer given to the end drawn early would settle nothing on the page,
  // which would offer it again.
  it('leaves an approval that waits to the whole conversation, not its end drawn early', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    host.state.detail = detail({
      status: 'awaiting_approval',
      history: [
        { kind: 'user', text: 'run the tests' },
        { kind: 'assistant', text: 'Running them now.' },
      ],
      approvals: [
        { id: 'ap-1', kind: 'confirm', createdAt: '2026-11-13T10:00:00Z' },
      ],
    })
    let arrive = () => {}
    const rest = new Promise<void>(resolve => {
      arrive = resolve
    })
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = () => ({
      body: host.state.detail,
      rest,
    })
    const waits = (open: Open) =>
      conversation(open).all.flatMap(m =>
        (m.parts ?? []).filter(part => part.kind === 'approval')
      )
    const open = openSession(host)
    await waitFor(() => expect(conversation(open).endOnly).toBe(true))
    expect(conversation(open).all.length).toBeGreaterThan(0)
    expect(waits(open)).toEqual([])
    expect(open.hook.result.current.composer.composer.disabled).toBe(true)

    arrive()
    await waitFor(() => expect(conversation(open).transcript).not.toBeNull())
    expect(waits(open)).toMatchObject([{ id: 'ap-1' }])
  })

  it('shows what the feed streams in the transcript', async () => {
    const open = await opened(openSession(hostApi()))
    frames(
      { seq: 1, type: 'user_message', content: 'hi', turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Hello', turnId: 't1' }
    )
    expect(conversation(open).messages.map(m => m.content)).toEqual(['hi'])
    expect(conversation(open).transcript?.streaming?.parts).toMatchObject([
      { kind: 'text', text: 'Hello' },
    ])
    expect(conversation(open).all).toHaveLength(2)
    expect(conversation(open).cursor()).toBe(2)
  })

  it("keeps the state a frame says, and puts the session's new name in the listing", async () => {
    const host = hostApi()
    host.state.detail = detail({ addDirs: [{ path: '/data/shared' }] })
    const open = await opened(openSession(host))
    expect(conversation(open).addDirs).toEqual([{ path: '/data/shared' }])

    frames({
      seq: 1,
      type: 'state',
      state: { model: 'm', name: 'Renamed', autoName: '' },
    })
    expect(conversation(open).liveState?.model).toBe('m')
    expect(conversation(open).session?.name).toBe('Renamed')
    // A state frame without directories has none.
    expect(conversation(open).addDirs).toBeUndefined()
  })

  it("shows the fetch's context until a state frame says its own", async () => {
    const host = hostApi()
    const context = { tokens: 174_000, limit: 200_000, compactAt: 160_000 }
    host.state.detail = detail({ context })
    const open = await opened(openSession(host))
    expect(conversation(open).context).toEqual(context)

    const compacted = { ...context, tokens: 12_000 }
    frames({ seq: 1, type: 'state', state: { model: 'm', context: compacted } })
    expect(conversation(open).context).toEqual(compacted)
  })

  // Frames applied together are not drawn between, so the second is judged against what the first made of the listing.
  it('puts a name back when frames applied together rename the session and take that back', async () => {
    const open = await opened(openSession(hostApi()))
    frames(
      {
        seq: 1,
        type: 'state',
        state: { model: 'm', name: 'Renamed', autoName: '' },
      },
      {
        seq: 2,
        type: 'state',
        state: { model: 'm', name: 'Fix the tests', autoName: '' },
      }
    )
    expect(conversation(open).session?.name).toBe('Fix the tests')
  })

  it('shows the session a clear elsewhere started, saying so', async () => {
    const open = await opened(openSession(hostApi()))
    frames({ seq: 1, type: 'cleared', newId: 's2' })
    expect(open.notify).toHaveBeenCalledWith(
      'The session was cleared; showing the new session.'
    )
    expect(open.onCleared).toHaveBeenCalledWith('s2')
  })

  it('says what the machine notices, until it is dismissed', async () => {
    const open = await opened(openSession(hostApi()))
    frames({ seq: 0, type: 'warning', content: 'Disk is nearly full' })
    expect(conversation(open).notice).toEqual({
      text: 'Disk is nearly full',
      warn: true,
    })
    act(() => conversation(open).dismissNotice())
    expect(conversation(open).notice).toBeNull()
  })

  it('reads the session again when the feed says its history changed', async () => {
    const host = hostApi()
    await opened(openSession(host))
    const reads = () =>
      host.calls.filter(c => c.path === '/api/code/machines/m1/sessions/s1')
        .length
    const before = reads()
    frames({ seq: 1, type: 'history_changed' })
    await waitFor(() => expect(reads()).toBe(before + 1))
  })

  it('shows the copy a shared store now lists in its place', async () => {
    const host = hostApi()
    host.state.machine = machine({ storeId: 'store' })
    host.state.others = [machine({ id: 'm2', storeId: 'store' })]
    host.state.sessions = [session({ machineId: 'm2' })]
    const open = openSession(host)
    await waitFor(() =>
      expect(open.onMoved).toHaveBeenCalledWith(
        expect.objectContaining({ machineId: 'm2', id: 's1' })
      )
    )
  })
})

// A change to the list discards a read of it still in flight, and a working session's state frames outpace the read.
describe('usePwCodeConversation while its session works', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('keeps showing what the listing reads while state frames that rename nothing arrive', async () => {
    const host = hostApi()
    let reads = 0
    host.state.routes['GET /api/code/sessions'] = () => {
      reads += 1
      const preview = `read ${reads}`
      return new Promise(resolve => {
        setTimeout(
          () =>
            resolve({
              body: {
                machines: [machine()],
                sessions: [session({ preview })],
              },
            }),
          300
        )
      })
    }
    const open = openSession(host)
    await act(() => vi.advanceTimersByTimeAsync(500))
    act(() => lastSocket().open())
    expect(conversation(open).session?.preview).toBe('read 1')

    for (let seq = 1; seq <= 120; seq++) {
      frames({
        seq,
        type: 'state',
        state: { model: 'm', name: 'Fix the tests', autoName: '' },
      })
      await act(() => vi.advanceTimersByTimeAsync(100))
    }
    expect(reads).toBeGreaterThan(1)
    expect(conversation(open).session?.preview).toBe(`read ${reads}`)
  })
})

describe('usePwCodeConversation approvals', () => {
  const approval = {
    seq: 1,
    type: 'approval_request',
    approval: {
      id: 'ap-1',
      kind: 'confirm',
      createdAt: '2026-11-13T10:00:00Z',
    },
  }
  const answered = '/api/code/machines/m1/sessions/s1/approvals/ap-1'

  it('answers an approval and stops waiting on it', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    frames(approval)
    expect(open.hook.result.current.composer.status).toBe('awaiting_approval')

    await act(() =>
      conversation(open).answerApproval('ap-1', {
        kind: 'confirm',
        allowed: true,
      })
    )
    expect(host.posts(answered)).toHaveLength(1)
    expect(open.hook.result.current.composer.status).not.toBe(
      'awaiting_approval'
    )
  })

  it('says why the machine refused an answer, and keeps waiting', async () => {
    const host = hostApi()
    host.state.routes[`POST ${answered}`] = {
      status: 409,
      body: { code: 'agents_approval_gone' },
    }
    const open = await opened(openSession(host))
    frames(approval)
    await act(() =>
      conversation(open).answerApproval('ap-1', {
        kind: 'confirm',
        allowed: true,
      })
    )
    expect(conversation(open).notice?.text).toBe(
      'refused: agents_approval_gone'
    )
    expect(open.hook.result.current.composer.status).toBe('awaiting_approval')
  })

  it('says so when an answer never reaches the machine, and keeps waiting', async () => {
    const host = hostApi()
    host.state.routes[`POST ${answered}`] = () => {
      throw new TypeError('Failed to fetch')
    }
    const open = await opened(openSession(host))
    frames(approval)
    await act(() =>
      conversation(open).answerApproval('ap-1', {
        kind: 'confirm',
        allowed: true,
      })
    )
    expect(conversation(open).notice).toMatchObject({
      text: 'refused: TypeError: Failed to fetch',
      warn: true,
    })
    expect(open.hook.result.current.composer.status).toBe('awaiting_approval')
  })
})

describe('usePwCodeConversation queued messages', () => {
  const withdraw = '/api/code/machines/m1/sessions/s1/queued/t2'

  async function queueOne(host: ReturnType<typeof hostApi>) {
    host.state.routes['POST /api/code/machines/m1/sessions/s1/messages'] = {
      body: { turnId: 't2', queued: true },
    }
    const open = await opened(openSession(host))
    frames({ seq: 1, type: 'turn_start', turnId: 't1' })
    await act(async () => {
      await conversation(open).deliver('after this', { steer: false })
    })
    const [queued] = conversation(open).queued
    return { open, id: queued?.id ?? '' }
  }

  it('waits for the reply, and can be taken back', async () => {
    const host = hostApi()
    const { open, id } = await queueOne(host)
    expect(conversation(open).queueDelivery(id)).toBe('afterReply')
    expect(conversation(open).canRemoveQueued(id)).toBe(true)

    await act(() => conversation(open).removeQueued(id))
    expect(
      host.calls.filter(c => c.method === 'DELETE' && c.path === withdraw)
    ).toHaveLength(1)
    expect(conversation(open).queued).toEqual([])
  })

  it('says why it could not be taken back', async () => {
    const host = hostApi()
    host.state.routes[`DELETE ${withdraw}`] = {
      status: 409,
      body: { code: 'agents_turn_started' },
    }
    const { open, id } = await queueOne(host)
    await act(() => conversation(open).removeQueued(id))
    expect(conversation(open).notice?.text).toBe('refused: agents_turn_started')
  })

  it('goes into the running turn when it was steered', async () => {
    const host = hostApi()
    host.state.routes['POST /api/code/machines/m1/sessions/s1/direction'] = {
      body: { delivered: true },
    }
    const open = await opened(openSession(host))
    frames({ seq: 1, type: 'turn_start', turnId: 't1' })
    await act(async () => {
      await conversation(open).deliver('also this', {})
    })
    const [steered] = conversation(open).queued
    expect(conversation(open).queueDelivery(steered?.id ?? '')).toBe('nextStep')
  })

  it('takes back a steered message by the note the machine named it, until the model reads it', async () => {
    const host = hostApi()
    const take = 'POST /api/code/machines/m1/sessions/s1/direction/withdraw'
    host.state.routes['POST /api/code/machines/m1/sessions/s1/direction'] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[take] = { body: { withdrawn: ['note-1'] } }
    const open = await opened(openSession(host))
    frames({ seq: 1, type: 'turn_start', turnId: 't1' })
    await act(async () => {
      await conversation(open).deliver('also this', {})
      await conversation(open).deliver('and this', {})
    })
    const [first, second] = conversation(open).queued
    expect(conversation(open).canRemoveQueued(first?.id ?? '')).toBe(true)

    await act(() => conversation(open).removeQueued(first?.id ?? ''))
    expect(
      host.calls.filter(c => `${c.method} ${c.path}` === take).map(c => c.body)
    ).toEqual([{ ids: ['note-1'] }])
    expect(conversation(open).queued.map(m => m.content)).toEqual(['and this'])

    host.state.routes[take] = { body: { withdrawn: [] } }
    await act(() => conversation(open).removeQueued(second?.id ?? ''))
    expect(conversation(open).notice?.text).toBe(
      "The agent already read this message, so it can't be taken back."
    )
  })
})

describe('usePwCodeConversation and its background commands', () => {
  const shells = '/api/code/machines/m1/sessions/s1/shells'
  const checks = {
    id: 'bash-4',
    command: 'gh pr checks 25180 --watch',
    started: '2026-12-11T19:38:23Z',
  }
  const turnEnd = { durationMs: 1000, endedAt: '2026-12-11T19:38:41Z' }

  it('lists them, reads them again when a state frame moves their count, and notes them on the last turn’s line while it is idle', async () => {
    const host = hostApi()
    let listed = [checks]
    host.state.routes[`GET ${shells}`] = () => ({ body: { shells: listed } })
    host.state.detail = detail({
      history: [
        { kind: 'user', text: 'merge it once CI passes' },
        { kind: 'assistant', text: 'Waiting for the last CI check.' },
        { kind: 'turn_end', turnEnd },
      ],
    })
    const open = await opened(openSession(host))
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === shells).length
    const line = () => conversation(open).messages.at(-1)?.parts?.at(-1)
    await waitFor(() => expect(conversation(open).shells).toEqual([checks]))
    expect(line()).toMatchObject({
      text: expect.stringMatching(/ · 1 shell still running$/),
    })
    expect(conversation(open).all.at(-1)).toBe(
      conversation(open).messages.at(-1)
    )

    // A frame whose count the list held already says asks for nothing, nor does one moving only what else the session reports.
    frames({
      seq: 1,
      type: 'state',
      state: { model: 'm', backgroundShells: 1 },
    })
    frames({
      seq: 2,
      type: 'state',
      state: { model: 'm', backgroundShells: 1, inputTokens: 900 },
    })
    await new Promise(resolve => setTimeout(resolve, 50))
    expect(reads()).toBe(1)

    // The turn the command's end wakes is under way, so the line it left is no longer the latest word.
    frames({ seq: 3, type: 'turn_start', turnId: 't2' })
    expect(line()).toMatchObject({
      text: expect.not.stringMatching(/still running/),
    })
    listed = []
    frames({ seq: 4, type: 'state', state: { model: 'm' } })
    await waitFor(() => expect(conversation(open).shells).toEqual([]))
    expect(reads()).toBe(2)
  })

  it('stops one and reads the list again, saying nothing of one that ended meanwhile', async () => {
    const host = hostApi()
    host.state.routes[`POST ${shells}/bash-2/stop`] = {
      status: 409,
      body: { code: 'conflict' },
    }
    host.state.routes[`POST ${shells}/bash-3/stop`] = {
      status: 502,
      body: { code: 'agents_machine_unreachable' },
    }
    const open = await opened(openSession(host))
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === shells).length
    await waitFor(() => expect(reads()).toBe(1))

    await act(() => conversation(open).stopShell('bash-4'))
    expect(host.posts(`${shells}/bash-4/stop`)).toHaveLength(1)
    await waitFor(() => expect(reads()).toBe(2))
    await act(() => conversation(open).stopShell('bash-2'))
    expect(conversation(open).notice).toBeNull()
    await act(() => conversation(open).stopShell('bash-3'))
    expect(conversation(open).notice?.text).toBe(
      'refused: agents_machine_unreachable'
    )
  })
})

describe('usePwCodeConversation and its subagents', () => {
  it('hands every frame to a subagent view until it leaves', async () => {
    const open = await opened(openSession(hostApi()))
    const seen: number[] = []
    let leave = () => {}
    act(() => {
      leave = conversation(open).subscribe(ev => seen.push(ev.seq))
    })
    frames({ seq: 1, type: 'chunk', content: 'x', id: 'task-1' })
    leave()
    frames({ seq: 2, type: 'chunk', content: 'y', id: 'task-1' })
    expect(seen).toEqual([1])
  })

  it('asks for them again when the feed says one started, or at the first frame of a turn prompted on one', async () => {
    const host = hostApi()
    await opened(openSession(host))
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === subagents).length
    await waitFor(() => expect(reads()).toBe(1))
    frames({ seq: 1, type: 'subagent_start', id: 'task-2' })
    await waitFor(() => expect(reads()).toBe(2))

    await new Promise(resolve => setTimeout(resolve, 1100))
    frames(
      { seq: 2, type: 'chunk', id: 'task-1', turnId: 'c9', content: 'x' },
      { seq: 3, type: 'chunk', id: 'task-1', turnId: 'c9', content: 'y' }
    )
    await waitFor(() => expect(reads()).toBe(3))
    await new Promise(resolve => setTimeout(resolve, 1100))
    expect(reads()).toBe(3)
  })

  it('reads none while the session runs in piko elsewhere', async () => {
    const host = hostApi()
    host.state.detail = detail({ status: 'live_elsewhere' })
    const open = openSession(host)
    await waitFor(() => expect(conversation(open).detail).toBeDefined())
    expect(host.calls.some(c => c.path === subagents)).toBe(false)
  })

  it('reads the main conversation as running from its turn’s start to its end', async () => {
    const open = await opened(openSession(hostApi()))
    expect(conversation(open).mainState).toBe('idle')
    frames({ seq: 1, type: 'turn_start', turnId: 't1' })
    expect(conversation(open).mainState).toBe('running')
    frames(
      { seq: 2, type: 'chunk', id: 'task-1', content: 'x' },
      { seq: 3, type: 'done', id: 'task-1' },
      { seq: 4, type: 'error', content: 'ambient' }
    )
    expect(conversation(open).mainState).toBe('running')
    frames({ seq: 5, type: 'done', turnId: 't1' })
    expect(conversation(open).mainState).toBe('idle')
  })

  it('takes the detail’s word on the main conversation after a gap in the feed', async () => {
    const open = await opened(openSession(hostApi()))
    frames({ seq: 1, type: 'turn_start', turnId: 't1' })
    frames({ seq: 9, type: 'replay_truncated' })
    expect(conversation(open).mainState).toBe('idle')
  })

  it('reads the main conversation as idle while only a subagent waits on an approval', async () => {
    const open = await opened(openSession(hostApi()))
    frames({
      seq: 1,
      type: 'approval_request',
      approval: {
        id: 'ap-1',
        kind: 'confirm',
        createdAt: '2026-11-13T10:00:00Z',
        agent: 'Map ingress routes',
        subagentId: 'task-1',
      },
    })
    expect(conversation(open).mainState).toBe('idle')
    frames({
      seq: 2,
      type: 'approval_request',
      approval: {
        id: 'ap-2',
        kind: 'confirm',
        createdAt: '2026-11-13T10:00:00Z',
      },
    })
    expect(conversation(open).mainState).toBe('approval')
  })

  it('stops one subagent or all of them, saying why the machine refused', async () => {
    const host = hostApi()
    host.state.routes[`POST ${subagents}/stop-all`] = {
      status: 409,
      body: { code: 'agents_session_busy' },
    }
    const open = await opened(openSession(host))
    await act(() => conversation(open).stopSubagent('task-1'))
    expect(host.posts(`${subagents}/task-1/stop`)).toHaveLength(1)
    expect(conversation(open).notice).toBeNull()

    await act(() => conversation(open).stopAllSubagents())
    expect(conversation(open).notice?.text).toBe('refused: agents_session_busy')
  })

  it('takes a subagent off the list and reads the list again, saying why the machine refused', async () => {
    const host = hostApi()
    host.state.routes[`POST ${subagents}/task-2/dismiss`] = {
      status: 422,
      body: { code: 'agents_subagent_dismiss_unsupported' },
    }
    const open = await opened(openSession(host))
    const lists = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === subagents).length
    const before = lists()

    let taken = false
    await act(async () => {
      taken = await conversation(open).dismissSubagent('task-1')
    })
    expect(taken).toBe(true)
    expect(host.posts(`${subagents}/task-1/dismiss`)).toHaveLength(1)
    await waitFor(() => expect(lists()).toBeGreaterThan(before))
    expect(conversation(open).notice).toBeNull()

    await act(async () => {
      taken = await conversation(open).dismissSubagent('task-2')
    })
    expect(taken).toBe(false)
    expect(conversation(open).notice?.text).toBe(
      'refused: agents_subagent_dismiss_unsupported'
    )
  })

  it('shows the main conversation once the agent in view is taken off the list', async () => {
    const host = hostApi()
    host.state.routes[`POST ${subagents}/task-2/dismiss`] = {
      status: 422,
      body: { code: 'agents_subagent_dismiss_unsupported' },
    }
    const open = await opened(openSession(host))
    const showMain = vi.fn()
    const { result, rerender } = dismissing(open, showMain)

    let taken = false
    await act(async () => {
      taken = await result.current('task-1')
    })
    expect(taken).toBe(true)
    expect(showMain).toHaveBeenCalledTimes(1)

    rerender({ viewing: 'task-2' })
    await act(async () => {
      taken = await result.current('task-2')
    })
    expect(taken).toBe(false)
    expect(showMain).toHaveBeenCalledTimes(1)

    rerender({ viewing: null })
    await act(async () => {
      await result.current('task-3')
    })
    expect(showMain).toHaveBeenCalledTimes(1)
  })

  it('stays on the agent the reader opened while a removal was on its way', async () => {
    const open = await opened(openSession(hostApi()))
    const showMain = vi.fn()
    const { result, rerender } = dismissing(open, showMain)

    let removal: Promise<boolean> = Promise.resolve(false)
    act(() => {
      removal = result.current('task-1')
    })
    rerender({ viewing: 'task-3' })
    await act(async () => {
      await removal
    })
    expect(await removal).toBe(true)
    expect(showMain).not.toHaveBeenCalled()
  })

  it('leaves the reader where they went once they have left the session before a removal finished', async () => {
    const open = await opened(openSession(hostApi()))
    const showMain = vi.fn()
    const { result, unmount } = dismissing(open, showMain)

    let removal: Promise<boolean> = Promise.resolve(false)
    act(() => {
      removal = result.current('task-1')
    })
    unmount()
    await act(async () => {
      await removal
    })
    expect(await removal).toBe(true)
    expect(showMain).not.toHaveBeenCalled()
  })

  it('still shows the main conversation under StrictMode, which mounts twice', async () => {
    const open = await opened(openSession(hostApi()))
    const showMain = vi.fn()
    const { result } = renderHook(
      () =>
        useDismissSubagent(conversation(open), { viewing: 'task-1', showMain }),
      { wrapper: StrictMode }
    )

    await act(async () => {
      await result.current('task-1')
    })
    expect(showMain).toHaveBeenCalledTimes(1)
  })
})

describe('usePwCodeConversation drawing the reply apart', () => {
  const said = (open: Open) =>
    conversation(open)
      .streamingStore.getSnapshot()
      ?.parts?.map(p => (p.kind === 'text' ? p.text : ''))
      .join('')
  const replying = async (
    options: { replyApart?: boolean } = { replyApart: true }
  ) => {
    const counted = { renders: 0 }
    const open = await opened(
      openSession(hostApi(), {
        ...options,
        onRender: () => {
          counted.renders += 1
        },
      })
    )
    frames(
      { seq: 1, type: 'user_message', content: 'hi', turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Hel', turnId: 't1' }
    )
    return { open, counted }
  }

  it('hands each frame of what the reply says to its store, and draws the page only as the turn moves', async () => {
    const { open, counted } = await replying()
    expect(said(open)).toBe('Hel')
    expect(open.hook.result.current.composer.turn.running).toBe(true)
    const notified = vi.fn()
    conversation(open).streamingStore.subscribe(notified)
    let drawn = counted.renders

    frames({ seq: 3, type: 'chunk', content: 'lo', turnId: 't1' })
    expect(counted.renders).toBe(drawn)

    // A thought starting is timed from there, which the page shows.
    frames({
      seq: 4,
      type: 'reasoning',
      content: 'Which greeting?',
      turnId: 't1',
    })
    expect(counted.renders).toBeGreaterThan(drawn)
    drawn = counted.renders
    frames({ seq: 5, type: 'reasoning', content: ' This one.', turnId: 't1' })

    expect(counted.renders).toBe(drawn)
    expect(notified).toHaveBeenCalledTimes(3)
    expect(
      conversation(open).streamingStore.getSnapshot()?.parts
    ).toMatchObject([
      { kind: 'text', text: 'Hello' },
      { kind: 'reasoning', text: 'Which greeting? This one.' },
    ])
    expect(conversation(open).cursor()).toBe(5)
  })

  it('still draws the page for a call, an approval, a subagent and the turn’s end', async () => {
    const host = hostApi()
    const counted = { renders: 0 }
    const open = await opened(
      openSession(host, {
        replyApart: true,
        onRender: () => {
          counted.renders += 1
        },
      })
    )
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === subagents).length
    await waitFor(() => expect(reads()).toBe(1))
    frames(
      { seq: 1, type: 'user_message', content: 'hi', turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Running it', turnId: 't1' }
    )

    let drawn = counted.renders
    frames({
      seq: 3,
      type: 'tool_start',
      name: 'Bash',
      callId: 'c1',
      args: '{"command":"make"}',
      turnId: 't1',
    })
    expect(counted.renders).toBeGreaterThan(drawn)
    expect(bashRunning(conversation(open).transcript)).toBe(true)

    drawn = counted.renders
    frames({
      seq: 4,
      type: 'approval_request',
      approval: {
        id: 'ap-1',
        kind: 'confirm',
        createdAt: '2026-11-13T10:00:00Z',
      },
      turnId: 't1',
    })
    expect(counted.renders).toBeGreaterThan(drawn)
    expect(conversation(open).mainState).toBe('approval')

    frames({ seq: 5, type: 'subagent_start', id: 'task-2', turnId: 't1' })
    await waitFor(() => expect(reads()).toBe(2))

    frames({
      seq: 6,
      type: 'done',
      turnId: 't1',
      turnEnd: { durationMs: 1000, endedAt: '2026-11-23T10:00:00Z' },
    })
    expect(open.hook.result.current.composer.turn.running).toBe(false)
    expect(conversation(open).mainState).toBe('idle')
    expect(conversation(open).transcript?.turnEndSeq).toBe(6)
    expect(said(open)).toBe(undefined)
    expect(
      conversation(open)
        .messages.at(-1)
        ?.parts?.some(p => p.kind === 'text' && p.text === 'Running it')
    ).toBe(true)
  })

  it('holds what streams in a hidden tab, then hands it to the store without drawing the page', async () => {
    const { open, counted } = await replying()
    const drawn = counted.renders

    act(() => {
      lastSocket().message(
        JSON.stringify({ seq: 3, type: 'chunk', content: 'lo', turnId: 't1' })
      )
    })
    expect(said(open)).toBe('Hel')
    await act(() => new Promise(resolve => setTimeout(resolve, 1100)))

    expect(said(open)).toBe('Hello')
    expect(counted.renders).toBe(drawn)
  })

  it('hands on the reply in flight of the end drawn early, then the whole conversation’s, saying so', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    host.state.detail = detail({
      status: 'running',
      turnId: 't1',
      history: [
        ...Array.from({ length: 203 }, (_, i) => ({
          kind: 'user' as const,
          text: `ask ${i}`,
        })),
        { kind: 'assistant', text: 'Checking.' },
      ],
    })
    let arrive = () => {}
    const rest = new Promise<void>(resolve => {
      arrive = resolve
    })
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = () => ({
      body: host.state.detail,
      rest,
    })
    const open = openSession(host, { replyApart: true })
    await waitFor(() => expect(conversation(open).endOnly).toBe(true))
    const store = conversation(open).streamingStore
    const early = store.getSnapshot()
    expect(early).toBe(conversation(open).streaming)
    expect(early?.parts?.[0]).toMatchObject({ text: 'Checking.' })
    // What the row that subscribed reads each time it is told.
    const seen: unknown[] = []
    store.subscribe(() => seen.push(store.getSnapshot()))

    arrive()
    await waitFor(() => expect(conversation(open).endOnly).toBe(false))
    expect(conversation(open).streamingStore).toBe(store)
    expect(store.getSnapshot()?.id).toBe(early?.id)
    expect(seen.at(-1)).toBe(conversation(open).transcript?.streaming)
  })

  it('draws the page for every frame without it, and keeps the store current too', async () => {
    const { open, counted } = await replying({})
    const drawn = counted.renders

    frames({ seq: 3, type: 'chunk', content: 'lo', turnId: 't1' })

    expect(counted.renders).toBeGreaterThan(drawn)
    expect(conversation(open).transcript?.streaming?.parts).toMatchObject([
      { kind: 'text', text: 'Hello' },
    ])
    expect(said(open)).toBe('Hello')
  })

  it('leaves the page as it was between turns for each frame of a subagent’s reply', async () => {
    const host = hostApi()
    const counted = { renders: 0 }
    const open = await opened(
      openSession(host, {
        replyApart: true,
        onRender: () => {
          counted.renders += 1
        },
      })
    )
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === subagents).length
    await waitFor(() => expect(reads()).toBe(1))
    const childFrame = (seq: number, content: string) => ({
      seq,
      type: 'chunk',
      content,
      id: 'task-1',
      turnId: 'c1',
    })
    // Its first frame says a turn started on it, so the list of them is read again.
    frames(childFrame(1, 'Reading'))
    await waitFor(() => expect(reads()).toBe(2))
    const drawn = counted.renders

    frames(childFrame(2, ' the'), childFrame(3, ' routes'))

    expect(counted.renders).toBe(drawn)
    expect(conversation(open).cursor()).toBe(3)
    expect(conversation(open).mainState).toBe('idle')
  })

  it('draws a recap written between turns, while no reply streams', async () => {
    const open = await opened(openSession(hostApi(), { replyApart: true }))
    frames(
      { seq: 1, type: 'user_message', content: 'hi', turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Hello', turnId: 't1' },
      { seq: 3, type: 'done', turnId: 't1' }
    )
    expect(said(open)).toBeUndefined()

    frames({ seq: 4, type: 'recap', content: 'You asked for a greeting.' })

    // A line between turns goes on the reply before it, as a read of the history draws it.
    expect(conversation(open).messages.at(-1)?.parts).toMatchObject([
      { kind: 'text', text: 'Hello' },
      { kind: 'notice', text: 'Recap: You asked for a greeting.' },
    ])
  })

  it('draws a background subagent ending on its card from an earlier turn, while a reply streams', async () => {
    const open = await opened(openSession(hostApi(), { replyApart: true }))
    const card = () =>
      conversation(open)
        .messages.flatMap(m => m.parts ?? [])
        .find(p => p.kind === 'subagent' && p.id === 'task-2')
    frames(
      { seq: 1, type: 'user_message', content: 'map it', turnId: 't1' },
      {
        seq: 2,
        type: 'subagent_start',
        id: 'task-2',
        name: 'Map ingress routes',
        background: true,
        turnId: 't1',
      },
      { seq: 3, type: 'done', turnId: 't1' },
      { seq: 4, type: 'user_message', content: 'and the tests', turnId: 't2' },
      { seq: 5, type: 'chunk', content: 'Checking', turnId: 't2' }
    )
    expect(card()).toMatchObject({ status: 'running' })
    const reply = conversation(open).streamingStore.getSnapshot()

    frames({
      seq: 6,
      type: 'subagent_end',
      id: 'task-2',
      result: 'Mapped 240 routes',
    })

    expect(card()).toMatchObject({
      status: 'done',
      summary: 'Mapped 240 routes',
    })
    expect(conversation(open).streamingStore.getSnapshot()).toBe(reply)
  })
})
