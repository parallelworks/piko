// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { hostApi, intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { useRewind, useRewindKey } from './rewind'

const session = '/api/code/machines/m1/sessions/s1'
const point: Schemas['RewindCheckpoint'] = {
  id: 'checkpoint-1',
  createdAt: '2026-11-12T10:00:00Z',
  prompt: 'Fix the tests',
  hasChanges: true,
}

describe('useRewindKey', () => {
  afterEach(() => vi.useRealTimers())

  it('needs two Escapes within two seconds while rewind stays available', () => {
    vi.useFakeTimers()
    const open = vi.fn()
    const { result, rerender } = renderHook(
      enabled => useRewindKey(enabled, open),
      { initialProps: true }
    )
    act(() => result.current.escape())
    expect(result.current.armed).toBe(true)
    act(() => {
      vi.advanceTimersByTime(2000)
    })
    expect(result.current.armed).toBe(false)
    act(() => result.current.escape())
    rerender(false)
    act(() => result.current.escape())
    rerender(true)
    act(() => result.current.escape())
    expect(open).not.toHaveBeenCalled()
    act(() => result.current.escape())
    expect(open).toHaveBeenCalledOnce()
    expect(result.current.armed).toBe(false)
  })
})

function panel(available = true) {
  const host = hostApi()
  host.state.routes[`GET ${session}/checkpoints`] = { body: [point] }
  const conversation = { restorePrompt: vi.fn(), refetch: vi.fn() }
  const notify = vi.fn()
  const onClose = vi.fn()
  const hook = renderHook(
    enabled =>
      useRewind({
        api: host.api,
        machine: 'm1',
        sessionId: 's1',
        available: enabled,
        conversation,
        notify,
        onClose,
      }),
    { initialProps: available, wrapper: intlWrapper() }
  )
  return { ...hook, host, conversation, notify, onClose }
}

describe('useRewind', () => {
  it('reads only when available and offers only modes that the checkpoint supports', async () => {
    const { result, rerender, host } = panel(false)
    expect(host.calls).toHaveLength(0)
    rerender(true)
    await waitFor(() => expect(result.current.points).toEqual([point]))
    act(() => result.current.select({ ...point, hasChanges: false }))
    expect(result.current.modes).toEqual(['conversation'])
    act(() => result.current.setMode('code'))
    expect(result.current.mode).toBe('conversation')
    act(() => result.current.select({ ...point, summarized: true }))
    expect(result.current.modes).toEqual(['code'])
    expect(result.current.mode).toBe('code')
    rerender(false)
    await act(() => result.current.restore())
    expect(host.posts(`${session}/rewind`)).toHaveLength(0)
  })

  it.each(['conversation', 'code', 'code_and_conversation'])(
    'restores %s only once and updates just what changed',
    async mode => {
      const { result, host, conversation, notify, onClose } = panel()
      host.state.routes[`POST ${session}/rewind`] = {
        body: { mode, filesRestored: 2, prompt: 'Original prompt' },
      }
      await waitFor(() => expect(result.current.points).toEqual([point]))
      act(() => result.current.select(point))
      expect(result.current.mode).toBe('conversation')
      act(() => result.current.setMode(mode))
      await act(async () => {
        await Promise.all([result.current.restore(), result.current.restore()])
      })
      expect(host.posts(`${session}/rewind`).map(p => p.body)).toEqual([
        { checkpointId: point.id, mode },
      ])
      expect(conversation.restorePrompt.mock.calls).toEqual(
        mode === 'code' ? [] : [['Original prompt']]
      )
      expect(conversation.refetch).toHaveBeenCalledTimes(
        mode === 'code' ? 0 : 1
      )
      expect(notify).toHaveBeenCalledTimes(mode === 'conversation' ? 0 : 1)
      expect(onClose).toHaveBeenCalledOnce()
    }
  )

  it('keeps a refused restore open without changing the composer', async () => {
    const { result, host, conversation, notify, onClose } = panel()
    const problem = { code: 'agents_rewind_read_only' }
    host.state.routes[`POST ${session}/rewind`] = { status: 403, body: problem }
    await waitFor(() => expect(result.current.points).toEqual([point]))
    act(() => result.current.select(point))
    act(() => result.current.setMode('code_and_conversation'))
    await act(() => result.current.restore())
    expect(result.current.error).toEqual(problem)
    expect(result.current.saving).toBe(false)
    expect(conversation.restorePrompt).not.toHaveBeenCalled()
    expect(conversation.refetch).not.toHaveBeenCalled()
    expect(notify).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })
})
