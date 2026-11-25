// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { createFormatter, createTranslator } from 'use-intl'
import { fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { intlWrapper } from '../test/sessionHost'
import { createPwCodeApi } from './createPwCodeApi'
import { goalElapsed, goalFacts, useGoalElapsed, useSessionGoal } from './goal'
import en from './locales/en'
import ja from './locales/ja'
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
  initial: {
    open: boolean
    status: PwCodeGoalStatus | null
    locked?: boolean
  }
) {
  const fake = fakeApi(call => answer((call.body as { args: string }).args))
  const api = createPwCodeApi(fake.client)
  const hook = renderHook(props => useSessionGoal(api, 'm1', 's1', props), {
    initialProps: initial,
    wrapper: intlWrapper(),
  })
  return { ...fake, ...hook }
}

const words = en.agents.detail.goalPanel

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

describe('the goal panel', () => {
  it('reads first, then shows the goal and how its run stands', async () => {
    const { result } = renderGoal(() => ({ body: running }), {
      open: true,
      status: { active: true },
    })
    expect(result.current).toMatchObject({
      view: 'loading',
      note: words.loading,
    })
    await waitFor(() => expect(result.current.view).toBe('goal'))
    expect(result.current).toMatchObject({
      note: null,
      busy: false,
      state: { text: words.active, tone: 'info', off: false, pulse: false },
      lastCheck: { title: words.lastCheck, reason: running.reason },
      pausedNote: null,
      toggle: { action: 'pause', label: words.pause },
    })
  })

  it('says a session has no goal only once a read finds none', async () => {
    const { result } = renderGoal(
      () => ({ status: 500, body: { error: true, code: 'internal' } }),
      { open: true, status: { active: true } }
    )
    await waitFor(() => expect(result.current.error).not.toBeNull())
    expect(result.current).toMatchObject({ view: 'none', note: null })

    const cleared = renderGoal(() => ({ body: { output: 'No goal' } }), {
      open: true,
      status: { active: true },
    })
    await waitFor(() => expect(cleared.result.current.note).toBe(words.none))
    expect(cleared.result.current.view).toBe('none')
  })

  it('names the state of the loop: checking, active or paused', async () => {
    const { result, rerender } = renderGoal(() => ({ body: running }), {
      open: true,
      status: { active: true, checking: true },
    })
    await waitFor(() => expect(result.current.view).toBe('goal'))
    expect(result.current.state).toEqual({
      text: words.checking,
      tone: 'info',
      off: false,
      pulse: true,
    })
    rerender({ open: true, status: { paused: true } })
    expect(result.current).toMatchObject({
      state: { text: words.paused, off: true, pulse: false },
      pausedNote: words.pausedNote,
      toggle: { action: 'resume', label: words.resume },
    })
  })

  it('leaves out the last check before there is one', async () => {
    const { result } = renderGoal(
      () => ({ body: { output: '', condition: 'tests pass' } }),
      { open: true, status: { active: true } }
    )
    await waitFor(() => expect(result.current.view).toBe('goal'))
    expect(result.current.lastCheck).toBeNull()
  })

  it('asks nothing while the session takes no commands or an action runs', async () => {
    const locked = renderGoal(() => ({ body: running }), {
      open: true,
      status: { active: true },
      locked: true,
    })
    await waitFor(() => expect(locked.result.current.view).toBe('goal'))
    expect(locked.result.current.busy).toBe(true)

    const held = heldAnswers()
    const { result, calls } = renderGoal(held.answer, {
      open: true,
      status: { active: true },
    })
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => held.release({ body: running }))
    expect(result.current.busy).toBe(false)
    act(() => {
      void result.current.pause()
    })
    expect(result.current.busy).toBe(true)
    await waitFor(() => expect(calls).toHaveLength(2))
    await act(async () => held.release({ body: running }))
    await waitFor(() => expect(result.current.busy).toBe(false))
  })

  describe('rewriting the condition', () => {
    it('opens on the condition and saves only a changed, filled draft', async () => {
      const { result } = renderGoal(() => ({ body: running }), {
        open: true,
        status: { active: true },
      })
      await waitFor(() => expect(result.current.view).toBe('goal'))
      expect(result.current).toMatchObject({
        draft: null,
        empty: false,
        unchanged: false,
        canSave: false,
      })

      act(() => result.current.startEdit())
      expect(result.current).toMatchObject({
        view: 'editing',
        draft: running.condition,
        unchanged: true,
        canSave: false,
      })
      act(() => result.current.setDraft(`  ${running.condition}\n`))
      expect(result.current.unchanged).toBe(true)
      act(() => result.current.setDraft('   '))
      expect(result.current).toMatchObject({ empty: true, canSave: false })
      act(() => result.current.setDraft('every test passes'))
      expect(result.current).toMatchObject({
        empty: false,
        unchanged: false,
        canSave: true,
      })
    })

    it('leaves editing once the machine takes the draft', async () => {
      const { result, calls } = renderGoal(() => ({ body: running }), {
        open: true,
        status: { active: true },
      })
      await waitFor(() => expect(result.current.view).toBe('goal'))
      act(() => result.current.startEdit())
      act(() => result.current.setDraft(' every test passes '))
      let saved = false
      await act(async () => {
        saved = await result.current.save()
      })
      expect(saved).toBe(true)
      expect(calls.at(-1)?.body).toEqual({ args: 'edit every test passes' })
      expect(result.current).toMatchObject({ view: 'goal', draft: null })
    })

    it('keeps the draft when the machine refuses it, and sends nothing it cannot save', async () => {
      const { result, calls } = renderGoal(
        args =>
          args.startsWith('edit ')
            ? { status: 409, body: { error: true, code: 'remote_ceiling' } }
            : { body: running },
        { open: true, status: { active: true }, locked: false }
      )
      await waitFor(() => expect(result.current.view).toBe('goal'))
      act(() => result.current.startEdit())
      await act(async () => {
        expect(await result.current.save()).toBe(false)
      })
      expect(calls).toHaveLength(1)

      act(() => result.current.setDraft('every test passes'))
      await act(async () => {
        expect(await result.current.save()).toBe(false)
      })
      expect(result.current).toMatchObject({
        view: 'editing',
        draft: 'every test passes',
        error: { code: 'remote_ceiling' },
      })
    })

    it('shows that the goal is gone over a draft, and keeps the draft', async () => {
      const { result } = renderGoal(
        args =>
          args === 'clear'
            ? { body: { output: 'Goal cleared' } }
            : { body: running },
        { open: true, status: { active: true } }
      )
      await waitFor(() => expect(result.current.view).toBe('goal'))
      act(() => result.current.startEdit())
      await act(() => result.current.clear())
      expect(result.current).toMatchObject({
        view: 'none',
        note: words.none,
        draft: running.condition,
      })
    })
  })
})

describe('goalElapsed', () => {
  it('shows the chip to the second for a minute, then to the minute', () => {
    expect(goalElapsed(59_999, 'chip', 'en')).toBe('59s')
    expect(goalElapsed(60_000, 'chip', 'en')).toBe('1m')
    expect(goalElapsed(2_762_999, 'chip', 'en')).toBe('46m')
    expect(goalElapsed(3_725_000, 'chip', 'en')).toBe('1h 2m')
  })

  it('shows the panel to the second', () => {
    expect(goalElapsed(999, 'panel', 'en')).toBe('0s')
    expect(goalElapsed(2_762_999, 'panel', 'en')).toBe('46m 2s')
    expect(goalElapsed(3_725_000, 'panel', 'en')).toBe('1h 2m 5s')
  })
})

describe('useGoalElapsed', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-14T18:00:00Z'))
  })
  afterEach(() => vi.useRealTimers())

  function renderElapsed(status: PwCodeGoalStatus, clock: 'chip' | 'panel') {
    return renderHook(props => useGoalElapsed(props.status, props.clock), {
      initialProps: { status, clock },
      wrapper: intlWrapper(),
    })
  }

  it('runs the chip each second through its first minute, then each minute', () => {
    const { result } = renderElapsed(
      { active: true, elapsedMs: 57_000 },
      'chip'
    )
    expect(result.current).toBe('57s')
    act(() => vi.advanceTimersByTime(1000))
    expect(result.current).toBe('58s')
    act(() => vi.advanceTimersByTime(2000))
    expect(result.current).toBe('1m')
    act(() => vi.advanceTimersByTime(59_000))
    expect(result.current).toBe('1m')
    act(() => vi.advanceTimersByTime(1000))
    expect(result.current).toBe('2m')
  })

  it('runs the panel each second', () => {
    const { result } = renderElapsed(
      { active: true, elapsedMs: 2_762_000 },
      'panel'
    )
    expect(result.current).toBe('46m 2s')
    act(() => vi.advanceTimersByTime(1000))
    expect(result.current).toBe('46m 3s')
  })

  it('stands still while paused, and starts again from each new snapshot', () => {
    const { result, rerender } = renderElapsed(
      { paused: true, elapsedMs: 90_000 },
      'panel'
    )
    act(() => vi.advanceTimersByTime(5000))
    expect(result.current).toBe('1m 30s')

    rerender({ status: { active: true, elapsedMs: 90_000 }, clock: 'panel' })
    expect(result.current).toBe('1m 30s')
    act(() => vi.advanceTimersByTime(2000))
    expect(result.current).toBe('1m 32s')
    rerender({ status: { active: true, elapsedMs: 200_000 }, clock: 'panel' })
    expect(result.current).toBe('3m 20s')
    act(() => vi.advanceTimersByTime(1000))
    expect(result.current).toBe('3m 21s')
  })

  it('leaves out a pause the machine reports with the time it paused at', () => {
    const { result, rerender } = renderElapsed(
      { active: true, elapsedMs: 60_000 },
      'panel'
    )
    act(() => vi.advanceTimersByTime(3000))
    rerender({ status: { paused: true, elapsedMs: 63_000 }, clock: 'panel' })
    act(() => vi.advanceTimersByTime(120_000))
    expect(result.current).toBe('1m 3s')

    rerender({ status: { active: true, elapsedMs: 63_000 }, clock: 'panel' })
    expect(result.current).toBe('1m 3s')
    act(() => vi.advanceTimersByTime(4000))
    expect(result.current).toBe('1m 7s')
  })

  it('counts from when the caller mounted', () => {
    const status = { active: true, elapsedMs: 10_000 }
    const first = renderElapsed(status, 'panel')
    act(() => vi.advanceTimersByTime(4000))
    const later = renderElapsed(status, 'panel')
    expect(first.result.current).toBe('14s')
    expect(later.result.current).toBe('10s')
  })
})

describe('goalFacts', () => {
  const t = createTranslator({
    locale: 'en',
    messages: en,
    namespace: 'agents',
  })
  const format = createFormatter({ locale: 'en', timeZone: 'UTC' })

  it('follows the working time with the turns and tokens once there are any', () => {
    expect(goalFacts('46m 2s', running, t, format)).toEqual([
      '46m 2s',
      '2 turns checked',
      '9.1K tokens',
    ])
    expect(goalFacts('5s', { turns: 1, tokens: 1_240_000 }, t, format)).toEqual(
      ['5s', '1 turn checked', '1.2M tokens']
    )
    expect(goalFacts('5s', { turns: 0, tokens: 0 }, t, format)).toEqual(['5s'])
    expect(goalFacts('5s', {}, t, format)).toEqual(['5s'])
  })

  it('says it in the reader’s language', () => {
    const tJa = createTranslator({
      locale: 'ja',
      messages: ja,
      namespace: 'agents',
    })
    const formatJa = createFormatter({ locale: 'ja', timeZone: 'UTC' })
    expect(
      goalFacts('5秒', { turns: 3, tokens: 12_000 }, tJa, formatJa)
    ).toEqual([
      '5秒',
      tJa('detail.goalPanel.turns', { count: 3 }),
      tJa('detail.goalPanel.tokens', { tokens: '1.2万' }),
    ])
  })
})
