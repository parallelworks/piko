// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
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
    expect(mutate).toHaveBeenCalledTimes(1)
    rerender({ live: undefined })
    expect(mutate).toHaveBeenCalledTimes(1)
    rerender({ live: '/repo/.worktrees/fix/pkg' })
    expect(mutate).toHaveBeenCalledTimes(2)
  })

  it('offers the worktree’s root and a way to read it again', () => {
    const { result, mutate } = follow('/repo/.worktrees/fix')
    expect(result.current?.root).toBe('/repo/.worktrees/fix')
    result.current?.refresh()
    expect(mutate).toHaveBeenCalledTimes(2)
  })

  it.each([undefined, ''])('offers nothing for the root %j', root => {
    expect(follow(root).result.current).toBeUndefined()
  })
})
