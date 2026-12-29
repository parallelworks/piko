// @vitest-environment jsdom
import { createTakeBack, joinPastes } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import { hostApi, intlWrapper } from '../test/sessionHost'
import type { Schemas } from './apiClient'
import { useRewind, useRewindKey } from './rewind'
import { pasteRefs } from './sessionsApi'
import type { PwCodeTakenBack } from './useTranscript'

const session = '/api/code/machines/m1/sessions/s1'
const point: Schemas['RewindCheckpoint'] = {
  id: 'checkpoint-1',
  createdAt: '2026-11-12T10:00:00Z',
  prompt: 'Fix the tests',
  hasChanges: true,
}

const filesRoute = `GET ${session}/checkpoints/${point.id}/files`
const olderMachine = {
  status: 422,
  body: { code: 'agents_rewind_preview_unsupported' },
}
const change = {
  path: 'main.go',
  status: 'modified' as const,
  added: 1,
  removed: 1,
}
const preview = (
  over: Partial<Schemas['AgentRewindFiles']> = {}
): Schemas['AgentRewindFiles'] => ({
  revision: 'r1',
  changes: { files: [change] },
  skipped: [{ path: '/tmp/notes.txt', reason: 'outside_workspace' }],
  ...over,
})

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
  host.state.routes[filesRoute] = olderMachine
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
      await waitFor(() => expect(result.current.ready).toBe(true))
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

  describe('of a prompt with a paste', () => {
    const label = '[Pasted text #1 +3 lines]'
    // As the machine records it for a skill's subagent, without the text.
    const paste = { placeholder: label, id: 1, lines: 3, bytes: 31 }
    const reply = {
      mode: 'conversation',
      filesRestored: 0,
      prompt: '/review high + old\n- new',
    }

    /** What the composer sends of the prompt the rewind gave back. */
    async function resent(body: object) {
      const { result, host, conversation } = panel()
      host.state.routes[`POST ${session}/rewind`] = { body }
      await waitFor(() => expect(result.current.points).toEqual([point]))
      act(() => result.current.select(point))
      await act(() => result.current.restore())
      expect(conversation.restorePrompt).toHaveBeenCalledOnce()
      const back: string | PwCodeTakenBack =
        conversation.restorePrompt.mock.calls[0]?.[0]
      const put = vi.fn()
      await createTakeBack({
        recall: () => ({
          available: true,
          take: () =>
            Promise.resolve([typeof back === 'string' ? { text: back } : back]),
        }),
        box: () => ({ holds: () => false, put }),
      }).take()
      const [text, pastes] = put.mock.calls[0] ?? []
      return { text: joinPastes(text, pastes), ...pasteRefs(pastes) }
    }

    it('gives back the label and its reference', async () => {
      expect(
        await resent({
          ...reply,
          typed: `/review high ${label}`,
          pastes: [paste],
        })
      ).toEqual({
        text: `/review high\n\n${label}`,
        pastes: [{ placeholder: label, id: 1 }],
      })
    })

    it('says which paste is gone, where the machine no longer holds it', async () => {
      const typed = `/review high ${label} (no longer saved; paste it again)`
      expect(await resent({ ...reply, typed })).toEqual({ text: typed })
    })

    it('gives back the text from a platform that passes on no references', async () => {
      expect(await resent(reply)).toEqual({ text: reply.prompt })
    })
  })

  it('keeps a refused restore open without changing the composer', async () => {
    const { result, host, conversation, notify, onClose } = panel()
    const problem = { code: 'agents_rewind_read_only' }
    host.state.routes[`POST ${session}/rewind`] = { status: 403, body: problem }
    await waitFor(() => expect(result.current.points).toEqual([point]))
    act(() => result.current.select(point))
    act(() => result.current.setMode('code_and_conversation'))
    await waitFor(() => expect(result.current.ready).toBe(true))
    await act(() => result.current.restore())
    expect(result.current.error).toEqual(problem)
    expect(result.current.saving).toBe(false)
    expect(conversation.restorePrompt).not.toHaveBeenCalled()
    expect(conversation.refetch).not.toHaveBeenCalled()
    expect(notify).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('the files a rewind restores', () => {
  const choose = async (
    files: { status?: number; body: unknown },
    over: Partial<Schemas['RewindCheckpoint']> = {},
    mode = 'code_and_conversation'
  ) => {
    const shown = panel()
    shown.host.state.routes[filesRoute] = files
    await waitFor(() => expect(shown.result.current.points).toEqual([point]))
    act(() => shown.result.current.select({ ...point, ...over }))
    act(() => shown.result.current.setMode(mode))
    await waitFor(() =>
      expect(shown.result.current.files?.loading).not.toBe(true)
    )
    return shown
  }
  const reads = (host: ReturnType<typeof hostApi>) =>
    host.calls.filter(call => call.path.endsWith('/files')).length

  it('are read only once files are involved, and accepted by their revision', async () => {
    const { result, host, notify, onClose } = await choose(
      { body: preview() },
      {},
      'conversation'
    )
    expect(result.current.files).toBeUndefined()
    expect(result.current.ready).toBe(true)
    expect(reads(host)).toBe(0)

    act(() => result.current.setMode('code_and_conversation'))
    expect(result.current.ready).toBe(false)
    await act(() => result.current.restore())
    expect(host.posts(`${session}/rewind`)).toHaveLength(0)

    await waitFor(() => expect(result.current.ready).toBe(true))
    expect(result.current.files).toMatchObject({
      changes: [change],
      changesTitle: '1 file will be restored',
      skipped: [
        { path: '/tmp/notes.txt', reason: "Outside the session's folder" },
      ],
      skippedTitle: "1 file can't be restored from here",
      warning:
        'Restoring files can overwrite edits you made since this prompt.',
    })
    host.state.routes[`POST ${session}/rewind`] = {
      body: {
        mode: 'code_and_conversation',
        filesRestored: 1,
        filesSkipped: 1,
        prompt: 'Original prompt',
      },
    }
    await act(() => result.current.restore())
    expect(host.posts(`${session}/rewind`).map(p => p.body)).toEqual([
      { checkpointId: point.id, mode: 'code_and_conversation', revision: 'r1' },
    ])
    expect(notify).toHaveBeenCalledExactlyOnceWith(
      'Restored 1 file. 1 file was left as it is.'
    )
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('are shown again when they changed since the preview, for the reader to accept', async () => {
    const { result, host, onClose } = await choose({ body: preview() })
    const changed = { code: 'agents_rewind_files_changed' }
    host.state.routes[`POST ${session}/rewind`] = { status: 409, body: changed }
    host.state.routes[filesRoute] = {
      body: preview({ revision: 'r2', skipped: [] }),
    }
    await act(() => result.current.restore())
    expect(result.current.error).toEqual(changed)
    expect(onClose).not.toHaveBeenCalled()
    await waitFor(() => expect(result.current.files?.skipped).toEqual([]))
    await waitFor(() => expect(result.current.ready).toBe(true))
    await act(() => result.current.restore())
    expect(
      host
        .posts(`${session}/rewind`)
        .map(p => (p.body as { revision?: string }).revision)
    ).toEqual(['r1', 'r2'])
  })

  it.each([
    ['none can be restored', { changes: { files: [] } }, false, false],
    ['none changed', { changes: { files: [] }, skipped: [] }, false, true],
  ])(
    'leave nothing to confirm for code alone when %s',
    async (_name, over, code, both) => {
      const { result, host } = await choose({ body: preview(over) }, {}, 'code')
      expect(result.current.ready).toBe(code)
      expect(result.current.files?.note).toBeTruthy()
      expect(result.current.files?.warning).toBeUndefined()
      await act(() => result.current.restore())
      expect(host.posts(`${session}/rewind`)).toHaveLength(0)
      act(() => result.current.setMode('code_and_conversation'))
      await waitFor(() => expect(result.current.files?.loading).toBe(false))
      expect(result.current.ready).toBe(both)
      act(() => result.current.setMode('conversation'))
      expect(result.current.ready).toBe(true)
    }
  )

  it.each(['agents_rewind_preview_unsupported', 'not_found'])(
    'are restored without a preview when the answer is %s',
    async code => {
      const { result, host } = await choose({ status: 422, body: { code } })
      expect(result.current.files).toMatchObject({
        error: undefined,
        changes: [],
        skipped: [],
        note: undefined,
        warning:
          'Restoring files can overwrite edits you made since this prompt.',
      })
      expect(result.current.ready).toBe(true)
      host.state.routes[`POST ${session}/rewind`] = {
        body: { mode: 'code_and_conversation', filesRestored: 2, prompt: '' },
      }
      await act(() => result.current.restore())
      expect(host.posts(`${session}/rewind`).map(p => p.body)).toEqual([
        { checkpointId: point.id, mode: 'code_and_conversation' },
      ])
    }
  )

  it('are not restored when the preview is refused, and can be asked for again', async () => {
    const problem = { code: 'agents_rewind_read_only' }
    const { result, host } = await choose({ status: 403, body: problem })
    expect(result.current.files?.error).toEqual(problem)
    expect(result.current.ready).toBe(false)
    await act(() => result.current.restore())
    expect(host.posts(`${session}/rewind`)).toHaveLength(0)
    host.state.routes[filesRoute] = { body: preview() }
    act(() => result.current.files?.retry())
    await waitFor(() => expect(result.current.ready).toBe(true))
    expect(result.current.files?.error).toBeUndefined()
  })

  it('are undone as the machine says, even when none had to change', async () => {
    const host = hostApi()
    host.state.routes[`GET ${session}/checkpoints`] = { body: [point] }
    host.state.routes[filesRoute] = {
      body: preview({ changes: { files: [] }, skipped: [] }),
    }
    host.state.routes[`POST ${session}/rewind`] = {
      body: {
        mode: 'code_and_conversation',
        filesRestored: 0,
        prompt: '',
        undoId: 'original',
        undoMode: 'code_and_conversation',
      },
    }
    const offer = vi.fn((_message: string, _run: () => void) => () => {})
    const { result } = renderHook(
      () =>
        useRewind({
          api: host.api,
          machine: 'm1',
          sessionId: 's1',
          available: true,
          conversation: { restorePrompt: vi.fn(), refetch: vi.fn() },
          notify: vi.fn(),
          undo: { offer, onError: vi.fn() },
          onClose: vi.fn(),
        }),
      { wrapper: intlWrapper() }
    )
    await waitFor(() => expect(result.current.points).toEqual([point]))
    act(() => result.current.select(point))
    act(() => result.current.setMode('code_and_conversation'))
    await waitFor(() => expect(result.current.files?.loading).toBe(false))
    await act(() => result.current.restore())
    expect(offer.mock.calls[0]?.[0]).toBe('Conversation rewound.')
    act(() => offer.mock.calls[0]?.[1]())
    await waitFor(() =>
      expect(host.posts(`${session}/rewind`).at(-1)?.body).toEqual({
        checkpointId: 'original',
        mode: 'code_and_conversation',
      })
    )
  })

  it('are previewed for a saved timeline too', async () => {
    const { result, host, notify } = await choose(
      { body: preview() },
      { timeline: true }
    )
    expect(result.current.files?.warning).toBe(
      'Restoring files can overwrite your current edits.'
    )
    host.state.routes[`POST ${session}/rewind`] = {
      body: {
        mode: 'code_and_conversation',
        filesRestored: 1,
        filesSkipped: 2,
        prompt: '',
      },
    }
    await act(() => result.current.restore())
    expect(notify).toHaveBeenCalledExactlyOnceWith(
      'Switched timelines. 2 files were left as they are.'
    )
  })
})
