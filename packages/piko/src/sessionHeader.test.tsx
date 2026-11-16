// @vitest-environment jsdom
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { useFollowedWorktree } from './sessionHeader'

function follow(root: string | undefined) {
  const mutate = vi.fn(() => Promise.resolve())
  const hook = renderHook(
    ({ live }: { live: string | undefined }) =>
      useFollowedWorktree(
        { data: root === undefined ? undefined : { root }, mutate },
        live
      ),
    { initialProps: { live: undefined as string | undefined } }
  )
  return { ...hook, mutate }
}

describe('useFollowedWorktree', () => {
  it('reads the worktree again whenever the live session reports a move', () => {
    const { rerender, mutate } = follow('/repo/.worktrees/fix')
    expect(mutate).not.toHaveBeenCalled()
    rerender({ live: undefined })
    expect(mutate).not.toHaveBeenCalled()
    rerender({ live: '/repo/.worktrees/fix/pkg' })
    expect(mutate).toHaveBeenCalledTimes(1)
    rerender({ live: '/repo/.worktrees/fix/pkg' })
    expect(mutate).toHaveBeenCalledTimes(1)
    rerender({ live: undefined })
    expect(mutate).toHaveBeenCalledTimes(2)
  })

  it('offers the worktree’s root and a way to read it again', () => {
    const { result, mutate } = follow('/repo/.worktrees/fix')
    expect(result.current?.root).toBe('/repo/.worktrees/fix')
    result.current?.refresh()
    expect(mutate).toHaveBeenCalledTimes(1)
  })

  it.each([undefined, ''])('offers nothing for the root %j', root => {
    expect(follow(root).result.current).toBeUndefined()
  })

  // Each read asks the session's machine, across its tunnel.
  it('asks the machine once as a session opens, and once more for each move', async () => {
    const { client, calls } = fakeApi(() => ({
      body: { root: '/repo/.worktrees/fix' },
    }))
    const api = createPwCodeApi(client)
    const session = { machineId: 'm1', id: 's1' } as Schemas['AgentSession']
    const asked = (all: Call[]) =>
      all.filter(c => c.path.endsWith('/sessions/s1/worktree')).length
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache }}>{children}</SWRConfig>
    )
    const { result, rerender } = renderHook(
      ({ live }: { live: string | undefined }) =>
        useFollowedWorktree(api.useSessionWorktree(session), live),
      { wrapper, initialProps: { live: undefined as string | undefined } }
    )
    await waitFor(() =>
      expect(result.current?.root).toBe('/repo/.worktrees/fix')
    )
    expect(asked(calls)).toBe(1)

    rerender({ live: '/repo/.worktrees/fix/pkg' })
    await waitFor(() => expect(asked(calls)).toBe(2))
  })
})
