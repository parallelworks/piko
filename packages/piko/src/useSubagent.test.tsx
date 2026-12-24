// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import en from '../locales/en/agents.json'
import { heldAnswers } from '../test/fakeApi'
import { lastSocket } from '../test/fakeSocket'
import { switcherAgent } from './agentSwitcher'
import { promptHistory } from './useComposer'
import {
  describeError,
  detail,
  frames,
  hostApi,
  intlWrapper,
  machine,
  openSession,
  openSubagent,
  opened,
  png,
  subagentDetail,
} from '../test/sessionHost'
import { usePwCodeSubagent } from './useSubagent'

type Open = ReturnType<typeof openSubagent>

const sub = '/api/code/machines/m1/sessions/s1/subagents/task-1'
const view = (open: Open) => open.hook.result.current.subagent

async function shown(
  host: ReturnType<typeof hostApi>,
  options?: Parameters<typeof openSubagent>[2]
) {
  const open = await opened(openSubagent(host, undefined, options))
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
  afterEach(() => vi.useRealTimers())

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

  it('keeps the composer open while the subagent takes a direction', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = held.answer
    const open = await shown(host)
    let sent: Promise<boolean>
    await act(async () => {
      sent = view(open).send('also check the tests')
    })
    expect(held.held).toHaveLength(1)
    expect(view(open).composer.disabled).toBe(false)
    await act(async () => {
      held.release({ body: { delivered: true, id: 'note' } })
      expect(await sent).toBe(true)
    })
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

  it.each([
    ['a message', 'messages', 'done'],
    ['a direction', 'direction', 'running'],
  ] as const)(
    'sends %s that got no answer again under the same name',
    async (_case, route, status) => {
      const host = hostApi()
      host.state.machine = machine({ sendIds: true })
      host.state.subagent = subagentDetail({
        status,
        ...(status === 'running' && { startedAt: '2026-11-13T10:00:00Z' }),
      })
      let tries = 0
      host.state.routes[`POST ${sub}/${route}`] = () => {
        tries += 1
        return tries === 1
          ? { status: 504, body: { code: 'upstream_no_answer' } }
          : { body: { delivered: true, id: 'note-1', turnId: 't1' } }
      }
      const open = await shown(host)
      expect(await send(open, 'Skip the vendored code')).toBe(true)
      const names = host
        .posts(`${sub}/${route}`)
        .map(call => (call.body as { sendId?: string }).sendId)
      expect(names).toHaveLength(2)
      expect(names[0]).toBeTruthy()
      expect(names[1]).toBe(names[0])
      expect(view(open).notice).toBeNull()
    }
  )

  it('has its running work read a direction now, asking the subagent and not the session', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await shown(host)
    expect(view(open).sendNow.available).toBe(false)
    await act(() =>
      view(open).send('Skip the vendored code', undefined, { now: true })
    )
    await waitFor(() =>
      expect(host.posts(`${sub}/direction/now`)).toHaveLength(1)
    )
    expect(view(open).sendNow.available).toBe(true)
    expect(
      host.posts('/api/code/machines/m1/sessions/s1/direction/now')
    ).toEqual([])

    expect(view(open).sendNow.sending).toBe(true)
    await act(() => view(open).sendNow.send())
    expect(host.posts(`${sub}/direction/now`)).toHaveLength(1)
    await act(async () => {
      frames({
        seq: 6,
        type: 'subagent_user_note',
        id: 'task-1',
        content: 'Skip the vendored code',
      })
    })
    expect(view(open).sendNow.sending).toBe(false)
  })

  it.each([true, false])(
    'does not count another window’s same-text read again on refresh (receipt first: %s)',
    async receiptFirst => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.subagent = subagentDetail({
        status: 'running',
        startedAt: '2026-11-13T10:00:00Z',
      })
      host.state.routes[`POST ${sub}/direction`] = held.answer
      const open = await shown(host)
      const content = 'Check the routes'
      await act(async () => {
        void view(open).send(content, undefined, { now: true })
      })
      const deliver = () =>
        act(async () => held.release({ body: { delivered: true, id: 'mine' } }))
      if (receiptFirst) {
        await deliver()
      }
      host.state.subagent = {
        ...host.state.subagent,
        lastSeq: 7,
        history: [{ kind: 'user', text: content }],
      }
      const note = { type: 'subagent_user_note', id: 'task-1', content }
      frames({ ...note, seq: 6, noteId: 'other' })
      await waitFor(() => expect(view(open).transcript?.cursor).toBe(7))
      if (!receiptFirst) {
        await deliver()
      }
      expect(host.posts(`${sub}/direction/now`)).toHaveLength(1)
      expect(view(open).sendNow.sending).toBe(true)
      await act(async () => frames({ ...note, seq: 8, noteId: 'mine' }))
      expect(view(open).sendNow.sending).toBe(false)
    }
  )

  it('stops sending when another window takes back this subagent’s direction', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await shown(host)
    expect(await send(open, 'Check the routes')).toBe(true)
    await act(() => view(open).sendNow.send())
    const withdrawn = { type: 'user_note_withdrawn', noteId: 'note-1' }
    frames({ ...withdrawn, seq: 6, id: 'task-2' })
    expect(view(open).sendNow.sending).toBe(true)
    frames({ ...withdrawn, seq: 7, id: 'task-1' })
    expect(view(open).sendNow.sending).toBe(false)
    expect(view(open).queued).toEqual([])
  })

  it('settles a subagent withdrawal missed in a replay gap', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await shown(host)
    expect(await send(open, 'Check the routes')).toBe(true)
    await act(() => view(open).sendNow.send())
    expect(view(open).sendNow.sending).toBe(true)
    host.state.subagent = {
      ...host.state.subagent,
      lastSeq: 8,
      withdrawnNoteIds: ['note-1'],
    }
    frames({ seq: 7, type: 'replay_truncated' })
    await waitFor(() => expect(view(open).transcript?.cursor).toBe(8))
    expect(view(open).sendNow.sending).toBe(false)
    expect(view(open).queued).toEqual([])
  })

  it('settles a direction read in a replay gap only when history gains another copy', async () => {
    const host = hostApi()
    const text = 'Check the routes'
    const previous = { kind: 'user' as const, text }
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
      history: [previous],
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await shown(host)
    expect(await send(open, text)).toBe(true)
    await act(() => view(open).sendNow.send())
    vi.useFakeTimers()
    host.state.subagent = { ...host.state.subagent, lastSeq: 8 }
    frames({ seq: 7, type: 'replay_truncated' })
    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(view(open).transcript?.cursor).toBe(8)
    expect(view(open).sendNow.sending).toBe(true)
    host.state.subagent = {
      ...host.state.subagent,
      history: [previous, previous],
      lastSeq: 11,
    }
    frames({ seq: 10, type: 'replay_truncated' })
    // The subagent is read at most once a second.
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(view(open).transcript?.cursor).toBe(11)
    expect(view(open).sendNow.sending).toBe(false)
    expect(view(open).transcript?.steered).toEqual([])
    expect(view(open).messages.map(m => m.content)).toEqual([text, text])
    expect(await send(open, 'Now check the tests')).toBe(true)
    expect(view(open).sendNow.available).toBe(true)
    await act(() => view(open).sendNow.send())
    expect(host.posts(`${sub}/direction/now`)).toHaveLength(2)
  })

  it('keeps a delivery warning when asking for an earlier direction now', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await shown(host)
    expect(await send(open, 'Read the docs')).toBe(true)
    const held = heldAnswers()
    host.state.routes[`POST ${sub}/direction`] = held.answer
    await act(async () => {
      void view(open).send('Check the examples too')
    })
    await act(async () => {
      const now = view(open).sendNow.send()
      held.release({ status: 504, body: { code: 'upstream_no_answer' } })
      await now
    })
    expect(host.posts(`${sub}/direction/now`)).toHaveLength(1)
    expect(view(open).notice).toBe(en.detail.steerUncertain)
  })

  it('allows retry after identical refusals without sending the direction again', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({
      status: 'running',
      startedAt: '2026-11-13T10:00:00Z',
    })
    host.state.routes[`POST ${sub}/direction`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[`POST ${sub}/direction/now`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    const open = await shown(host)
    expect(await send(open, 'Skip the vendored code')).toBe(true)
    for (let attempt = 1; attempt <= 2; attempt++) {
      await act(() => view(open).sendNow.send())
      expect(host.posts(`${sub}/direction/now`)).toHaveLength(attempt)
      expect(view(open).notice).toBe('refused: forbidden')
      expect(view(open).sendNow.sending).toBe(false)
    }
    host.state.routes[`POST ${sub}/direction/now`] = { body: {} }
    await act(() => view(open).sendNow.send())
    expect(view(open).sendNow.sending).toBe(true)
    expect(view(open).notice).toBeNull()
    expect(host.posts(`${sub}/direction`)).toHaveLength(1)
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

  describe('with images', () => {
    const uploads = '/api/code/machines/m1/sessions/s1/images'
    const imageRef = (n: number) => ({
      placeholder: `[Image #${n}]`,
      path: `/cache/s1/image-${n}.png`,
      mime: 'image/png',
    })
    const images = (open: Open) => open.hook.result.current.subagentImages

    function withUploads(host: ReturnType<typeof hostApi>) {
      host.state.routes[`POST ${uploads}`] = call => ({
        body: {
          path: `/cache/s1/image-${(call.body as { seq: number }).seq}.png`,
        },
      })
      return host
    }

    async function pasted(open: Open, count = 1) {
      for (let i = 0; i < count; i++) {
        act(() => images(open).add([png()]))
      }
      await waitFor(() =>
        expect(images(open).images.every(i => i.saved)).toBe(true)
      )
    }

    it('sends a subagent a message with the images waiting to go with it', async () => {
      const host = withUploads(hostApi())
      host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, 'compare these')).toBe(true)
      expect(host.posts(`${sub}/messages`)[0]?.body).toEqual({
        text: 'compare these [Image #1]',
        images: [imageRef(1)],
      })
      expect(host.posts('/api/code/machines/m1/sessions/s1/messages')).toEqual(
        []
      )
      expect(images(open).images).toEqual([])
      expect(view(open).messages.map(m => m.content)).toContain(
        'compare these [Image #1]'
      )
    })

    it('sends an image with nothing typed', async () => {
      const host = withUploads(hostApi())
      host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, '')).toBe(true)
      expect(host.posts(`${sub}/messages`)[0]?.body).toEqual({
        text: '[Image #1]',
        images: [imageRef(1)],
      })
    })

    it('hands a running subagent its images with the direction', async () => {
      const host = withUploads(hostApi())
      host.state.subagent = subagentDetail({
        status: 'running',
        startedAt: '2026-11-13T10:00:00Z',
      })
      host.state.routes[`POST ${sub}/direction`] = { body: { delivered: true } }
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, 'match this')).toBe(true)
      expect(host.posts(`${sub}/direction`)[0]?.body).toEqual({
        text: 'match this [Image #1]',
        images: [imageRef(1)],
      })
    })

    it('hands back the images of a message the subagent refused', async () => {
      const host = withUploads(hostApi())
      host.state.routes[`POST ${sub}/messages`] = {
        status: 409,
        body: { code: 'agents_subagent_gone' },
      }
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, 'compare these')).toBe(false)
      expect(host.posts(`${sub}/messages`)[0]?.body).toMatchObject({
        images: [imageRef(1)],
      })
      expect(view(open).notice).toBe('refused: agents_subagent_gone')
      expect(images(open).images).toMatchObject([
        { placeholder: '[Image #1]', saved: true },
      ])
      expect(host.posts(uploads)).toHaveLength(1)
    })

    it('keeps its images for a command it leaves to the main conversation', async () => {
      const host = withUploads(hostApi())
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, '/clear')).toBe(false)
      expect(images(open).images.map(i => i.placeholder)).toEqual([
        '[Image #1]',
      ])
    })

    it('takes back a direction with its images as chips again', async () => {
      const host = withUploads(hostApi())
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
      await pasted(open)
      await send(open, 'match this')
      expect(host.posts(`${sub}/direction`)[0]?.body).toMatchObject({
        images: [imageRef(1)],
      })
      expect(images(open).images).toEqual([])
      let taken: { text: string }[] = []
      await act(async () => {
        taken = await view(open).recall.take()
      })
      expect(taken).toEqual([{ text: 'match this', pastes: undefined }])
      expect(images(open).images).toMatchObject([
        { placeholder: '[Image #1]', saved: true },
      ])
    })

    it('numbers its images past those it was sent before and the main conversation’s still waiting', async () => {
      const host = withUploads(hostApi())
      host.state.subagent = subagentDetail({
        history: [
          { kind: 'user', text: 'Map the routes' },
          { kind: 'user', text: 'and this [Image #2]' },
        ],
      })
      const open = await shown(host)
      act(() => open.hook.result.current.images.add([png()]))
      await pasted(open)
      expect(
        open.hook.result.current.images.images.map(i => i.placeholder)
      ).toEqual(['[Image #1]'])
      expect(images(open).images.map(i => i.placeholder)).toEqual([
        '[Image #3]',
      ])
      expect(
        host.posts(uploads).map(c => (c.body as { seq: number }).seq)
      ).toEqual([1, 3])
    })

    it("holds a failed message's images until the composer says it took the message", async () => {
      const host = withUploads(hostApi())
      host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
      const open = await shown(host)
      await pasted(open)
      expect(await send(open, 'compare these')).toBe(true)
      frames({
        seq: 6,
        type: 'error',
        id: 'task-1',
        content: 'the allocation ran out',
        turnId: 'c1',
      })
      await waitFor(() => expect(view(open).handedBackShown).toBe(true))

      let taken: { text: string; shown?: boolean | undefined }[] = []
      await act(async () => {
        taken = await view(open).recall.take()
      })
      expect(taken).toMatchObject([{ text: 'compare these', shown: true }])
      // Typed into meanwhile, the box can still let the message go.
      expect(images(open).images).toEqual([])

      act(() => view(open).recall.placed([]))
      expect(images(open).images).toEqual([])
      act(() => view(open).recall.placed(taken))
      expect(images(open).images).toMatchObject([
        { placeholder: '[Image #1]', saved: true },
      ])
    })

    it.each([
      ['fails after', false],
      ['failed before', true],
    ])(
      'keeps a message whose image %s its view closed for the next, telling the session',
      async (_, before) => {
        const host = hostApi()
        const held = heldAnswers()
        host.state.routes[`POST ${uploads}`] = held.answer
        const main = await opened(openSession(host))
        const open = await shown(host, { showsUnsent: true })
        act(() => images(open).add([png()]))
        await waitFor(() => expect(held.held).toHaveLength(1))
        await act(async () => {
          void view(open).send('compare these')
        })
        const fail = () =>
          act(async () =>
            held.release({ status: 409, body: { code: 'agents_session_busy' } })
          )
        if (before) {
          await fail()
        }
        open.leave()
        if (!before) {
          await fail()
        }
        expect(host.posts(`${sub}/messages`)).toEqual([])
        expect(main.hook.result.current.conversation.notice?.text).toBe(
          en.detail.subagentMessageUnsent
        )

        const again = await shown(host)
        await waitFor(() => expect(view(again).handedBack).toBe(1))
        expect(view(again).notice).toContain('agents_session_busy')
        let taken: { text: string }[] = []
        await act(async () => {
          taken = await view(again).recall.take()
        })
        expect(taken.map(m => m.text)).toEqual(['compare these'])
        expect(images(again).images.map(i => i.placeholder)).toEqual([
          '[Image #1]',
        ])
      }
    )

    it('numbers past the image of a message to it that came back with no view open', async () => {
      const host = withUploads(hostApi())
      host.state.routes[`POST ${sub}/messages`] = {
        status: 409,
        body: { code: 'agents_subagent_gone' },
      }
      const held = heldAnswers()
      host.state.routes[`POST ${uploads}`] = held.answer
      const open = await shown(host, { showsUnsent: true })
      act(() => images(open).add([png()]))
      await waitFor(() => expect(held.held).toHaveLength(1))
      await act(async () => {
        void view(open).send('compare these')
      })
      open.leave()
      await act(async () =>
        held.release({ body: { path: '/cache/s1/image-1.png' } })
      )
      await waitFor(() => expect(host.posts(`${sub}/messages`)).toHaveLength(1))
      const main = await opened(openSession(host))
      act(() => main.hook.result.current.images.add([png()]))
      expect(
        main.hook.result.current.images.images.map(i => i.placeholder)
      ).toEqual(['[Image #2]'])
    })

    it('shows a message while its image goes up, and sends it once saved', async () => {
      const host = hostApi()
      let give: (reply: { body: unknown }) => void = () => {}
      host.state.routes[`POST ${uploads}`] = () =>
        new Promise(resolve => {
          give = resolve
        })
      host.state.routes[`POST ${sub}/messages`] = { body: { turnId: 'c1' } }
      const open = await shown(host)
      act(() => images(open).add([png()]))
      let sent: Promise<boolean> = Promise.resolve(false)
      await act(async () => {
        sent = view(open).send('compare these')
      })
      const shownAs = view(open).messages.at(-1)
      expect(shownAs?.content).toBe('compare these [Image #1]')
      expect(shownAs?.attachments).toHaveLength(1)
      expect(view(open).composer.disabled).toBe(false)
      expect(view(open).activity?.word).toBe('Uploading the image')
      expect(host.posts(`${sub}/messages`)).toEqual([])
      await act(async () => {
        give({ body: { path: '/cache/s1/image-1.png' } })
        await sent
      })
      expect(view(open).messages.at(-1)?.id).toBe(shownAs?.id)
      expect(host.posts(`${sub}/messages`)[0]?.body).toMatchObject({
        images: [imageRef(1)],
      })
    })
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

  it('names Claude Code’s default before the session names it', async () => {
    const host = hostApi()
    host.state.subagent = subagentDetail({ model: 'claude-code/default' })
    const open = await shown(host)
    expect(view(open).modelLabel).toBe('Default (recommended)')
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

  describe('drawing its reply apart', () => {
    const said = (open: Open) =>
      view(open)
        .streamingStore.getSnapshot()
        ?.parts?.map(p => (p.kind === 'text' ? p.text : ''))
        .join('')
    const chunk = (seq: number, content: string) => ({
      seq,
      type: 'chunk',
      content,
      id: 'task-1',
      turnId: 'c1',
    })
    const replying = async (replyApart: boolean) => {
      const counted = { renders: 0 }
      const open = await opened(
        openSubagent(hostApi(), undefined, {
          replyApart,
          onRender: () => {
            counted.renders += 1
          },
        })
      )
      await waitFor(() => expect(view(open).composer.disabled).toBe(false))
      frames(
        { seq: 6, type: 'prompt_read', id: 'task-1', turnId: 'c1' },
        chunk(7, 'Reading')
      )
      return { open, counted }
    }

    it('hands each frame of what its reply says to its store, drawing neither it nor the main conversation', async () => {
      const { open, counted } = await replying(true)
      expect(said(open)).toBe('Reading')
      expect(view(open).turn.running).toBe(true)
      const notified = vi.fn()
      view(open).streamingStore.subscribe(notified)
      const drawn = counted.renders

      frames(chunk(8, ' the'))
      frames(chunk(9, ' routes'))

      expect(counted.renders).toBe(drawn)
      expect(notified).toHaveBeenCalledTimes(2)
      expect(said(open)).toBe('Reading the routes')
    })

    it('places the whole reply in its transcript once as its turn ends, and tells the store’s row it ended', async () => {
      const { open, counted } = await replying(true)
      frames(chunk(8, ' the'), chunk(9, ' routes'))
      const drawn = counted.renders
      const store = view(open).streamingStore
      const seen: unknown[] = []
      store.subscribe(() => seen.push(store.getSnapshot()))

      frames({
        seq: 10,
        type: 'done',
        content: 'Reading the routes',
        iters: 1,
        id: 'task-1',
        turnId: 'c1',
      })

      expect(counted.renders).toBeGreaterThan(drawn)
      expect(view(open).turn.running).toBe(false)
      expect(seen).toEqual([null])
      const replies = view(open).messages.filter(m =>
        m.parts?.some(p => p.kind === 'text' && p.text.includes('Reading'))
      )
      expect(replies).toHaveLength(1)
      expect(replies[0]?.parts).toContainEqual(
        expect.objectContaining({ kind: 'text', text: 'Reading the routes' })
      )
    })

    it('draws itself for every frame without it, and keeps the store current too', async () => {
      const { open, counted } = await replying(false)
      const drawn = counted.renders

      frames(chunk(8, ' the'))

      expect(counted.renders).toBeGreaterThan(drawn)
      expect(view(open).streaming?.parts).toMatchObject([
        { kind: 'text', text: 'Reading the' },
      ])
      expect(said(open)).toBe('Reading the')
    })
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

  // Opened by its link, a subagent is read with its session, before its view follows the session's feed.
  describe('a subagent read ahead', () => {
    const SUBAGENT_DETAIL =
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}'
    // Counted as each read is asked for, so a read the view's first one sets off is already counted once it shows.
    const subagentReads = (host: ReturnType<typeof hostApi>) => {
      const get = vi.spyOn(host.client, 'GET')
      return () =>
        get.mock.calls.filter(
          call => (call as unknown[])[0] === SUBAGENT_DETAIL
        ).length
    }

    it('shows what came before the session was read, when its view followed the feed before the session loaded', async () => {
      const host = hostApi()
      const sessionRead = heldAnswers()
      host.state.detail = detail({ lastSeq: 8 })
      host.state.routes['GET /api/code/machines/m1/sessions/s1'] =
        sessionRead.answer
      let answered = 0
      host.state.routes[`GET ${sub}`] = () => {
        answered += 1
        // Read first at 5; by 8, where the session's feed resumes, it had answered.
        return answered === 1
          ? { body: subagentDetail({ lastSeq: 5 }) }
          : {
              body: subagentDetail({
                lastSeq: 8,
                history: [
                  { kind: 'user', text: 'Map the routes', fromMain: true },
                  { kind: 'user', text: 'Skip the vendored code' },
                ],
              }),
            }
      }
      host.api.preloadSubagentDetail('m1', 's1', 'task-1')
      await waitFor(() => expect(answered).toBe(1))
      const open = openSubagent(host)
      sessionRead.release({ body: host.state.detail })
      await opened(open)
      await waitFor(() =>
        expect(view(open).messages.map(m => m.content)).toEqual([
          'Map the routes',
          'Skip the vendored code',
        ])
      )
      expect(answered).toBe(2)
    })

    async function followedLate(
      readAt: number,
      ...feed: Record<string, unknown>[]
    ) {
      const host = hostApi()
      const reads = subagentReads(host)
      host.state.detail = detail({ lastSeq: 5 })
      host.state.subagent = subagentDetail({ lastSeq: readAt })
      host.api.preloadSubagentDetail('m1', 's1', 'task-1')
      const main = await opened(openSession(host))
      frames(...feed)
      const { conversation } = main.hook.result.current
      const shownLate = renderHook(
        () =>
          usePwCodeSubagent({
            api: host.api,
            machine: 'm1',
            sessionId: 's1',
            subId: 'task-1',
            subagent: host.api.useSubagentDetail('m1', 's1', 'task-1'),
            listed: undefined,
            usage: undefined,
            subscribe: conversation.subscribe,
            subagentCursor: conversation.subagentCursor,
            loadPalette: async () => null,
            describeError,
            sessionLock: null,
            onSent: () => {},
          }),
        { wrapper: intlWrapper() }
      )
      await waitFor(() =>
        expect(shownLate.result.current.transcript).not.toBeNull()
      )
      return { conversation, reads }
    }
    const action = (seq: number, id: string) => ({
      seq,
      type: 'subagent_action',
      id,
      content: 'ReadFile',
    })

    it('reads it again when the feed handed out a frame of its own before its view followed it', async () => {
      const late = await followedLate(5, action(8, 'task-1'))
      await waitFor(() => expect(late.reads()).toBe(2))
    })

    it('reads it once when it covers what the feed handed out', async () => {
      const late = await followedLate(8, action(8, 'task-1'))
      expect(late.reads()).toBe(1)
    })

    it('reads it once when the feed handed out only frames of others since', async () => {
      const late = await followedLate(
        5,
        { seq: 6, type: 'chunk', content: 'Looking', turnId: 't1' },
        action(7, 'task-2'),
        { seq: 8, type: 'chunk', content: ' around', turnId: 't1' }
      )
      expect(late.conversation.cursor()).toBe(8)
      expect(late.reads()).toBe(1)
    })
  })
})
