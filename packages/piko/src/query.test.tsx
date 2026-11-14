// @vitest-environment jsdom
import {
  act,
  render,
  renderHook,
  screen,
  waitFor,
} from '@testing-library/react'
import { type ReactNode, StrictMode } from 'react'
import {
  SWRConfig,
  type SWRConfiguration,
  unstable_serialize,
  useSWRConfig,
} from 'swr'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import type { PwCodeClient } from './apiClient'
import { createQuery } from './query'

function cached() {
  const cache = new Map()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => cache, shouldRetryOnError: false }}>
      {children}
    </SWRConfig>
  )
  return { cache, wrapper }
}

const worktree = '/api/code/machines/{machine}/sessions/{id}/worktree'
const init = { params: { path: { machine: 'm1', id: 's1' } } }

function Shown({ useQuery }: { useQuery: ReturnType<typeof createQuery> }) {
  const { data, error } = useQuery(worktree, init, undefined, true)
  if (error) {
    return <output>failed</output>
  }
  return <output>{data ? 'read' : 'reading'}</output>
}

describe('createQuery', () => {
  it('keys a read without options [prefix, path, undefined]', async () => {
    const { client, calls } = fakeApi(() => ({ body: { sessions: [] } }))
    const useQuery = createQuery(client)
    const { cache, wrapper } = cached()
    const { result } = renderHook(
      () => useQuery('/api/code/sessions', undefined),
      { wrapper }
    )
    await waitFor(() => expect(result.current.data).toEqual({ sessions: [] }))
    expect([...cache.keys()]).toEqual([
      unstable_serialize(['api', '/api/code/sessions', undefined]),
    ])
    expect(calls).toMatchObject([{ method: 'GET', path: '/api/code/sessions' }])
  })

  it('keys a read [prefix, path, init] and asks the route init names', async () => {
    const { client, calls } = fakeApi(() => ({ body: { root: '/w' } }))
    const useQuery = createQuery(client)
    const { cache, wrapper } = cached()
    const { result } = renderHook(() => useQuery(worktree, init), { wrapper })
    await waitFor(() => expect(result.current.data).toEqual({ root: '/w' }))
    expect([...cache.keys()]).toEqual([
      unstable_serialize(['api', worktree, init]),
    ])
    expect(calls).toMatchObject([
      { path: '/api/code/machines/m1/sessions/s1/worktree' },
    ])
  })

  it('skips a read given null: no request and no cache entry', async () => {
    const { client, calls } = fakeApi()
    const useQuery = createQuery(client)
    const { cache, wrapper } = cached()
    const { result } = renderHook(() => useQuery(worktree, null), { wrapper })
    await act(async () => {})
    expect(result.current).toMatchObject({
      data: undefined,
      error: undefined,
      isLoading: false,
    })
    expect(calls).toHaveLength(0)
    expect(cache.size).toBe(0)
  })

  it('keeps the error the client answered with, as it answered it', async () => {
    const refusal = { code: 'not_found', status: 404 }
    const client = {
      GET: vi.fn(async () => ({ error: refusal })),
    } as unknown as PwCodeClient
    const useQuery = createQuery(client)
    const { wrapper } = cached()
    const { result } = renderHook(() => useQuery(worktree, init), { wrapper })
    await waitFor(() => expect(result.current.error).toBe(refusal))
    expect(result.current.data).toBeUndefined()
  })

  it('reads again when the key is revalidated from outside the hook', async () => {
    let answer = 1
    const { client, calls } = fakeApi(() => ({ body: { root: `/w${answer}` } }))
    const useQuery = createQuery(client)
    const { wrapper } = cached()
    const { result } = renderHook(
      () => ({ read: useQuery(worktree, init), ...useSWRConfig() }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.read.data).toBeDefined())
    answer = 2
    await act(async () => {
      await result.current.mutate(['api', worktree, init])
    })
    expect(result.current.read.data).toEqual({ root: '/w2' })
    expect(calls).toHaveLength(2)
  })
})

// A reader who clicks through sessions is waiting for the last one, and each
// transcript on its way shares the connection with it.
describe('a read given up when its reader leaves', () => {
  // As fetch does: a request rejects when its signal aborts.
  const untilAborted = (call: Call) =>
    new Promise<Reply>((_, reject) => {
      call.signal.addEventListener('abort', () => reject(call.signal.reason))
    })
  const key = unstable_serialize(['api', worktree, init])
  const other = { params: { path: { machine: 'm1', id: 's2' } } }

  function shared(config: SWRConfiguration = { shouldRetryOnError: false }) {
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache, ...config }}>
        {children}
      </SWRConfig>
    )
    return { cache, wrapper }
  }

  it('aborts a read still on its way when the hook unmounts, and shows nothing of it to a reader who comes back', async () => {
    const { client, calls, answer } = fakeApi(untilAborted)
    const useQuery = createQuery(client)
    const onError = vi.fn()
    const { cache, wrapper } = shared()
    const read = () => useQuery(worktree, init, { onError }, true)
    const first = renderHook(read, { wrapper })
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]?.signal.aborted).toBe(false)

    first.unmount()
    await waitFor(() => expect(calls[0]?.signal.aborted).toBe(true))
    await waitFor(() => expect(cache.get(key)?.error).toBeDefined())
    expect(onError).not.toHaveBeenCalled()

    answer(() => ({ body: { root: '/w' } }))
    const again = renderHook(read, { wrapper })
    expect(again.result.current.error).toBeUndefined()
    await waitFor(() =>
      expect(again.result.current.data).toEqual({ root: '/w' })
    )
    expect(again.result.current.error).toBeUndefined()
    expect(calls).toHaveLength(2)
  })

  it('aborts the read of the key the hook changed from, not the one it changed to', async () => {
    const { client, calls } = fakeApi(untilAborted)
    const useQuery = createQuery(client)
    const { wrapper } = shared()
    const hook = renderHook(
      ({ at }) => useQuery(worktree, at, undefined, true),
      { wrapper, initialProps: { at: init } }
    )
    await waitFor(() => expect(calls).toHaveLength(1))

    hook.rerender({ at: other })
    await waitFor(() => expect(calls).toHaveLength(2))
    await waitFor(() => expect(calls[0]?.signal.aborted).toBe(true))
    expect(calls[1]?.signal.aborted).toBe(false)
    expect(hook.result.current.error).toBeUndefined()
  })

  // What a page shows of the read, under one provider that outlives it.
  function reading(client: PwCodeClient, config: SWRConfiguration = {}) {
    const useQuery = createQuery(client)
    const value = { provider: () => new Map(), ...config }
    return (shown: boolean) => (
      <SWRConfig value={value}>
        {shown && <Shown useQuery={useQuery} />}
      </SWRConfig>
    )
  }

  it('keeps a read whose hook StrictMode unmounts and mounts again at once', async () => {
    const held = heldAnswers()
    const { client, calls } = fakeApi(held.answer)
    const page = reading(client, { shouldRetryOnError: false })
    render(<StrictMode>{page(true)}</StrictMode>)
    await waitFor(() => expect(calls.length).toBeGreaterThan(0))
    await act(async () => {})
    expect(calls.map(call => call.signal.aborted)).not.toContain(true)

    held.release({ body: { root: '/w' } })
    await screen.findByText('read')
  })

  it('is not read again by itself: a retry would reseed a transcript under its reader', async () => {
    const { client, calls, answer } = fakeApi(untilAborted)
    const page = reading(client, {
      errorRetryInterval: 40,
      dedupingInterval: 0,
    })
    const view = render(page(true))
    await waitFor(() => expect(calls).toHaveLength(1))
    view.rerender(page(false))
    // At once: a retry is due 40 ms after the read fails, and reads for whoever shows the key then.
    await act(async () => {})
    expect(calls[0]?.signal.aborted).toBe(true)

    answer(() => ({ body: { root: '/w' } }))
    view.rerender(page(true))
    expect(screen.queryByText('failed')).toBeNull()
    await screen.findByText('read')
    await act(() => new Promise(resolve => setTimeout(resolve, 200)))
    expect(calls).toHaveLength(2)
  })

  it('still shows and reports an error the client answered with', async () => {
    const { client } = fakeApi(() => ({
      status: 404,
      body: { code: 'not_found' },
    }))
    const useQuery = createQuery(client)
    const onError = vi.fn()
    const { wrapper } = shared()
    const { result } = renderHook(
      () => useQuery(worktree, init, { onError }, true),
      { wrapper }
    )
    await waitFor(() =>
      expect(result.current.error).toEqual({ code: 'not_found' })
    )
    expect(onError).toHaveBeenCalledTimes(1)
  })

  it('leaves a read alone unless asked: it runs on after its hook unmounts', async () => {
    const held = heldAnswers()
    const { client, calls } = fakeApi(held.answer)
    const useQuery = createQuery(client)
    const { cache, wrapper } = shared()
    const hook = renderHook(() => useQuery(worktree, init), { wrapper })
    await waitFor(() => expect(calls).toHaveLength(1))

    hook.unmount()
    await act(async () => {})
    expect(calls[0]?.signal.aborted).toBe(false)
    held.release({ body: { root: '/w' } })
    await waitFor(() => expect(cache.get(key)?.data).toEqual({ root: '/w' }))
  })
})
