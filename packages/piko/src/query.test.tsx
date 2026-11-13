// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig, unstable_serialize, useSWRConfig } from 'swr'
import { fakeApi } from '../test/fakeApi'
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
