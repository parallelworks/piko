// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import { fakeApi, type Reply } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import {
  type PwCodePresence,
  recapAfterLeavingMs,
  recapAfterTurnMs,
  useAwayRecap,
} from './useAwayRecap'

/** The reader's presence as a host reports it, and the reader coming and going. */
function fakePresence() {
  let away = false
  const watchers = new Set<{ leave: () => void; back: () => void }>()
  const presence: PwCodePresence = {
    away: () => away,
    watch: on => {
      watchers.add(on)
      return () => {
        watchers.delete(on)
      }
    },
  }
  return {
    presence,
    watching: () => watchers.size,
    leave: () =>
      act(() => {
        away = true
        for (const on of watchers) {
          on.leave()
        }
      }),
    comeBack: () =>
      act(() => {
        away = false
        for (const on of watchers) {
          on.back()
        }
      }),
  }
}

type Props = {
  turnEndSeq: number | undefined
  idle: boolean
  draft?: string
}

function render(
  initial: Partial<Props> = {},
  answer: () => Reply | Promise<Reply> = () => ({})
) {
  const fake = fakeApi(answer)
  const api = createPwCodeApi(fake.client)
  const reader = fakePresence()
  const hook = renderHook(
    ({ turnEndSeq, idle, draft = '' }: Props) =>
      useAwayRecap({
        api,
        machine: 'm1',
        sessionId: 's1',
        turnEndSeq,
        idle,
        drafting: () => draft !== '',
        presence: reader.presence,
      }),
    { initialProps: { turnEndSeq: undefined, idle: true, ...initial } }
  )
  const asked = () => fake.calls.filter(c => c.method === 'POST')
  return { hook, reader, asked, calls: fake.calls }
}

function advance(ms: number) {
  act(() => {
    vi.advanceTimersByTime(ms)
  })
}

describe('useAwayRecap', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('asks once a turn it saw end has rested two minutes while the reader is away', async () => {
    const { hook, reader, asked } = render()
    reader.leave()
    hook.rerender({ turnEndSeq: 5, idle: true })
    advance(recapAfterTurnMs - 1)
    expect(asked()).toEqual([])
    advance(1)
    await vi.waitFor(() => expect(asked()).toHaveLength(1))
    expect(asked()[0]?.path).toBe('/api/code/machines/m1/sessions/s1/recap')
  })

  it('asks soon after the reader leaves a turn that ended long before', async () => {
    const { hook, reader, asked } = render()
    hook.rerender({ turnEndSeq: 5, idle: true })
    advance(recapAfterTurnMs * 2)
    reader.leave()
    advance(recapAfterLeavingMs - 1)
    expect(asked()).toEqual([])
    advance(1)
    await vi.waitFor(() => expect(asked()).toHaveLength(1))
  })

  it('counts a reader who was already away when the session opened', async () => {
    const reader = fakePresence()
    reader.leave()
    const fake = fakeApi()
    const api = createPwCodeApi(fake.client)
    renderHook(() =>
      useAwayRecap({
        api,
        machine: 'm1',
        sessionId: 's1',
        turnEndSeq: 5,
        idle: true,
        drafting: () => false,
        presence: reader.presence,
      })
    )
    advance(recapAfterTurnMs)
    await vi.waitFor(() => expect(fake.calls).toHaveLength(1))
  })

  it.each([
    { name: 'before it saw a turn end', props: {} },
    {
      name: 'over a message being typed',
      props: { turnEndSeq: 5, draft: 'half a thought' },
    },
    {
      name: 'while the session is not resting between turns',
      props: { turnEndSeq: 5, idle: false },
    },
  ])('asks nothing $name', async ({ props }) => {
    const { reader, asked } = render(props)
    reader.leave()
    advance(recapAfterTurnMs * 2)
    await act(async () => {})
    expect(asked()).toEqual([])
  })

  it('asks nothing once the reader is back before the wait ends', async () => {
    const { hook, reader, asked } = render()
    reader.leave()
    hook.rerender({ turnEndSeq: 5, idle: true })
    advance(recapAfterTurnMs / 2)
    reader.comeBack()
    advance(recapAfterTurnMs)
    await act(async () => {})
    expect(asked()).toEqual([])
  })

  it('counts a turn end once, however often the transcript is rebuilt', async () => {
    const { hook, reader, asked } = render({ turnEndSeq: 5 })
    reader.leave()
    advance(recapAfterTurnMs / 2)
    hook.rerender({ turnEndSeq: undefined, idle: true })
    hook.rerender({ turnEndSeq: 5, idle: true })
    advance(recapAfterTurnMs / 2)
    await vi.waitFor(() => expect(asked()).toHaveLength(1))
  })

  it('stops the recap being written, and the watching, when the session is left', async () => {
    const { hook, reader, calls } = render(
      { turnEndSeq: 5 },
      () => new Promise(() => {})
    )
    expect(reader.watching()).toBe(1)
    reader.leave()
    advance(recapAfterTurnMs)
    await vi.waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]?.signal.aborted).toBe(false)
    hook.unmount()
    expect(calls[0]?.signal.aborted).toBe(true)
    expect(reader.watching()).toBe(0)
  })
})
