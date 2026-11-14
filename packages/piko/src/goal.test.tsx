// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import { useSessionGoal } from './goal'
import type { PwCodeGoalStatus } from './types'

const goalPath = '/api/code/machines/m1/sessions/s1/goal'

const running = {
  output: 'Current goal: tests pass',
  status: { active: true, elapsedMs: 60_000 },
  condition: 'tests pass',
  turns: 2,
  tokens: 9100,
  reason: 'one test still fails',
}

function renderGoal(
  answer: (args: string) => Reply | Promise<Reply>,
  initial: { open: boolean; status: PwCodeGoalStatus | null }
) {
  const fake = fakeApi(call => answer((call.body as { args: string }).args))
  const api = createPwCodeApi(fake.client)
  const hook = renderHook(props => useSessionGoal(api, 'm1', 's1', props), {
    initialProps: initial,
  })
  return { ...fake, ...hook }
}

describe('useSessionGoal', () => {
  it('reads the goal only once the panel opens, through the form that records nothing', async () => {
    const { result, calls, rerender } = renderGoal(() => ({ body: running }), {
      open: false,
      status: { active: true },
    })
    expect(calls).toHaveLength(0)
    expect(result.current.goal).toBeNull()

    rerender({ open: true, status: { active: true } })
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.goal).toEqual(running))
    expect(result.current.loading).toBe(false)
    expect(calls.map(c => [c.path, c.body])).toEqual([
      [goalPath, { args: 'edit' }],
    ])
  })

  it('reads again when the loop moves while open, but not as its clock runs', async () => {
    const { result, calls, rerender } = renderGoal(() => ({ body: running }), {
      open: true,
      status: { active: true, elapsedMs: 1000 },
    })
    await waitFor(() => expect(result.current.goal).not.toBeNull())
    rerender({ open: true, status: { active: true, elapsedMs: 2000 } })
    rerender({ open: true, status: { active: true, checking: true } })
    rerender({ open: true, status: { active: true } })
    await waitFor(() => expect(calls).toHaveLength(3))
  })

  it('answers each action with the goal as it left it', async () => {
    const paused = { ...running, status: { paused: true } }
    const { result, calls } = renderGoal(
      args => ({ body: args === 'pause' ? paused : running }),
      { open: true, status: { active: true } }
    )
    await waitFor(() => expect(result.current.goal).toEqual(running))

    let done = false
    await act(async () => {
      done = await result.current.pause()
    })
    expect(done).toBe(true)
    expect(result.current.goal).toEqual(paused)
    expect(result.current.pending).toBeNull()

    await act(() => result.current.edit('  all tests pass\nand vet is clean  '))
    await act(() => result.current.resume())
    await act(() => result.current.clear())
    expect(calls.slice(1).map(c => c.body)).toEqual([
      { args: 'pause' },
      { args: 'edit all tests pass\nand vet is clean' },
      { args: 'resume' },
      { args: 'clear' },
    ])
  })

  it('sends no empty condition', async () => {
    const { result, calls } = renderGoal(() => ({ body: running }), {
      open: true,
      status: { active: true },
    })
    await waitFor(() => expect(calls).toHaveLength(1))
    let done = true
    await act(async () => {
      done = await result.current.edit('   ')
    })
    expect(done).toBe(false)
    expect(calls).toHaveLength(1)
  })

  it('runs one action at a time, and keeps an action from being undone by a read it overtook', async () => {
    const held = heldAnswers()
    const { result, calls } = renderGoal(held.answer, {
      open: true,
      status: { active: true },
    })
    await waitFor(() => expect(calls).toHaveLength(1))

    let paused: Promise<boolean> = Promise.resolve(false)
    act(() => {
      paused = result.current.pause()
    })
    expect(result.current.pending).toBe('pause')
    await act(async () => {
      expect(await result.current.clear()).toBe(false)
    })
    await waitFor(() => expect(calls).toHaveLength(2))

    const after = { ...running, status: { paused: true } }
    await act(async () => {
      for (const resolve of held.held.splice(0, 1)) {
        resolve({ body: running })
      }
    })
    expect(result.current.goal).toBeNull()
    await act(async () => {
      held.release({ body: after })
      await paused
    })
    expect(result.current.goal).toEqual(after)
    expect(result.current.pending).toBeNull()
  })

  it('says why an action was refused and keeps the goal it had', async () => {
    const { result } = renderGoal(
      args =>
        args === 'resume'
          ? {
              status: 409,
              body: { error: true, code: 'remote_ceiling', message: 'no' },
            }
          : { body: running },
      { open: true, status: { paused: true } }
    )
    await waitFor(() => expect(result.current.goal).toEqual(running))
    let done = true
    await act(async () => {
      done = await result.current.resume()
    })
    expect(done).toBe(false)
    expect(result.current.error).toMatchObject({ code: 'remote_ceiling' })
    expect(result.current.goal).toEqual(running)
  })
})
