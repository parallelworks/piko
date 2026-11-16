// @vitest-environment jsdom
import { act, waitFor } from '@testing-library/react'
import en from '../locales/en/agents.json'
import { lastSocket } from '../test/fakeSocket'
import { switcherAgent } from './agentSwitcher'
import { promptHistory } from './useComposer'
import {
  frames,
  hostApi,
  machine,
  openSubagent,
  opened,
  subagentDetail,
} from '../test/sessionHost'

type Open = ReturnType<typeof openSubagent>

const sub = '/api/code/machines/m1/sessions/s1/subagents/task-1'
const view = (open: Open) => open.hook.result.current.subagent

async function shown(host: ReturnType<typeof hostApi>) {
  const open = await opened(openSubagent(host))
  await waitFor(() => expect(view(open).composer.disabled).toBe(false))
  return open
}

async function send(open: Open, text: string) {
  let accepted: boolean | undefined
  await act(async () => {
    accepted = await view(open).send(text)
  })
  return accepted
}

describe('usePwCodeSubagent', () => {
  it('shows the task it was given, and offers to message it by name', async () => {
    const open = await shown(hostApi())
    expect(view(open).messages.map(m => m.content)).toEqual(['Map the routes'])
    expect(view(open).composer).toMatchObject({
      placeholder: 'Message explore',
      hint: '',
      locked: false,
    })
  })

  it('starts a turn on an idle subagent with what is sent', async () => {
    const host = hostApi()
    host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
    const open = await shown(host)
    expect(await send(open, 'Now check the tests')).toBe(true)
    expect(host.posts(`${sub}/messages`)[0]?.body).toEqual({
      text: 'Now check the tests',
    })
    expect(host.posts('/api/code/machines/m1/sessions/s1/messages')).toEqual([])
    expect(open.onSent).toHaveBeenCalled()
    expect(view(open).running).toBe(true)
    expect(view(open).composer.hint).toBe(en.switcher.steerHint)
  })

  it('shows a subagent as running as soon as it takes a message, before its list says so', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      startedAt: '2026-11-13T10:00:00Z',
      endedAt: '2026-11-13T10:01:00Z',
      usage: { latestInputTokens: 900, outputTokens: 100 },
    })
    host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
    const open = await shown(host)
    expect(view(open).agent).toMatchObject({
      id: 'task-1',
      status: 'done',
      endedAt: '2026-11-13T10:01:00Z',
      tokens: 1000,
    })
    await send(open, 'Now check the tests')
    expect(view(open).agent).toMatchObject({
      status: 'running',
      endedAt: undefined,
    })
  })

  it('reads the subagent from its row in the list once it has one', async () => {
    const listed = switcherAgent({
      id: 'task-1',
      agentType: 'default',
      description: 'Map ingress routes',
      status: 'running',
      current: true,
    })
    const open = await opened(openSubagent(hostApi(), listed))
    await waitFor(() => expect(view(open).composer.disabled).toBe(false))
    expect(view(open).agent).toBe(listed)
    expect(view(open).composer.placeholder).toBe('Message Task')
  })

  it('runs as its row in the list says while its own read is under way', async () => {
    const host = hostApi()
    host.state.routes[`GET ${sub}`] = () => new Promise(() => {})
    const listed = switcherAgent({
      id: 'task-1',
      agentType: 'explore',
      description: 'Map ingress routes',
      status: 'running',
      current: true,
      startedAt: '2026-11-13T10:00:00Z',
    })
    const open = await opened(openSubagent(host, listed))
    expect(view(open).transcript).toBeNull()
    expect(view(open).running).toBe(true)
    expect(view(open).activity?.startedAt).toBe('2026-11-13T10:00:00Z')
    expect(view(open).composer).toMatchObject({
      hint: en.switcher.steerHint,
      disabled: true,
    })
  })

  it('hands a running subagent what is sent as direction', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = { body: { delivered: true } }
    const open = await shown(host)
    expect(await send(open, 'Skip the vendored code')).toBe(true)
    expect(host.posts(`${sub}/direction`)[0]?.body).toEqual({
      text: 'Skip the vendored code',
    })
    expect(host.posts(`${sub}/messages`)).toEqual([])
  })

  it('never runs a direction twice when no answer came back', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    const open = await shown(host)
    expect(await send(open, 'Skip the vendored code')).toBe(false)
    expect(host.posts(`${sub}/messages`)).toEqual([])
    expect(view(open).notice).toBe(en.detail.steerUncertain)
  })

  it('takes back a direction its model has not read, and says when it already has', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[`POST ${sub}/direction/withdraw`] = {
      body: { withdrawn: ['note-1'] },
    }
    const open = await shown(host)
    await send(open, 'Skip the vendored code')
    await send(open, 'And the generated code')
    const [first, second] = view(open).queued
    expect(view(open).canRemoveQueued(first?.id ?? '')).toBe(true)

    await act(() => view(open).removeQueued(first?.id ?? ''))
    expect(host.posts(`${sub}/direction/withdraw`)[0]?.body).toEqual({
      ids: ['note-1'],
    })
    expect(view(open).queued.map(m => m.content)).toEqual([
      'And the generated code',
    ])

    host.state.routes[`POST ${sub}/direction/withdraw`] = {
      body: { withdrawn: [] },
    }
    await act(() => view(open).removeQueued(second?.id ?? ''))
    expect(view(open).notice).toBe(en.detail.steerAlreadyRead)
  })

  it('says why the subagent refused a message', async () => {
    const host = hostApi()
    host.state.routes[`POST ${sub}/messages`] = {
      status: 409,
      body: { code: 'agents_subagent_gone' },
    }
    const open = await shown(host)
    expect(await send(open, 'hello')).toBe(false)
    expect(view(open).notice).toBe('refused: agents_subagent_gone')
    expect(open.onSent).not.toHaveBeenCalled()
    act(() => view(open).dismissNotice())
    expect(view(open).notice).toBeNull()
  })

  it('leaves commands and ! to the main conversation', async () => {
    const host = hostApi()
    const open = await shown(host)
    const before = host.calls.filter(c => c.method === 'POST').length
    expect(await send(open, '/clear')).toBe(false)
    expect(await send(open, '!ls')).toBe(false)
    expect(host.calls.filter(c => c.method === 'POST')).toHaveLength(before)
    expect(view(open).notice).toBe(en.switcher.commandsOnMain)
  })

  it('stops the subagent in view, not the session, and lets go when the machine gives no answer', async () => {
    const host = hostApi()
    host.state.routes[`POST ${sub}/stop`] = () => {
      throw new TypeError('Failed to fetch')
    }
    const open = await shown(host)
    await act(() => view(open).turn.stop())
    expect(host.posts(`${sub}/stop`)).toHaveLength(1)
    expect(host.posts('/api/code/machines/m1/sessions/s1/stop')).toEqual([])
    expect(view(open).turn.stopping).toBe(false)
    expect(view(open).notice).toBe('refused: TypeError: Failed to fetch')
  })

  it('reads its history again when the feed says its task moved on', async () => {
    const host = hostApi()
    await shown(host)
    const reads = () =>
      host.calls.filter(c => c.method === 'GET' && c.path === sub).length
    const before = reads()
    frames({
      seq: 6,
      type: 'subagent_action',
      id: 'task-1',
      content: 'ReadFile',
    })
    await waitFor(() => expect(reads()).toBe(before + 1))
  })

  it('answers its approval, locking the composer until then', async () => {
    const host = hostApi()
    const open = await shown(host)
    frames({
      seq: 6,
      type: 'approval_request',
      approval: {
        id: 'ap-1',
        kind: 'confirm',
        createdAt: '2026-11-13T10:00:00Z',
        subagentId: 'task-1',
      },
    })
    expect(view(open).composer).toMatchObject({
      locked: true,
      placeholder: en.detail.composerAwaiting,
    })
    await act(() =>
      view(open).answerApproval('ap-1', { kind: 'confirm', allowed: true })
    )
    expect(
      host.posts('/api/code/machines/m1/sessions/s1/approvals/ap-1')
    ).toHaveLength(1)
    expect(view(open).composer.locked).toBe(false)
  })

  it('waits for its first read, then shows it', async () => {
    const open = openSubagent(hostApi())
    expect(view(open).loading).toBe(true)
    expect(view(open).failed).toBeNull()
    await waitFor(() => expect(view(open).loading).toBe(false))
    expect(view(open).failed).toBeNull()
  })

  it('says why it never loaded by its code alone', async () => {
    const host = hostApi()
    host.state.routes[`GET ${sub}`] = {
      status: 404,
      body: {
        status: 404,
        code: 'agents_subagent_gone',
        message: 'task-1 not in the store',
      },
    }
    const open = openSubagent(host)
    await waitFor(() =>
      expect(view(open).failed).toEqual({
        message: 'refused: agents_subagent_gone',
      })
    )
    expect(view(open).loading).toBe(false)
  })

  it('leaves a read that failed with nothing known to the host’s own line', async () => {
    const host = hostApi()
    host.state.routes[`GET ${sub}`] = { status: 500, body: 'went away' }
    const open = openSubagent(host)
    await waitFor(() =>
      expect(view(open).failed).toEqual({ message: undefined })
    )
  })

  it('names who wrote each message once the main conversation wrote one', async () => {
    const open = await shown(hostApi())
    expect(view(open).showAuthor).toBe(true)

    const host = hostApi()
    host.state.subagent = subagentDetail({
      history: [{ kind: 'user', text: 'Map the routes' }],
    })
    expect(view(await shown(host)).showAuthor).toBe(false)
  })

  it('takes what is queued into its next step, never after a reply', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = { body: { delivered: true } }
    const open = await shown(host)
    await send(open, 'Skip the vendored code')
    const [queued] = view(open).queued
    expect(queued?.content).toBe('Skip the vendored code')
    expect(view(open).queueDelivery(queued?.id ?? '')).toBe('nextStep')
  })

  it('says how long its turn has run and what it has used', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    const open = await shown(host)
    frames({
      seq: 6,
      type: 'state',
      state: {
        model: 'sonnet',
        subagentUsage: { 'task-1': { inputTokens: 1200, outputTokens: 300 } },
      },
    })
    expect(view(open).activity).toEqual({
      kind: 'working',
      startedAt: '2026-11-13T10:00:00Z',
      inputTokens: 1200,
      outputTokens: 300,
      word: undefined,
    })
  })

  it('keeps its draft under its own key, apart from the main conversation’s', async () => {
    const open = await shown(hostApi())
    expect(view(open).draftKey).toBe('agents:s1:task-1')
  })

  it('keeps its sent prompts under its own history, apart from the main conversation’s', async () => {
    const open = await shown(hostApi())
    const history = promptHistory('carol', {
      id: view(open).historyId,
      messages: [],
    })
    expect(history.name).toBe('agents:carol:s1:task-1')
    expect(history.name).not.toBe(
      promptHistory('carol', { id: 's1', messages: [] }).name
    )
  })

  it('names the model it runs on as the session names it, or by its id until then', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({ model: 'claude-code/haiku' })
    const open = await shown(host)
    expect(view(open)).toMatchObject({
      model: 'claude-code/haiku',
      modelLabel: 'haiku',
    })
    frames({
      seq: 6,
      type: 'state',
      state: {
        model: 'sonnet',
        modelNames: { 'claude-code/haiku': 'Haiku 4.5' },
      },
    })
    expect(view(open).modelLabel).toBe('Haiku 4.5')
  })

  it('names no model before it is read', async () => {
    const host = hostApi()
    host.state.routes[`GET ${sub}`] = () => new Promise(() => {})
    const open = await opened(openSubagent(host))
    expect(view(open)).toMatchObject({ model: '', modelLabel: '' })
  })

  it('shows no activity while it rests', async () => {
    const open = await shown(hostApi())
    expect(view(open).activity).toBeNull()
  })

  it('locks its composer with the session’s when nothing can reach the session', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'unreachable' })
    const open = openSubagent(host)
    await waitFor(() => expect(view(open).transcript).not.toBeNull())
    expect(view(open).composer).toMatchObject({
      locked: true,
      disabled: true,
      placeholder:
        'Workstation is unreachable, so messages cannot be delivered',
    })
    expect(view(open).turn.running).toBe(false)
    expect(view(open).activity).toBeNull()
    act(() => lastSocket().open())
    expect(view(open).composer.locked).toBe(false)
  })
})
