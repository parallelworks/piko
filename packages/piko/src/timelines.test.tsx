// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { rewind as text } from '../locales/en/agents.json'
import { heldAnswers } from '../test/fakeApi'
import { hostApi, intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { useRewind } from './rewind'

const path = '/api/code/machines/m1/sessions/s1'
const prompt: Schemas['RewindCheckpoint'] = {
  id: 'p1',
  prompt: 'Fix the tests',
  createdAt: '2026-09-30T12:30:00Z',
  hasChanges: true,
}
const saved = { ...prompt, id: 't2', timeline: true, prompt: 'Newer' }
const empty = { ...saved, id: 't1', prompt: '', hasChanges: false }
const reply = {
  mode: 'conversation',
  prompt: 'prompt from the machine',
  filesRestored: 0,
  undoId: 'original',
}
const initialProps = {
  machine: 'm1',
  sessionId: 's1',
  available: true,
  open: true,
}

async function picker(points = [prompt, saved, empty]) {
  const { api, calls, posts, state } = hostApi()
  const endpoint = `POST ${path}/rewind`
  state.routes[`GET ${path}/checkpoints`] = { body: points }
  state.routes[endpoint] = { body: reply }
  for (const { id } of points) {
    state.routes[`GET ${path}/checkpoints/${id}/files`] = {
      status: 422,
      body: { code: 'agents_rewind_preview_unsupported' },
    }
  }
  const conversation = { restorePrompt: vi.fn(), refetch: vi.fn() }
  const notify = vi.fn()
  const onClose = vi.fn()
  const dismiss = vi.fn()
  const undo = {
    offer: vi.fn((_message: string, _run: () => void) => dismiss),
    onError: vi.fn(),
  }
  const { result, rerender, unmount } = renderHook(
    props => useRewind({ api, ...props, conversation, notify, undo, onClose }),
    { initialProps, wrapper: intlWrapper() }
  )
  await waitFor(() => expect(result.current.points).toEqual(points))
  expect(calls[0]?.query).toEqual({ timelines: 'true' })
  return {
    result,
    rerender,
    unmount,
    conversation,
    notify,
    onClose,
    undo,
    dismiss,
    answer: (next: (typeof state.routes)[string]) => {
      state.routes[endpoint] = next
    },
    requests: () => posts(`${path}/rewind`).map(call => call.body),
    select: (point = prompt) => act(() => result.current.select(point)),
    restore: async () => {
      await waitFor(() => expect(result.current.ready).toBe(true))
      await act(() => result.current.restore())
    },
    runUndo: () => {
      const offered = undo.offer.mock.calls[0]
      expect(offered).toBeDefined()
      act(() => offered?.[1]())
    },
  }
}

it('keeps prompts and saved timelines apart in their machine order', async () => {
  const { result } = await picker()
  expect(result.current.tab).toBe('prompts')
  expect(result.current.groups.map(group => group.points)).toEqual([
    [prompt],
    [saved, empty],
  ])
  expect(result.current.label(empty)).toBe(text.emptyTimeline)
  expect(result.current.label({ ...prompt, prompt: '' })).toBe(text.untitled)
})

it.each([
  { point: saved, mode: 'code_and_conversation', filesRestored: 3 },
  { point: empty, mode: 'conversation', filesRestored: 0 },
])(
  'switches to $point.id with $mode and no prompt handoff',
  async ({ point, mode, filesRestored }) => {
    const view = await picker([point])
    expect(view.result.current.tab).toBe('timelines')
    view.select(point)
    expect(view.result.current.modes).toEqual([mode])
    act(() => view.result.current.setMode('code'))
    view.answer({ body: { ...reply, mode, filesRestored } })
    await view.restore()
    expect(view.requests()).toEqual([{ checkpointId: point.id, mode }])
    expect(view.conversation.restorePrompt).not.toHaveBeenCalled()
    expect(view.conversation.refetch).toHaveBeenCalledOnce()
    expect(view.onClose).toHaveBeenCalledOnce()
    expect(view.undo.offer).toHaveBeenCalledWith(
      text.switched,
      expect.any(Function)
    )
  }
)

it.each([
  { mode: 'conversation', filesRestored: 0, undoMode: 'conversation' },
  { mode: 'code_and_conversation', filesRestored: 0, undoMode: 'conversation' },
  { mode: 'code', filesRestored: 2, undoMode: 'code_and_conversation' },
])(
  'undoes $mode once using the files actually restored',
  async ({ mode, filesRestored, undoMode }) => {
    const view = await picker()
    view.select()
    act(() => view.result.current.setMode(mode))
    view.answer({ body: { ...reply, mode, filesRestored } })
    await view.restore()
    view.rerender({ ...initialProps, open: false })
    expect(view.result.current.point).toBeUndefined()
    view.answer({ body: { ...reply, mode: undoMode, undoId: 'redo' } })
    view.runUndo()
    view.runUndo()
    await waitFor(() => expect(view.notify).toHaveBeenCalledWith(text.undone))
    view.runUndo()
    expect(view.requests()).toEqual([
      { checkpointId: prompt.id, mode },
      { checkpointId: reply.undoId, mode: undoMode },
    ])
    expect(view.undo.offer).toHaveBeenCalledOnce()
    expect(view.onClose).toHaveBeenCalledOnce()
    expect(view.conversation.refetch).toHaveBeenCalledTimes(
      mode === 'code' ? 1 : 2
    )
    expect(view.conversation.restorePrompt.mock.calls).toEqual(
      mode === 'code' ? [] : [[reply.prompt]]
    )
  }
)

it('keeps ordinary summarized prompts code-only on older machines without Undo', async () => {
  const view = await picker()
  view.select({ ...prompt, summarized: true })
  expect(view.result.current.modes).toEqual(['code'])
  view.answer({
    body: { mode: 'code', filesRestored: 1, prompt: prompt.prompt },
  })
  await view.restore()
  expect(view.notify).toHaveBeenCalledWith('Restored 1 file.')
  expect(view.undo.offer).not.toHaveBeenCalled()
})

it.each([
  { available: false },
  { sessionId: 's2' },
  { machine: 'm2' },
  { open: true },
])('retires the Undo action on %j', async change => {
  const view = await picker()
  view.select()
  await view.restore()
  const closed = { ...initialProps, open: false }
  view.rerender(closed)
  view.rerender({ ...closed, ...change })
  expect(view.dismiss).toHaveBeenCalledOnce()
  view.runUndo()
  expect(view.requests()).toHaveLength(1)
})

it('guards a duplicate submission and ignores the late answer for another session', async () => {
  const view = await picker()
  const held = heldAnswers()
  view.answer(held.answer)
  view.select()
  let first: Promise<void> | undefined
  act(() => {
    first = view.result.current.restore()
    void view.result.current.restore()
  })
  await waitFor(() => expect(held.held).toHaveLength(1))
  expect(view.result.current.saving).toBe(true)
  view.rerender({ ...initialProps, sessionId: 's2', open: false })
  await act(async () => {
    held.release({ body: reply })
    await first
  })
  expect(view.requests()).toHaveLength(1)
  expect(view.result.current.saving).toBe(false)
  expect(view.conversation.restorePrompt).not.toHaveBeenCalled()
  expect(view.conversation.refetch).not.toHaveBeenCalled()
  expect(view.onClose).not.toHaveBeenCalled()
  expect(view.undo.offer).not.toHaveBeenCalled()
})

it('refuses even a previously enabled confirmation once busy', async () => {
  const view = await picker()
  view.select()
  const confirm = view.result.current.restore
  view.rerender({ ...initialProps, available: false })
  await act(confirm)
  expect(view.requests()).toHaveLength(0)
})

it('reports a refused Undo outside the closed picker and leaves the current draft alone', async () => {
  const view = await picker()
  view.select(saved)
  await view.restore()
  view.rerender({ ...initialProps, open: false })
  const error = { code: 'session_busy' }
  view.answer({ status: 409, body: error })
  view.runUndo()
  await waitFor(() => expect(view.undo.onError).toHaveBeenCalledWith(error))
  expect(view.conversation.refetch).toHaveBeenCalledOnce()
  expect(view.conversation.restorePrompt).not.toHaveBeenCalled()
  expect(view.notify).not.toHaveBeenCalled()
})
