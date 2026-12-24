// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import createClient from 'openapi-fetch'
import { fakeApi, type PagedHistory } from '../test/fakeApi'
import {
  frames,
  hostApi,
  openSubagent,
  opened,
  subagentDetail,
} from '../test/sessionHost'
import type { PwCodePaths } from './apiClient'
import { createTranscriptReads } from './transcriptRead'
import type { PwCodeHistoryItem } from './types'

const SUB = '/api/code/machines/m1/sessions/s1/subagents/task-1'

/** The task the main session gave, then turns of one answer and one prompt. */
const talk = (n: number): PwCodeHistoryItem[] =>
  Array.from({ length: n }, (_, i) =>
    i === 0
      ? { kind: 'user', text: 'the task', fromMain: true }
      : i % 2
        ? { kind: 'assistant', text: `answer ${i}` }
        : { kind: 'user', text: `ask ${i}` }
  )
const call = (callId: string): PwCodeHistoryItem => ({
  kind: 'tool_call',
  toolName: 'Bash',
  toolArgs: '{"command":"make"}',
  callId,
})
const result = (callId: string, text: string): PwCodeHistoryItem => ({
  kind: 'tool_result',
  callId,
  text,
})

/** A machine whose subagent's history the test sets, read directly. */
function machine(history: PwCodeHistoryItem[], paged?: PagedHistory) {
  const state = { history }
  const fake = fakeApi(
    () => ({ body: subagentDetail({ history: state.history }) }),
    paged
  )
  const reads = createTranscriptReads(fake.client, false)
  return {
    ...fake,
    state,
    reads,
    history: reads.history('m1', 's1', 'task-1'),
    read: (opening = false) =>
      reads.readSubagent('m1', 's1', 'task-1', opening, undefined),
    asked: () => fake.calls.filter(c => c.path === SUB).map(c => c.query),
  }
}

describe('a subagent read again as it runs', () => {
  it('is sent only what is recent, however long it has run, and keeps the start it was opened with', async () => {
    const paged = { tail: 4, page: 3 }
    const { read, state, asked, history } = machine(talk(3), paged)
    const opened = await read(true)
    expect(opened).not.toHaveProperty('historyStart')
    expect(opened.history).toEqual(talk(3))
    expect(asked()).toEqual([{ older: 'omit', tail: '200' }])

    for (let n = 4; n <= 60; n++) {
      state.history = talk(n)
      const detail = await read()
      expect(detail.history).toEqual(talk(n))
      expect(detail).not.toHaveProperty('historyStart')
      expect(asked().at(-1)).toEqual({
        older: 'omit',
        tail: '200',
        since: String(n - 2),
        prefix: `e0:${n - 2}`,
      })
    }
    expect(history.start()).toBe(0)
  })

  it('keeps the pages read above its end, and what the machine said came before it', async () => {
    const { read, state, history } = machine(talk(14), { tail: 4, page: 3 })
    const opened = await read(true)
    expect(opened).toMatchObject({ historyStart: 10, historyPrefix: 'e0:10' })
    await history.loadPage()
    state.history = talk(40)
    const detail = await read()
    expect(detail).toMatchObject({
      historyStart: 10,
      historyPrefix: 'e0:10',
      earlier: opened.earlier,
    })
    expect(detail.history).toEqual(talk(40).slice(10))
    expect(history.holds(detail)).toBe(true)
    expect(history.pagesAbove(detail)).toMatchObject([
      { start: 7, items: talk(14).slice(7, 10) },
    ])
  })

  it('keeps its start when a reply being written is taken back, and the end then begins before it', async () => {
    const { read, state, history } = machine(talk(14), { tail: 4, page: 3 })
    await read(true)
    state.history = talk(13)
    const detail = await read()
    expect(detail.historyStart).toBe(10)
    expect(detail.history).toEqual(talk(13).slice(10))
    expect(history.holds(detail)).toBe(true)
  })

  it('is sent all that was added since, past what a read of its end holds', async () => {
    const { read, state } = machine(talk(14), { tail: 4, page: 3 })
    await read(true)
    state.history = talk(200)
    const detail = await read()
    expect(detail.historyStart).toBe(10)
    expect(detail.history).toEqual(talk(200).slice(10))
  })

  it('shows the result of a call that more than a read of its end followed', async () => {
    const before = [...talk(8), call('slow')]
    const during = [
      ...before,
      ...Array.from({ length: 12 }, (_, i) => [
        call(`c${i}`),
        result(`c${i}`, `done ${i}`),
      ]).flat(),
    ]
    const { read, state, asked } = machine(before, { tail: 4, page: 3 })
    await read(true)
    state.history = during
    expect((await read()).history).toEqual(during.slice(5))
    expect(asked().at(-1)).toMatchObject({ since: '8' })
    state.history = [...during, result('slow', 'at last')]
    expect((await read()).history).toEqual(state.history.slice(5))
    expect(asked().at(-1)).toMatchObject({ since: '8' })
    state.history = [...state.history, ...talk(4).slice(1)]
    expect((await read()).history).toEqual(state.history.slice(5))
    state.history = [...state.history, ...talk(4).slice(1)]
    await read()
    expect(Number(asked().at(-1)?.['since'])).toBeGreaterThan(during.length)
  })

  it('is opened anew once what was held was rewritten, once for each read', async () => {
    const paged: PagedHistory = { tail: 4, page: 3 }
    const { read, state, asked, history } = machine(talk(30), paged)
    await read(true)
    await history.loadPage()
    for (let epoch = 1; epoch <= 3; epoch++) {
      paged.epoch = epoch
      state.history = talk(14 + epoch).map(item => ({
        ...item,
        text: `${item.text}, rewritten ${epoch}`,
      }))
      const was = asked().length
      const detail = await read()
      expect(detail.history).toEqual(
        state.history.slice(detail.historyStart ?? 0)
      )
      expect(detail.historyStart).toBe(10 + epoch)
      expect(history.pagesAbove(detail)).toEqual([])
      expect(asked().slice(was)).toEqual([
        expect.objectContaining({ prefix: expect.stringMatching(/^e/) }),
        { older: 'omit', tail: '200' },
      ])
    }
    const settled = asked().length
    await read()
    expect(asked()).toHaveLength(settled + 1)
  })

  it('gives up a read refused for good, and any other conflict, without asking over and over', async () => {
    const refused = machine(talk(14), { tail: 4, page: 3 })
    await refused.read(true)
    refused.answer(() => ({
      status: 409,
      body: { code: 'agents_history_changed' },
    }))
    await expect(refused.read()).rejects.toMatchObject({
      code: 'agents_history_changed',
    })
    const fromItsEnd = { older: 'omit', tail: '200' }
    expect(refused.asked()).toEqual([
      fromItsEnd,
      { ...fromItsEnd, since: '13', prefix: 'e0:13' },
      fromItsEnd,
    ])
    await expect(refused.read()).rejects.toBeDefined()
    expect(refused.asked().slice(3)).toEqual([fromItsEnd])

    const busy = machine(talk(14), { tail: 4, page: 3 })
    const opened = await busy.read(true)
    busy.answer(() => ({ status: 409, body: { code: 'conflict' } }))
    await expect(busy.read()).rejects.toMatchObject({ code: 'conflict' })
    expect(busy.asked()).toHaveLength(2)
    expect(busy.history.holds(opened)).toBe(true)
  })

  it('takes the whole of it from a machine that predates this in place of what it held', async () => {
    const older = machine(talk(30))
    for (const n of [30, 34, 60]) {
      older.state.history = talk(n)
      const detail = await older.read(n === 30)
      expect(detail.history).toEqual(talk(n))
      expect(older.history.start()).toBeUndefined()
      expect(older.asked().at(-1)).toEqual({ older: 'omit', tail: '200' })
    }

    // As a session is handed to an older daemon while it is read.
    const newer = fakeApi(
      () => ({ body: subagentDetail({ history: talk(30) }) }),
      { tail: 4, page: 3 }
    )
    let answers = newer.fetch
    const client = createClient<PwCodePaths>({
      baseUrl: 'https://pw.test',
      fetch: (request: Request) => answers(request),
    })
    const reads = createTranscriptReads(client, false)
    const read = (opening: boolean) =>
      reads.readSubagent('m1', 's1', 'task-1', opening, undefined)
    expect((await read(true)).historyStart).toBe(26)
    answers = fakeApi(() => ({
      body: subagentDetail({ history: talk(34) }),
    })).fetch
    const whole = await read(false)
    expect(whole.history).toEqual(talk(34))
    expect(whole).not.toHaveProperty('historyStart')
  })

  it('is opened from its end again on a later visit', async () => {
    const { read, state, asked } = machine(talk(14), { tail: 4, page: 3 })
    await read(true)
    state.history = talk(100)
    const detail = await read(true)
    expect(asked().at(-1)).toEqual({ older: 'omit', tail: '200' })
    expect(detail.historyStart).toBe(96)
    expect(detail.history).toEqual(talk(100).slice(96))
  })

  it('keeps the later of two reads that land out of order', async () => {
    const { read, state, history, answer } = machine(talk(14), {
      tail: 4,
      page: 3,
    })
    let release = () => {}
    const slow = new Promise<void>(resolve => {
      release = resolve
    })
    const late = talk(14)
    answer(async () => {
      await slow
      return { body: subagentDetail({ history: late }) }
    })
    const first = read(true)
    await act(async () => {})
    state.history = talk(20)
    answer(() => ({ body: subagentDetail({ history: state.history }) }))
    const second = await read()
    release()
    await first
    expect(history.holds(second)).toBe(true)
  })
})

type Open = ReturnType<typeof openSubagent>
const view = (open: Open) => open.hook.result.current.subagent
const texts = (open: Open) =>
  view(open).all.map(
    m => m.content || m.parts?.map(p => ('text' in p ? p.text : '')).join('')
  )

async function shown(
  history: PwCodeHistoryItem[],
  paged?: PagedHistory,
  options: { subagentEndFirst?: boolean; transcriptEndFirst?: boolean } = {
    subagentEndFirst: true,
  }
) {
  const host = hostApi({ ...options, ...(paged ? { paged } : {}) })
  host.state.subagent = subagentDetail({ status: 'running', history })
  const open = await opened(openSubagent(host))
  await waitFor(() => expect(view(open).all.length).toBeGreaterThan(0))
  const asked = (route = '') =>
    host.calls.filter(c => c.path === `${SUB}${route}`).map(c => c.query)
  return { host, open, asked }
}

let seq = 10
/** Has the subagent run on to `history`, and the view hear that it did. */
function runOn(host: ReturnType<typeof hostApi>, history: PwCodeHistoryItem[]) {
  host.state.subagent = subagentDetail({
    status: 'running',
    history,
    lastSeq: ++seq,
  })
  frames({ seq, type: 'subagent_action', id: 'task-1', name: 'Bash' })
}

describe('the view of a long subagent', () => {
  it('draws its end, then what came before as the reader scrolls up, and loses none of it as it runs on', async () => {
    const { host, open, asked } = await shown(talk(14), { tail: 4, page: 6 })
    expect(texts(open)).toEqual(['ask 10', 'answer 11', 'ask 12', 'answer 13'])
    expect(view(open).showAuthor).toBe(true)
    expect(view(open).typed).toEqual([
      'ask 2',
      'ask 4',
      'ask 6',
      'ask 8',
      'ask 10',
      'ask 12',
    ])

    act(() => view(open).earlier.onReachStart?.())
    await waitFor(() => expect(texts(open)).toHaveLength(10))
    const drawn = view(open).all

    runOn(host, talk(30))
    await waitFor(() => expect(texts(open)).toHaveLength(26))
    expect(asked().at(-1)).toMatchObject({ since: '13' })
    drawn.slice(0, 6).forEach((m, i) => expect(view(open).all[i]).toBe(m))
    expect(view(open).typed).toHaveLength(14)

    act(() => view(open).earlier.onReachStart?.())
    await waitFor(() => expect(texts(open)).toHaveLength(30))
    expect(texts(open)[0]).toBe('the task')
    expect(view(open).earlier.onReachStart).toBeUndefined()
    expect(view(open).showAuthor).toBe(true)
  })

  it('keeps what it drew when another view opens on the same subagent', async () => {
    const { host, open, asked } = await shown(talk(14), { tail: 4, page: 6 })
    act(() => view(open).earlier.onReachStart?.())
    await waitFor(() => expect(texts(open)).toHaveLength(10))
    host.state.subagent = subagentDetail({
      status: 'running',
      history: talk(40),
    })
    renderHook(() => host.api.useSubagentDetail('m1', 's1', 'task-1'), {
      wrapper: open.wrapper,
    })
    await waitFor(() => expect(texts(open)).toHaveLength(36))
    expect(texts(open)[0]).toBe('ask 4')
    expect(asked().at(-1)).toMatchObject({ since: '13' })
  })

  it('finds a match only its oldest page holds, by reading back to it', async () => {
    const history = talk(40)
    history[3] = { kind: 'assistant', text: 'the needle' }
    const { open, asked } = await shown(history, { tail: 4, page: 6 })
    const { findEarlier } = view(open).earlier
    let more: boolean | undefined
    await act(async () => {
      more = await findEarlier?.('NEEDLE', new AbortController().signal)
    })
    expect(more).toBe(false)
    expect(texts(open)).toContain('the needle')
    expect(asked('/search')).toEqual([
      { q: 'NEEDLE', before: '36', prefix: 'e0:36' },
    ])
    expect(asked('/history')).toHaveLength(6)
  })

  it('has nothing earlier to find or read when its end holds all of it', async () => {
    const { host, open } = await shown(talk(4), { tail: 10, page: 6 })
    expect(view(open).earlier).toMatchObject({
      onReachStart: undefined,
      findEarlier: undefined,
    })
    runOn(host, talk(40))
    await waitFor(() => expect(texts(open)).toHaveLength(40))
    expect(view(open).earlier.findEarlier).toBeUndefined()
  })

  it('reads its end again, and the page above that, when a page finds it rewritten', async () => {
    const paged: PagedHistory = { tail: 4, page: 6 }
    const { host, open, asked } = await shown(talk(14), paged)
    paged.epoch = 1
    host.state.subagent = subagentDetail({
      status: 'running',
      history: talk(20),
    })
    act(() => view(open).earlier.onReachStart?.())
    await waitFor(() => expect(texts(open)).toHaveLength(10))
    expect(texts(open)[0]).toBe('ask 10')
    expect(asked()).toHaveLength(2)
    expect(asked('/history')).toHaveLength(2)
  })

  it('asks once more, for its end, when a read is refused as rewritten, then not again until the subagent moves on', async () => {
    const { host, open, asked } = await shown(talk(14), { tail: 4, page: 6 })
    const drawn = texts(open)
    host.state.routes[`GET ${SUB}`] = {
      status: 409,
      body: { code: 'agents_history_changed' },
    }
    vi.useFakeTimers()
    try {
      for (const reads of [3, 4]) {
        frames({ seq: ++seq, type: 'subagent_action', id: 'task-1' })
        await act(() => vi.advanceTimersByTimeAsync(30_000))
        expect(asked()).toHaveLength(reads)
        expect(asked().at(-1)).toEqual({ older: 'omit', tail: '200' })
        expect(texts(open)).toEqual(drawn)
      }
    } finally {
      vi.useRealTimers()
    }

    delete host.state.routes[`GET ${SUB}`]
    runOn(host, talk(20))
    await waitFor(() => expect(texts(open).at(-1)).toBe('answer 19'))
  })

  it('is read whole by a host that has not said it reads what came before', async () => {
    const { host, open, asked } = await shown(
      talk(14),
      { tail: 4, page: 6 },
      { transcriptEndFirst: true }
    )
    expect(texts(open)).toHaveLength(14)
    runOn(host, talk(20))
    await waitFor(() => expect(texts(open)).toHaveLength(20))
    expect(asked()).toEqual([{}, {}])
    expect(view(open).earlier.onReachStart).toBeUndefined()
  })

  it('draws each message once from a machine that sends it whole each time', async () => {
    const { host, open } = await shown(talk(14))
    expect(texts(open)).toHaveLength(14)
    runOn(host, talk(20))
    await waitFor(() => expect(texts(open)).toHaveLength(20))
    expect(new Set(texts(open)).size).toBe(20)
    expect(view(open).earlier.findEarlier).toBeUndefined()
  })
})
