// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { fakeApi } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { useWorktreeChoice, worktreeWork } from './worktreeChoice'

const root = '/home/me/core/.agents/worktrees/fix-login'

const session: Schemas['AgentSession'] = {
  machineId: 'm1',
  id: 's1',
  name: '',
  preview: '',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: root,
  model: 'sonnet',
  status: 'idle',
  messages: 1,
}

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      {children}
    </SWRConfig>
  )
}

describe('worktreeWork', () => {
  it('is nothing for a worktree git found clean', () => {
    expect(worktreeWork({ root })).toBeNull()
    expect(worktreeWork({ root, fileCount: 0, commitCount: 0 })).toBeNull()
  })

  it('lists the files and commits removing it would delete, and how many more', () => {
    expect(
      worktreeWork({
        root,
        fileCount: 3,
        files: ['M a.go'],
        commitCount: 1,
        commits: ['abc123 fix login'],
      })
    ).toEqual({
      unchecked: false,
      files: { total: 3, lines: ['M a.go'], more: 2 },
      commits: { total: 1, lines: ['abc123 fix login'], more: 0 },
    })
  })

  it('says when git could not look', () => {
    expect(worktreeWork({ root, unchecked: true })).toEqual({
      unchecked: true,
      files: null,
      commits: null,
    })
  })
})

describe('useWorktreeChoice', () => {
  function renderChoice(worktree: Schemas['AgentSessionWorktree']) {
    const fake = fakeApi(() => ({ body: worktree }))
    const api = createPwCodeApi(fake.client)
    const onChange = vi.fn()
    const hook = renderHook(() => useWorktreeChoice(api, session, onChange), {
      wrapper,
    })
    return { ...fake, ...hook, onChange }
  }

  it('keeps the worktree unless removing it is chosen', async () => {
    const { result, calls, onChange } = renderChoice({
      root,
      branch: 'worktree-fix-login',
      removable: true,
    })
    await waitFor(() => expect(result.current.worktree?.root).toBe(root))
    expect(calls.map(c => c.path)).toEqual([
      '/api/code/machines/m1/sessions/s1/worktree',
    ])
    expect(result.current.remove).toBe(false)
    act(() => result.current.choose(true))
    expect(result.current.remove).toBe(true)
    expect(onChange).toHaveBeenLastCalledWith(root)
    act(() => result.current.choose(false))
    expect(onChange).toHaveBeenLastCalledWith(undefined)
  })

  it('has no worktree for a session working where it launched', async () => {
    const { result, calls } = renderChoice({})
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(result.current.worktree).toBeUndefined()
  })
})
