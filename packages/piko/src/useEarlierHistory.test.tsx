// @vitest-environment jsdom
import { act, waitFor } from '@testing-library/react'
import type { PagedHistory } from '../test/fakeApi'
import {
  detail,
  frames,
  hostApi,
  openSession,
  opened,
  png,
} from '../test/sessionHost'
import type { PwCodeHistoryItem } from './types'

type Open = ReturnType<typeof openSession>

const conversation = (open: Open) => open.hook.result.current.conversation
const ids = (open: Open) => conversation(open).messages.map(m => m.id)
const SESSION = '/api/code/machines/m1/sessions/s1'

/** Turns of one prompt and one answer: a prompt at each even index. */
const talk = (n: number): PwCodeHistoryItem[] =>
  Array.from({ length: n }, (_, i) =>
    i % 2
      ? { kind: 'assistant', text: `answer ${i}` }
      : { kind: 'user', text: `ask ${i}` }
  )

function pagedHost(history: PwCodeHistoryItem[], paged: PagedHistory) {
  const host = hostApi({ transcriptEndFirst: true, paged })
  host.state.detail = detail({ history })
  const asked = (route: string) =>
    host.calls.filter(c => c.path === `${SESSION}/${route}`).map(c => c.query)
  return { host, asked }
}

describe('a long session read from its end', () => {
  it('draws only the end, then each page above it as the reader scrolls up, keeping every row it drew', async () => {
    const { host, asked } = pagedHost(talk(14), { tail: 4, page: 3 })
    let release = () => {}
    host.state.routes[`GET ${SESSION}`] = async call => {
      if (call.query['before'] !== undefined) {
        await new Promise<void>(resolve => {
          release = resolve
        })
      }
      return { body: host.state.detail }
    }
    const open = await opened(openSession(host))
    expect(ids(open)).toEqual(['h-u-10', 'h-a-11', 'h-u-12', 'h-a-13'])
    expect(asked('transcript')).toEqual([{ tail: '200', older: 'omit' }])
    const drawn = conversation(open).messages

    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() =>
      expect(conversation(open).earlier.loadingStart).toBe(true)
    )
    await act(async () => release())
    await waitFor(() => expect(ids(open)).toHaveLength(7))
    expect(conversation(open).earlier.loadingStart).toBe(false)
    expect(ids(open).slice(0, 3)).toEqual(['h-a-7', 'h-u-8', 'h-a-9'])
    drawn.forEach((m, i) => expect(conversation(open).messages[3 + i]).toBe(m))
    expect(asked('history')).toEqual([{ before: '10', prefix: 'e0:10' }])
  })

  it('names the rows of each page by the replies their items name, the half of a reply above a page start apart, and by place where an older pw named none', async () => {
    const asked = (i: number): PwCodeHistoryItem => ({
      kind: 'user',
      text: `ask ${i}`,
      messageId: `msg_${i}`,
      replyId: `msg_${i}`,
    })
    const answered = (i: number, reply: number): PwCodeHistoryItem => ({
      kind: 'assistant',
      text: `answer ${i}`,
      replyId: `msg_${reply}`,
    })
    const history: PwCodeHistoryItem[] = [
      ...talk(2),
      asked(2),
      answered(3, 2),
      answered(4, 2),
      asked(5),
      answered(6, 5),
      answered(7, 5),
    ]
    const { host } = pagedHost(history, { tail: 4, page: 3 })
    const open = await opened(openSession(host))
    expect(ids(open)).toEqual(['a:msg_2', 'u:msg_5', 'a:msg_5'])
    const end = conversation(open).messages

    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(6))
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(7))
    expect(ids(open)).toEqual([
      'h-u-0',
      'h-a-1',
      'u:msg_2',
      'a:msg_2~',
      'a:msg_2',
      'u:msg_5',
      'a:msg_5',
    ])
    end.forEach((m, i) => expect(conversation(open).messages[4 + i]).toBe(m))
  })

  it('reads the end again from where it starts after a gap in the feed, keeping the pages above it', async () => {
    const { host, asked } = pagedHost(talk(14), { tail: 4, page: 3 })
    const open = await opened(openSession(host))
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(7))
    const page = conversation(open).messages.slice(0, 3)

    host.state.detail = detail({ history: talk(16), lastSeq: 9 })
    frames({ seq: 9, type: 'replay_truncated' })
    await waitFor(() => expect(asked('transcript')).toHaveLength(2))
    expect(asked('transcript')[1]).toMatchObject({ since: '10' })
    await waitFor(() => expect(ids(open)).toHaveLength(9))
    expect(ids(open)).toEqual([
      'h-a-7',
      'h-u-8',
      'h-a-9',
      'h-u-10',
      'h-a-11',
      'h-u-12',
      'h-a-13',
      'h-u-14',
      'h-a-15',
    ])
    page.forEach((m, i) => expect(conversation(open).messages[i]).toBe(m))
  })

  it('reads the end anew, letting go of the pages, once a page says the history was rewritten, then reads on above it', async () => {
    const paged = { tail: 4, page: 3, epoch: 0 }
    const { host, asked } = pagedHost(talk(14), paged)
    const open = await opened(openSession(host))
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(7))

    paged.epoch = 1
    host.state.detail = detail({ history: talk(12) })
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(asked('transcript')).toHaveLength(2))
    expect(asked('transcript')[1]).not.toHaveProperty('since')
    await waitFor(() =>
      expect(ids(open)).toEqual([
        'h-a-5',
        'h-u-6',
        'h-a-7',
        'h-u-8',
        'h-a-9',
        'h-u-10',
        'h-a-11',
      ])
    )
    expect(conversation(open).earlier.loadingStart).toBe(false)
    expect(asked('history').at(-1)).toEqual({ before: '8', prefix: 'e1:8' })
  })

  // The view asks again only once its first message changes, and the end read again can start with the same one.
  it('reads on above the end read again after a rewrite, though it starts where the end did', async () => {
    const paged = { tail: 4, page: 3, epoch: 0 }
    const { host, asked } = pagedHost(talk(14), paged)
    const open = await opened(openSession(host))

    paged.epoch = 1
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(7))
    expect(ids(open).slice(0, 3)).toEqual(['h-a-7', 'h-u-8', 'h-a-9'])
    expect(asked('history')).toEqual([
      { before: '10', prefix: 'e0:10' },
      { before: '10', prefix: 'e1:10' },
    ])
    expect(conversation(open).earlier.loadingStart).toBe(false)
  })

  it('says why the end could not be read again after a rewrite, and reads it and the page above when asked', async () => {
    const paged = { tail: 4, page: 3, epoch: 0 }
    const { host, asked } = pagedHost(talk(14), paged)
    let endFails = false
    host.state.routes[`GET ${SESSION}`] = call =>
      call.query['older'] === 'omit' && endFails
        ? { status: 502, body: { code: 'machine_unreachable' } }
        : { body: host.state.detail }
    const open = await opened(openSession(host))

    paged.epoch = 1
    endFails = true
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() =>
      expect(conversation(open).earlier.failed).toMatchObject({
        code: 'machine_unreachable',
      })
    )
    expect(conversation(open).earlier.loadingStart).toBe(false)
    expect(ids(open)).toEqual(['h-u-10', 'h-a-11', 'h-u-12', 'h-a-13'])

    endFails = false
    act(() => conversation(open).earlier.retry())
    expect(conversation(open).earlier.failed).toBeNull()
    expect(conversation(open).earlier.loadingStart).toBe(true)
    await waitFor(() => expect(ids(open)).toHaveLength(7))
    expect(ids(open).slice(0, 3)).toEqual(['h-a-7', 'h-u-8', 'h-a-9'])
    expect(asked('transcript')).toHaveLength(3)
    expect(conversation(open).earlier.loadingStart).toBe(false)
  })

  it('lets go of the pages when the end is read again from somewhere else', async () => {
    const { host, asked } = pagedHost(talk(14), { tail: 4, page: 3 })
    const open = await opened(openSession(host))
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(7))

    host.state.detail = detail({ history: talk(40), lastSeq: 9 })
    frames({ seq: 9, type: 'replay_truncated' })
    await waitFor(() => expect(asked('transcript')).toHaveLength(2))
    await waitFor(() =>
      expect(ids(open)).toEqual(['h-u-36', 'h-a-37', 'h-u-38', 'h-a-39'])
    )
  })

  it('draws a page that arrives after many frames above the reply streaming, and leaves it and the feed’s place be', async () => {
    const { host, asked } = pagedHost(talk(14), { tail: 4, page: 3 })
    host.state.detail = detail({
      history: talk(14),
      status: 'running',
      turnId: 't1',
      lastSeq: 2,
    })
    const open = await opened(openSession(host))
    frames(
      { seq: 3, type: 'user_message', content: 'more', turnId: 't2' },
      ...Array.from({ length: 300 }, (_, i) => ({
        seq: 4 + i,
        type: 'chunk',
        content: '.',
        turnId: 't2',
      }))
    )
    const before = conversation(open).transcript
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(conversation(open).transcript?.start).toBe(7))
    const after = conversation(open).transcript
    expect(after?.streaming).toBe(before?.streaming)
    expect(after?.cursor).toBe(303)
    expect(after?.messages.slice(3)).toEqual(before?.messages)
    expect(asked('transcript')).toHaveLength(1)
  })

  it('takes what the end says came before it: the prompt it answers, the task list, the prompts typed and the images numbered', async () => {
    const history: PwCodeHistoryItem[] = [
      ...talk(14).slice(0, 3),
      {
        kind: 'tool_call',
        toolName: 'TodoWrite',
        toolArgs: '{"todos":[{"content":"Map routes","status":"in_progress"}]}',
      },
      { kind: 'tool_result', text: 'ok' },
      ...talk(14).slice(5),
    ]
    const { host } = pagedHost(history, { tail: 3, page: 3 })
    host.state.detail = detail({
      history,
      earlier: {
        prompt: 'ask 10',
        prompts: ['ask 0', 'ask 2', 'ask 6', 'ask 8', 'ask 10'],
        todoArgs: '{"todos":[{"content":"Map routes","status":"in_progress"}]}',
        imageSeq: 7,
      },
    })
    const open = await opened(openSession(host))
    expect(ids(open)).toEqual(['h-a-11', 'h-u-12', 'h-a-13'])
    expect(conversation(open).earlier.earlierPrompt).toBe('ask 10')
    expect(conversation(open).transcript?.todos).toEqual([
      { content: 'Map routes', status: 'in_progress' },
    ])
    const typed = ['ask 0', 'ask 2', 'ask 6', 'ask 8', 'ask 10', 'ask 12']
    expect(conversation(open).typed).toEqual(typed)

    act(() => open.hook.result.current.images.add([png()]))
    expect(open.hook.result.current.images.images[0]?.placeholder).toBe(
      '[Image #8]'
    )

    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)[0]).toBe('h-u-8'))
    // The page holds the prompt the turn starts with, which is now drawn.
    expect(conversation(open).earlier.earlierPrompt).toBeUndefined()
    expect(conversation(open).typed).toEqual(typed)
  })

  it('keeps the earlier prompt over a page that holds a turn’s end but no prompt, as a background agent’s result wakes the session', async () => {
    const history: PwCodeHistoryItem[] = [
      { kind: 'user', text: 'go' },
      { kind: 'assistant', text: 'started an agent' },
      { kind: 'assistant', text: 'waiting on it' },
      {
        kind: 'turn_end',
        turnEnd: {
          durationMs: 1000,
          endedAt: '2026-12-17T12:00:00Z',
          pendingAgents: 1,
        },
      },
      { kind: 'notice', text: 'the agent finished' },
      { kind: 'assistant', text: 'picking it up' },
      { kind: 'assistant', text: 'still going' },
      { kind: 'assistant', text: 'done' },
    ]
    const { host } = pagedHost(history, { tail: 3, page: 3 })
    host.state.detail = detail({ history, earlier: { prompt: 'go' } })
    const open = await opened(openSession(host))
    expect(conversation(open).transcript?.start).toBe(5)
    expect(conversation(open).earlier.earlierPrompt).toBe('go')

    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(conversation(open).transcript?.start).toBe(2))
    expect(conversation(open).earlier.earlierPrompt).toBe('go')

    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(conversation(open).transcript?.start).toBe(0))
    expect(conversation(open).earlier.earlierPrompt).toBeUndefined()
  })

  describe('once a page read holds a prompt partway down', () => {
    const history: PwCodeHistoryItem[] = [
      { kind: 'user', text: 'first' },
      ...Array.from({ length: 6 }, (_, i) => ({
        kind: 'assistant' as const,
        text: `first step ${i}`,
      })),
      { kind: 'user', text: 'second' },
      ...Array.from({ length: 4 }, (_, i) => ({
        kind: 'assistant' as const,
        text: `second step ${i}`,
      })),
    ]
    const openedAt = async (tail: number, paged?: Partial<PagedHistory>) => {
      const { host } = pagedHost(history, { tail, page: 4, ...paged })
      const start = history.length - tail
      host.state.detail = detail({
        history,
        earlier: history[start]?.kind === 'user' ? {} : { prompt: 'second' },
      })
      const open = await opened(openSession(host))
      expect(conversation(open).transcript?.start).toBe(start)
      return open
    }
    const readTo = async (open: Open, start: number) => {
      act(() => conversation(open).earlier.onReachStart?.())
      await waitFor(() =>
        expect(conversation(open).transcript?.start).toBe(start)
      )
    }

    it('gives the prompt before that page, for the messages above the one it holds', async () => {
      const open = await openedAt(2)
      expect(conversation(open).earlier.earlierPrompt).toBe('second')

      await readTo(open, 6)
      expect(conversation(open).earlier.earlierPrompt).toBe('first')
      await readTo(open, 2)
      expect(conversation(open).earlier.earlierPrompt).toBe('first')
      await readTo(open, 0)
      expect(conversation(open).earlier.earlierPrompt).toBeUndefined()
    })

    it('gives it when the end read opens on a prompt of its own', async () => {
      const open = await openedAt(5)
      expect(conversation(open).earlier.earlierPrompt).toBeUndefined()

      await readTo(open, 3)
      expect(conversation(open).earlier.earlierPrompt).toBe('first')
    })

    it('gives none from a machine whose pages do not say, rather than the wrong one', async () => {
      const open = await openedAt(2, { withoutPrompts: true })
      await readTo(open, 6)
      expect(conversation(open).earlier.earlierPrompt).toBeUndefined()
    })
  })

  it('reads back to the start of a reply that began above what it holds, for copying it whole', async () => {
    const calls = Array.from({ length: 5 }, (_, i) => [
      { kind: 'assistant' as const, text: `step ${i}` },
      {
        kind: 'tool_call' as const,
        toolName: 'Bash',
        toolArgs: '{}',
        callId: `c${i}`,
      },
      { kind: 'tool_result' as const, text: 'ok' },
    ]).flat()
    const history: PwCodeHistoryItem[] = [
      { kind: 'user', text: 'go' },
      ...calls,
      { kind: 'assistant', text: 'Done.' },
    ]
    const { host, asked } = pagedHost(history, { tail: 3, page: 4 })
    const open = await opened(openSession(host))
    const [last] = conversation(open).messages.slice(-1)
    expect(last?.continues).toBe(true)

    let messages: Awaited<
      ReturnType<
        NonNullable<
          ReturnType<typeof conversation>['earlier']['loadReplyStart']
        >
      >
    > = []
    await act(async () => {
      messages =
        (await conversation(open).earlier.loadReplyStart?.(last?.id ?? '')) ??
        []
    })
    expect(messages[0]?.id).toBe('h-u-0')
    expect(messages[1]).toMatchObject({ id: 'h-a-1' })
    expect(messages[1]?.continues).toBeUndefined()
    const said = messages
      .slice(1)
      .flatMap(m =>
        (m.parts ?? []).flatMap(p => (p.kind === 'text' ? [p.text] : []))
      )
    expect(said).toEqual([
      'step 0',
      'step 1',
      'step 2',
      'step 3',
      'step 4',
      'Done.',
    ])
    expect(asked('history').length).toBeGreaterThan(1)
  })

  it('reads back to the newest earlier match a find asks for, and says once none can be left', async () => {
    const history = talk(14)
    history[1] = { kind: 'assistant', text: 'the needle' }
    const { host, asked } = pagedHost(history, { tail: 4, page: 3 })
    const open = await opened(openSession(host))
    let more: boolean | undefined
    await act(async () => {
      more = await conversation(open).earlier.findEarlier?.(
        'needle',
        new AbortController().signal
      )
    })
    expect(more).toBe(false)
    expect(ids(open)[0]).toBe('h-a-1')
    expect(asked('search')).toEqual([
      { q: 'needle', before: '10', prefix: 'e0:10' },
    ])
  })

  it('shows why a page could not be read, and reads it again when asked', async () => {
    const { host } = pagedHost(talk(14), { tail: 4, page: 3 })
    let refuse = true
    host.state.routes[`GET ${SESSION}`] = call =>
      call.query['before'] !== undefined && refuse
        ? { status: 502, body: { code: 'machine_unreachable' } }
        : { body: host.state.detail }
    const open = await opened(openSession(host))
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() =>
      expect(conversation(open).earlier.failed).toMatchObject({
        code: 'machine_unreachable',
      })
    )
    expect(conversation(open).earlier.loadingStart).toBe(false)

    refuse = false
    act(() => conversation(open).earlier.retry())
    expect(conversation(open).earlier.failed).toBeNull()
    await waitFor(() => expect(ids(open)).toHaveLength(7))
  })

  // The view asks again only once its first message changes.
  it('reads past a page that draws nothing to one that does', async () => {
    const history: PwCodeHistoryItem[] = [
      ...talk(2),
      { kind: 'recap', text: '' },
      { kind: 'recap', text: '' },
      { kind: 'recap', text: '' },
      ...talk(4).map((item, i) => ({ ...item, text: `later ${i}` })),
    ]
    const { host, asked } = pagedHost(history, { tail: 4, page: 3 })
    const open = await opened(openSession(host))
    expect(ids(open)).toEqual(['h-u-5', 'h-a-6', 'h-u-7', 'h-a-8'])
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)[0]).toBe('h-u-0'))
    expect(asked('history')).toHaveLength(2)
  })

  it('reads back from a turn still running that is longer than the end read, to the prompt it answers', async () => {
    const work = Array.from({ length: 12 }, (_, i) => [
      { kind: 'assistant' as const, text: `step ${i}` },
      {
        kind: 'tool_call' as const,
        toolName: 'Bash',
        toolArgs: '{}',
        callId: `c${i}`,
      },
      { kind: 'tool_result' as const, text: 'ok' },
    ]).flat()
    const history: PwCodeHistoryItem[] = [
      ...talk(2),
      { kind: 'user', text: 'go' },
      ...work,
    ]
    const { host } = pagedHost(history, { tail: 4, page: 6 })
    host.state.detail = detail({
      history,
      status: 'running',
      turnId: 't1',
      lastSeq: 2,
    })
    const open = await opened(openSession(host))
    // The end read is all the reply still being written: no message of its own.
    expect(ids(open)).toEqual([])
    const reply = conversation(open).transcript?.streaming
    expect(reply?.continues).toBe(true)

    // As the view asks, once for each first message it is given.
    for (let asked = 0; conversation(open).earlier.onReachStart; asked++) {
      expect(asked).toBeLessThan(10)
      const was = ids(open)[0]
      act(() => conversation(open).earlier.onReachStart?.())
      await waitFor(() => {
        expect(conversation(open).earlier.loadingStart).toBe(false)
        expect(ids(open)[0]).not.toBe(was)
      })
    }
    expect(ids(open).slice(0, 3)).toEqual(['h-u-0', 'h-a-1', 'h-u-2'])
    expect(conversation(open).transcript?.streaming).toBe(reply)
    expect(conversation(open).earlier.earlierPrompt).toBeUndefined()
  })

  it('stops asking for pages once it holds the session’s first message', async () => {
    const { host } = pagedHost(talk(8), { tail: 4, page: 4 })
    const open = await opened(openSession(host))
    expect(conversation(open).earlier.onReachStart).toBeDefined()
    act(() => conversation(open).earlier.onReachStart?.())
    await waitFor(() => expect(ids(open)).toHaveLength(8))
    expect(conversation(open).earlier.onReachStart).toBeUndefined()
    expect(conversation(open).earlier.findEarlier).toBeUndefined()
    expect(conversation(open).earlier.loadReplyStart).toBeUndefined()
  })

  // Machines are updated long after the platform is.
  it('reads a session whole from a machine that sends it so, with nothing to page', async () => {
    const host = hostApi({ transcriptEndFirst: true })
    host.state.detail = detail({ history: talk(240) })
    const open = await opened(openSession(host))
    expect(conversation(open).messages).toHaveLength(240)
    expect(conversation(open).earlier).toMatchObject({
      onReachStart: undefined,
      findEarlier: undefined,
      loadReplyStart: undefined,
      earlierPrompt: undefined,
    })
    expect(conversation(open).typed).toHaveLength(120)
  })
})
