// @vitest-environment jsdom
import type {
  ComposerRecall,
  RecalledMessage,
  TakeBackBox,
} from '@parallelworks/ui/ai/headless'
import { act, renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { usePwCodeTakeBack, usePwCodeTakeHandedBack } from './useTakeBack'

describe('usePwCodeTakeHandedBack', () => {
  function handedBack(
    initial: {
      handedBack?: number
      handedBackShown?: boolean
      took?: boolean
      shown?: boolean
      holdsImages?: boolean
    } = {}
  ) {
    const take = vi.fn(async (_options?: { ifEmpty?: boolean }) =>
      Promise.resolve(initial.took ?? true)
    )
    const dropShownHandedBack = vi.fn()
    const props = {
      handedBack: 0,
      handedBackShown: false,
      shown: true,
      holdsImages: false,
      ...initial,
    }
    const hook = renderHook(
      p =>
        usePwCodeTakeHandedBack(
          // A new function each render, as a host's arrow is.
          options => take(options),
          {
            handedBack: p.handedBack,
            handedBackShown: p.handedBackShown,
            dropShownHandedBack,
          },
          { shown: p.shown, holdsImages: p.holdsImages }
        ),
      { initialProps: props }
    )
    return { take, dropShownHandedBack, hook, props }
  }

  it('takes back into the composer as the count grows', async () => {
    const { take, dropShownHandedBack, hook, props } = handedBack()
    expect(take).not.toHaveBeenCalled()
    await act(async () => hook.rerender({ ...props, handedBack: 1 }))
    expect(take).toHaveBeenCalledTimes(1)
    expect(take).toHaveBeenCalledWith(undefined)
    await act(async () => hook.rerender({ ...props, handedBack: 2 }))
    expect(take).toHaveBeenCalledTimes(2)
    expect(dropShownHandedBack).not.toHaveBeenCalled()
  })

  it('takes a failed turn’s message back only into an empty composer, and lets it go when nothing came back', async () => {
    const { take, dropShownHandedBack, hook, props } = handedBack({
      handedBackShown: true,
      took: false,
    })
    await act(async () => hook.rerender({ ...props, handedBack: 1 }))
    expect(take).toHaveBeenCalledWith({ ifEmpty: true })
    expect(dropShownHandedBack).toHaveBeenCalledTimes(1)
  })

  it('keeps a failed turn’s message that came back', async () => {
    const { take, dropShownHandedBack, hook, props } = handedBack({
      handedBackShown: true,
    })
    await act(async () => hook.rerender({ ...props, handedBack: 1 }))
    expect(take).toHaveBeenCalledWith({ ifEmpty: true })
    expect(dropShownHandedBack).not.toHaveBeenCalled()
  })

  it('lets a failed turn’s message go at once while the host holds images', async () => {
    const { take, dropShownHandedBack, hook, props } = handedBack({
      handedBackShown: true,
      holdsImages: true,
    })
    await act(async () => hook.rerender({ ...props, handedBack: 1 }))
    expect(take).not.toHaveBeenCalled()
    expect(dropShownHandedBack).toHaveBeenCalledTimes(1)
  })

  it('waits while the composer is not drawn, and takes back once it is', async () => {
    const { take, hook, props } = handedBack({ shown: false })
    await act(async () => hook.rerender({ ...props, handedBack: 1 }))
    expect(take).not.toHaveBeenCalled()
    await act(async () =>
      hook.rerender({ ...props, handedBack: 1, shown: true })
    )
    expect(take).toHaveBeenCalledTimes(1)
  })

  it('does not take again when only something else changes', async () => {
    const { take, dropShownHandedBack, hook, props } = handedBack({
      handedBack: 1,
    })
    await act(async () => {})
    expect(take).toHaveBeenCalledTimes(1)
    await act(async () => hook.rerender({ ...props, handedBackShown: true }))
    await act(async () =>
      hook.rerender({ ...props, handedBackShown: true, holdsImages: true })
    )
    expect(take).toHaveBeenCalledTimes(1)
    expect(dropShownHandedBack).not.toHaveBeenCalled()
  })
})

describe('usePwCodeTakeBack', () => {
  function composerBox(initial = '') {
    const state = { text: initial }
    const box: TakeBackBox = {
      holds: () => state.text.trim() !== '',
      put: vi.fn((text: string) => {
        state.text = text
      }),
    }
    return { state, box }
  }

  function recalling(messages: RecalledMessage[]): ComposerRecall {
    return {
      available: true,
      take: vi.fn(async () => Promise.resolve(messages)),
      placed: vi.fn(),
    }
  }

  it('takes back on ↑ in an empty box, putting what came back in it', async () => {
    const recall = recalling([{ text: 'also the docs' }])
    const { state, box } = composerBox()
    const { result } = renderHook(() => usePwCodeTakeBack(recall, box))
    let own = false
    await act(async () => {
      own = result.current.handleKey({ key: 'ArrowUp' }, '')
    })
    expect(own).toBe(true)
    expect(recall.take).toHaveBeenCalledTimes(1)
    expect(box.put).toHaveBeenCalledWith('also the docs', [])
    expect(state.text).toBe('also the docs')
    expect(recall.placed).toHaveBeenCalledWith([{ text: 'also the docs' }])
  })

  it('reads the newest recall and box without starting over', async () => {
    const firstBox = composerBox().box
    const { box } = composerBox()
    const first = recalling([{ text: 'first' }])
    const newest = recalling([{ text: 'newest' }])
    const { result, rerender } = renderHook(
      ({ recall, box }) => usePwCodeTakeBack(recall, box),
      { initialProps: { recall: first, box: firstBox } }
    )
    const takeBack = result.current
    rerender({ recall: newest, box })
    expect(result.current).toBe(takeBack)
    await act(async () => {
      expect(await result.current.take()).toBe(true)
    })
    expect(first.take).not.toHaveBeenCalled()
    expect(newest.take).toHaveBeenCalledTimes(1)
    expect(firstBox.put).not.toHaveBeenCalled()
    expect(box.put).toHaveBeenCalledWith('newest', [])
  })

  it('takes nothing into a box that holds something when asked for an empty one', async () => {
    const recall = recalling([{ text: 'also the docs', shown: true }])
    const { box } = composerBox('and the tests')
    const { result } = renderHook(() => usePwCodeTakeBack(recall, box))
    await act(async () => {
      expect(await result.current.take({ ifEmpty: true })).toBe(false)
    })
    expect(recall.take).not.toHaveBeenCalled()
    expect(box.put).not.toHaveBeenCalled()
  })

  it('composes with usePwCodeTakeHandedBack, letting a failed turn’s message go for what was typed', async () => {
    const recall = recalling([{ text: 'also the docs', shown: true }])
    const { box } = composerBox('and the tests')
    const dropShownHandedBack = vi.fn()
    const composer = {
      handedBack: 0,
      handedBackShown: true,
      dropShownHandedBack,
    }
    const { rerender } = renderHook(
      ({ handedBack }) => {
        const takeBack = usePwCodeTakeBack(recall, box)
        usePwCodeTakeHandedBack(takeBack.take, { ...composer, handedBack })
      },
      { initialProps: { handedBack: 0 } }
    )
    await act(async () => rerender({ handedBack: 1 }))
    expect(recall.take).not.toHaveBeenCalled()
    expect(dropShownHandedBack).toHaveBeenCalledTimes(1)
  })
})
