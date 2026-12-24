// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig, unstable_serialize } from 'swr'
import { type Call, fakeApi, type PagedHistory } from '../test/fakeApi'
import { FakeSocket, openFakeSocket } from '../test/fakeSocket'
import type { Schemas } from './apiClient'
import { createPwCodeApi, type PwCodeApiOptions } from './createPwCodeApi'

type Session = Schemas['AgentSession']

const item = (text: string) => ({ kind: 'assistant', text })
const detail = (id: string) => ({
  id,
  machineId: 'm1',
  status: 'idle',
  messages: 6,
  updatedAt: '2026-12-09T10:00:00Z',
  history: ['one', 'two', 'three', 'four', 'five', 'six'].map(item),
})
// Listed as the cached copy has it, so a session opened again shows that copy at once.
const row = (id: string) =>
  ({ ...detail(id), history: undefined }) as unknown as Session
const ids = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, i) => `s${from + i}`)

const SESSION = '/api/code/machines/{machine}/sessions/{id}'
const key = (path: string, params: Record<string, string>) =>
  unstable_serialize([
    'api',
    path,
    { params: { path: { machine: 'm1', ...params } } },
  ])

function answer(call: Call) {
  const [, , , , , , id, , subId] = call.path.split('/')
  if (call.path === '/api/code/sessions') {
    return { body: { machines: [], sessions: ids(1, 12).map(row) } }
  }
  if (subId) {
    return { body: { id: subId, status: 'done', history: [item('sub')] } }
  }
  if (call.path.endsWith('/subagents')) {
    return { body: { subagents: [{ id: 'task-1', status: 'done' }] } }
  }
  if (call.path.endsWith('/pull-requests')) {
    return {
      body: {
        pullRequests: [{ url: 'https://github.com/o/r/pull/1', state: 'open' }],
      },
    }
  }
  if (call.path.endsWith('/worktree')) {
    return { body: { root: '/w', branch: 'b' } }
  }
  return { body: detail(id ?? '') }
}

function host(options: PwCodeApiOptions = {}, paged?: PagedHistory) {
  const { client, calls } = fakeApi(answer, paged)
  const api = createPwCodeApi(client, options)
  const cache = new Map()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig
      value={{
        provider: () => cache,
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      {children}
    </SWRConfig>
  )
  /** What the cache holds of the session's transcript. */
  const held = (id: string) => cache.get(key(SESSION, { id }))?.data
  const reads = (id: string) =>
    calls.filter(c => c.path === `/api/code/machines/m1/sessions/${id}`)
  /** Shows the session until unmounted; `atOnce` is what its first render showed. */
  async function open(id: string) {
    let atOnce: unknown = null
    const shown = renderHook(
      () => {
        const read = api.useSessionDetail('m1', id, row(id))
        if (atOnce === null) {
          atOnce = read.data
        }
        return read
      },
      { wrapper }
    )
    await waitFor(() => expect(shown.result.current.fresh).toBe(true))
    return { shown, atOnce }
  }
  /** Opens the session and leaves it again. */
  async function visit(...sessions: string[]) {
    for (const id of sessions) {
      const { shown } = await open(id)
      shown.unmount()
      await act(async () => {})
    }
  }
  return { api, calls, cache, wrapper, held, reads, open, visit }
}

describe('the transcripts an API keeps', () => {
  it('are those of the ten sessions opened most recently: an eleventh forgets the one opened least recently', async () => {
    const { held, visit } = host()
    await visit(...ids(1, 10))
    expect(ids(1, 10).map(held)).toEqual(ids(1, 10).map(detail))

    // Opened again, s1 is the most recent; s2 is now the least.
    await visit('s1', 's11')
    expect(held('s2')).toBeUndefined()
    for (const id of ['s1', ...ids(3, 11)]) {
      expect(held(id)).toEqual(detail(id))
    }
  })

  it('read a session forgotten again when it is opened, as the first time', async () => {
    const { open, reads, visit } = host()
    await visit(...ids(1, 11))

    const kept = await open('s11')
    expect(kept.atOnce).toEqual(detail('s11'))
    kept.shown.unmount()

    const forgotten = await open('s1')
    expect(forgotten.atOnce).toBeUndefined()
    expect(reads('s1')).toHaveLength(2)
    expect(forgotten.shown.result.current.data).toEqual(detail('s1'))
  })

  it('include a session still shown, however many are opened after it, until it is left', async () => {
    const { held, open, reads, visit } = host()
    const { shown } = await open('s1')
    await visit(...ids(2, 12))
    expect(held('s2')).toBeUndefined()
    expect(held('s1')).toEqual(detail('s1'))
    expect(shown.result.current.data).toEqual(detail('s1'))
    expect(reads('s1')).toHaveLength(1)

    shown.unmount()
    await act(async () => {})
    expect(held('s1')).toBeUndefined()
  })

  it('include a session whose feed is open, until it closes', async () => {
    FakeSocket.all = []
    const { api, held, visit, wrapper } = host({ openSocket: openFakeSocket })
    await visit('s1')
    const feed = renderHook(
      () =>
        api.useSessionEvents(
          'm1',
          's1',
          () => 0,
          () => {}
        ),
      { wrapper }
    )
    await visit(...ids(2, 12))
    expect(held('s2')).toBeUndefined()
    expect(held('s1')).toEqual(detail('s1'))

    feed.unmount()
    await act(async () => {})
    expect(held('s1')).toBeUndefined()
  })

  it('go with the history read above a transcript and its subagents’ transcripts', async () => {
    const { api, cache, calls, open, visit, wrapper } = host(
      { transcriptEndFirst: true },
      { tail: 2, page: 2 }
    )
    const subagent = key(`${SESSION}/subagents/{subId}`, {
      id: 's1',
      subId: 'task-1',
    })
    const { shown } = await open('s1')
    const sub = renderHook(() => api.useSubagentDetail('m1', 's1', 'task-1'), {
      wrapper,
    })
    await waitFor(() => expect(sub.result.current.data).toBeDefined())
    expect(cache.get(subagent)?.data).toBeDefined()
    const history = api.sessionHistory('m1', 's1')
    await act(async () => void (await history.loadPage()))
    expect(history.start()).toBe(2)
    sub.unmount()
    shown.unmount()

    // Kept, the session is read again from where the end it holds starts.
    await visit('s1')
    const transcript = () =>
      calls.filter(
        c => c.path === '/api/code/machines/m1/sessions/s1/transcript'
      )
    expect(transcript().at(-1)?.query).toMatchObject({ since: '4' })

    await visit(...ids(2, 11))
    expect(cache.get(subagent)?.data).toBeUndefined()
    expect(api.sessionHistory('m1', 's1').start()).toBeUndefined()
    await visit('s1')
    expect(transcript().at(-1)?.query).not.toHaveProperty('since')
  })

  it('go with the end of a subagent, whether it was shown or only read ahead', async () => {
    const { api, cache, calls, visit, wrapper } = host(
      { subagentEndFirst: true },
      { tail: 2, page: 2 }
    )
    const subagent = '/api/code/machines/m1/sessions/s1/subagents/task-1'
    const cached = () =>
      cache.get(
        key(`${SESSION}/subagents/{subId}`, { id: 's1', subId: 'task-1' })
      )?.data
    const asked = () => calls.filter(c => c.path === subagent).map(c => c.query)
    const start = () => api.sessionHistory('m1', 's1', 'task-1').start()

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(start()).toBeDefined())
    await visit(...ids(2, 12))
    expect(start()).toBeUndefined()

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    const sub = renderHook(() => api.useSubagentDetail('m1', 's1', 'task-1'), {
      wrapper,
    })
    await waitFor(() => expect(sub.result.current.data).toBeDefined())
    expect(asked()).toHaveLength(2)
    await act(async () => sub.result.current.refresh())
    await waitFor(() => expect(asked()).toHaveLength(3))
    expect(asked()[1]).not.toHaveProperty('since')
    expect(asked()[2]).toHaveProperty('since')
    sub.unmount()
    expect(start()).toBeDefined()
    expect(cached()).toBeDefined()

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(asked()).toHaveLength(4))
    await visit(...ids(2, 12))
    expect(start()).toBeUndefined()
    expect(cached()).toBeUndefined()
  })

  it('go with the end of a subagent opened from its session, which nothing read ahead', async () => {
    const { api, open, visit, wrapper } = host(
      { subagentEndFirst: true },
      { tail: 2, page: 2 }
    )
    const { shown } = await open('s1')
    const sub = renderHook(() => api.useSubagentDetail('m1', 's1', 'task-1'), {
      wrapper,
    })
    await waitFor(() => expect(sub.result.current.data).toBeDefined())
    const start = () => api.sessionHistory('m1', 's1', 'task-1').start()
    expect(start()).toBeDefined()
    sub.unmount()
    shown.unmount()

    await visit(...ids(2, 12))
    expect(start()).toBeUndefined()
  })

  it('leave the history a read made while pointing at a session goes on from', async () => {
    const { api, held, visit, wrapper } = host(
      { transcriptEndFirst: true },
      { tail: 2, page: 2 }
    )
    await visit('s1')
    const moved = { ...row('s1'), updatedAt: '2026-12-09T11:00:00Z' }
    const peek = renderHook(() => api.usePointedSession(moved), { wrapper })
    act(() => peek.result.current.point(moved))
    await waitFor(() => expect(peek.result.current.readAt).toBeDefined())

    await visit(...ids(2, 12))
    expect(held('s1')).toBeUndefined()
    expect(api.sessionHistory('m1', 's1').start()).toBe(4)
  })

  it('leave everything else read of a session they forget', async () => {
    const { api, cache, held, visit, wrapper } = host()
    const s1 = { machineId: 'm1', id: 's1' } as Session
    const others = renderHook(
      () => ({
        list: api.useSessions(),
        subagents: api.useSubagents('m1', 's1', true),
        pullRequests: api.usePullRequests('m1', 's1', [
          'https://github.com/o/r/pull/1',
        ]),
        worktree: api.useSessionWorktree(s1),
      }),
      { wrapper }
    )
    await waitFor(() => {
      const { list, subagents, pullRequests, worktree } = others.result.current
      expect(list.data && pullRequests.data && worktree.data).toBeDefined()
      expect(subagents.subagents).toHaveLength(1)
    })
    const before = new Map(cache)
    await visit(...ids(1, 11))
    expect(held('s1')).toBeUndefined()

    for (const [name, state] of before) {
      expect(cache.get(name)?.data).toBe(state.data)
    }
    expect(others.result.current.list.data?.sessions).toHaveLength(12)
  })

  it('number as many as the host asks', async () => {
    const { held, visit } = host({ transcriptsKept: 2 })
    await visit(...ids(1, 3))
    expect(ids(1, 3).map(held)).toEqual([undefined, detail('s2'), detail('s3')])
  })
})
