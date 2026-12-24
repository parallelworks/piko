// @vitest-environment jsdom
import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { act, renderHook } from '@testing-library/react'
import type { PwCodeSessionHistory } from './transcriptRead'
import {
  initialTranscript,
  type StreamEffect,
  type TranscriptState,
  turnRunning,
} from './transcript'
import type {
  PwCodeHistoryItem,
  PwCodeImageRef,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
} from './types'
import {
  type PwCodeSendResult,
  type PwCodeSteerResult,
  type PwCodeWithdrawResult,
  usePwCodeTranscript,
} from './useTranscript'

const idle: PwCodeSessionDetail = { status: 'idle', history: [], lastSeq: 0 }

function setup(send: (text: string) => Promise<PwCodeSendResult>) {
  const effects: StreamEffect[] = []
  const hook = renderHook(() =>
    usePwCodeTranscript({
      detail: idle,
      send,
      onEffect: e => effects.push(e),
    })
  )
  return { hook, effects }
}

describe('usePwCodeTranscript', () => {
  it('shows a sent message at once and keeps it when the daemon accepts', async () => {
    const { hook } = setup(async () => ({ turnId: 't1' }))
    let refusal: string | null = 'unset'
    await act(async () => {
      refusal = await hook.result.current.sendMessage('hello')
    })
    expect(refusal).toBeNull()
    expect(
      hook.result.current.transcript?.messages.map(m => m.content)
    ).toEqual(['hello'])
    expect(hook.result.current.sending).toBe(false)
  })

  it('does not repeat its own message when the daemon echoes the turn', async () => {
    const { hook } = setup(async () => ({ turnId: 't1' }))
    await act(async () => {
      await hook.result.current.sendMessage('hello')
    })
    act(() => {
      hook.result.current.onEvent({
        seq: 1,
        type: 'user_message',
        content: 'hello',
        turnId: 't1',
      })
    })
    const users = [...(hook.result.current.transcript?.messages ?? [])].filter(
      m => m.role === 'user'
    )
    expect(users).toHaveLength(1)
  })

  it('keeps the row it was sent in once the echo, then a read, names the message', async () => {
    const hook = renderHook(
      (props: { detail: PwCodeSessionDetail }) =>
        usePwCodeTranscript({
          ...props,
          send: async () => ({ turnId: 't1' }),
          onEffect: () => {},
        }),
      { initialProps: { detail: idle } }
    )
    const shown = () => hook.result.current.transcript?.messages[0]
    await act(async () => {
      await hook.result.current.sendMessage('hello')
    })
    const row = shown()?.id
    act(() =>
      hook.result.current.onEvent({
        seq: 1,
        type: 'user_message',
        content: 'hello',
        turnId: 't1',
        messageId: 'msg_1',
      })
    )
    expect(shown()).toMatchObject({ id: 'u:msg_1', rowId: row })
    hook.rerender({
      detail: {
        status: 'idle',
        history: [{ kind: 'user', text: 'hello', messageId: 'msg_1' }],
        lastSeq: 1,
      },
    })
    expect(shown()).toMatchObject({ id: 'u:msg_1', rowId: row })
  })

  it('times the turn from the send, through the frames that say it started', async () => {
    const { hook } = setup(async () => ({ turnId: 't1' }))
    const began = () => hook.result.current.transcript?.turnStartedAt
    await act(async () => {
      await hook.result.current.sendMessage('hello')
    })
    const sent = began()
    expect(sent).toEqual(expect.any(String))
    await new Promise(resolve => setTimeout(resolve, 5))
    act(() => {
      hook.result.current.onEvent({
        seq: 1,
        type: 'user_message',
        content: 'hello',
        turnId: 't1',
      })
      hook.result.current.onEvent({ seq: 2, type: 'turn_start', turnId: 't1' })
    })
    expect(began()).toBe(sent)
  })

  it('drops a refused message and returns the refusal', async () => {
    const { hook } = setup(async () => ({ error: 'machine said no' }))
    let refusal: string | null = null
    await act(async () => {
      refusal = await hook.result.current.sendMessage('hello')
    })
    expect(refusal).toBe('machine said no')
    expect(hook.result.current.transcript?.messages).toEqual([])
    expect(turnRunning(hook.result.current.transcript)).toBe(false)
  })

  it('runs the turn while the daemon has yet to take the message', async () => {
    let accept: (result: PwCodeSendResult) => void = () => {}
    const { hook } = setup(
      () =>
        new Promise(resolve => {
          accept = resolve
        })
    )
    let sent: Promise<string | null> | undefined
    await act(async () => {
      sent = hook.result.current.sendMessage('hello')
    })
    expect(hook.result.current.sending).toBe(true)
    expect(turnRunning(hook.result.current.transcript)).toBe(true)

    await act(async () => {
      accept({ turnId: 't1' })
      await sent
    })
    expect(turnRunning(hook.result.current.transcript)).toBe(true)
  })

  it('takes back a follow-up locally without mistaking the earlier echo for it', async () => {
    const held = Promise.withResolvers<PwCodeSendResult>()
    const send = vi.fn(() => held.promise)
    const { hook } = setup(send)
    const current = () => hook.result.current
    let sent: Promise<(string | null)[]>
    await act(async () => {
      sent = Promise.all([
        current().sendMessage('again'),
        current().sendMessage('again', { typed: '/plan again' }),
      ])
    })
    act(() =>
      current().onEvent({
        seq: 1,
        type: 'user_message',
        content: 'again',
        turnId: 't1',
      })
    )
    const id = current().transcript?.queued[0]?.id ?? ''
    expect(current().canRemoveQueued(id)).toBe(true)
    await act(async () => {
      const { taken } = await current().takeBackPending()
      expect(taken).toMatchObject([{ text: '/plan again' }])
    })
    expect(current().transcript?.queued).toEqual([])
    await act(async () => {
      held.resolve({ turnId: 't1' })
      await sent
    })
    expect(send).toHaveBeenCalledTimes(1)
    expect(current().transcript?.messages.map(m => m.content)).toEqual([
      'again',
    ])
  })

  describe('reopening a session during a send', () => {
    const before: PwCodeSessionDetail = {
      status: 'idle',
      lastSeq: 4,
      history: [{ kind: 'user', text: 'again' }],
    }
    const echo = {
      type: 'user_message',
      turnId: 't2',
      content: 'again',
      seq: 5,
    }

    async function sending(withdraw?: () => Promise<PwCodeWithdrawResult>) {
      const history: PwCodeSessionHistory = {
        pagesAbove: () => [],
        holds: () => false,
        start: () => undefined,
        rereadFailed: () => undefined,
        loadPage: async () => null,
        findEarlier: async () => false,
        subscribe: () => () => {},
      }
      const held = Promise.withResolvers<PwCodeSendResult>()
      const send = vi.fn(() => held.promise)
      const open = (detail = before) =>
        renderHook(() =>
          usePwCodeTranscript({
            detail,
            history,
            send,
            ...(withdraw && { withdraw }),
            onEffect: () => {},
          })
        )
      const first = open()
      let sent: Promise<string | null> | undefined
      await act(async () => {
        sent = first.result.current.sendMessage('again')
      })
      return { first, open, held, sent, send }
    }

    it('keeps the optimistic copy until the new feed echoes it, even if the reply gets lost', async () => {
      const { first, open, held, sent, send } = await sending()
      first.unmount()
      const second = open()
      const shown = () =>
        second.result.current.transcript?.messages.map(m => m.content)
      expect(shown()).toEqual(['again', 'again'])
      act(() => second.result.current.onEvent(echo))
      await act(async () => {
        held.resolve({ error: 'no answer', lost: true })
        expect(await sent).toBeNull()
      })
      expect(shown()).toEqual(['again', 'again'])
      expect(second.result.current.handedBack).toBe(0)
      expect(send).toHaveBeenCalledTimes(1)
    })

    it('keeps an accepted message until its echo when the reply arrived while away', async () => {
      const { first, open, held, sent } = await sending()
      first.unmount()
      held.resolve({ turnId: echo.turnId })
      expect(await sent).toBeNull()
      const second = open()
      expect(second.result.current.sending).toBe(false)
      expect(second.result.current.transcript?.messages).toHaveLength(2)
      act(() => second.result.current.onEvent(echo))
      expect(second.result.current.transcript?.messages).toHaveLength(2)
      act(() =>
        second.result.current.onEvent({
          type: 'error',
          turnId: echo.turnId,
          seq: 6,
          interrupted: true,
        })
      )
      expect(second.result.current.handedBack).toBe(1)
    })

    it('does not give back a prompt read before reopening when the reply arrives late', async () => {
      const { first, open, held, sent } = await sending()
      act(() => {
        first.result.current.onEvent(echo)
        first.result.current.onEvent({
          type: 'prompt_read',
          turnId: echo.turnId,
          seq: 6,
        })
      })
      first.unmount()
      const second = open({
        status: 'running',
        turnId: echo.turnId,
        lastSeq: 6,
        history: [...(before.history ?? []), { kind: 'user', text: 'again' }],
      })
      await act(async () => {
        held.resolve({ turnId: echo.turnId })
        await sent
      })
      act(() =>
        second.result.current.onEvent({
          type: 'error',
          turnId: echo.turnId,
          seq: 7,
          interrupted: true,
        })
      )
      expect(second.result.current.handedBack).toBe(0)
    })

    it('does not mistake an older copy for acceptance when the machine refuses the new one', async () => {
      const { first, open, held, sent } = await sending()
      first.unmount()
      const second = open({ ...before, lastSeq: 5 })
      expect(second.result.current.transcript?.messages).toHaveLength(2)
      await act(async () => {
        held.resolve({ error: 'refused' })
        expect(await sent).toBe('refused')
      })
      expect(second.result.current.transcript?.messages).toHaveLength(1)
      expect(turnRunning(second.result.current.transcript)).toBe(false)
    })

    it('returns a definite refusal even if another sender used the same words', async () => {
      const { first, held, sent } = await sending()
      act(() => first.result.current.onEvent(echo))
      await act(async () => {
        held.resolve({ error: 'invalid image' })
        expect(await sent).toBe('invalid image')
      })
      expect(first.result.current.transcript?.messages).toHaveLength(2)
    })

    it('does not repeat a prompt read from history just before the echo was numbered', async () => {
      const { first, open, held, sent } = await sending()
      first.unmount()
      held.resolve({ turnId: echo.turnId })
      await sent
      const second = open({
        ...before,
        status: 'running',
        turnId: echo.turnId,
        history: [...(before.history ?? []), { kind: 'user', text: 'again' }],
      })
      act(() => second.result.current.onEvent(echo))
      expect(second.result.current.transcript?.messages).toHaveLength(2)
    })

    it.each([false, true])(
      'does not keep an interrupted queue after a newer idle read (late reply: %s)',
      async late => {
        const { first, open, held, sent } = await sending()
        first.unmount()
        const reopen = () => open({ ...before, lastSeq: 7 })
        const returned = late ? reopen() : undefined
        await act(async () => {
          held.resolve({ turnId: echo.turnId, queued: true })
          await sent
        })
        const second = returned ?? reopen()
        expect(second.result.current.transcript?.queued).toEqual([])
        expect(second.result.current.transcript?.messages).toHaveLength(1)
      }
    )

    it('removes a withdrawal completed after reopening from the visible queue', async () => {
      const withdrawal = Promise.withResolvers<PwCodeWithdrawResult>()
      const { first, open, held, sent } = await sending(
        () => withdrawal.promise
      )
      await act(async () => {
        held.resolve({ turnId: echo.turnId, queued: true })
        await sent
      })
      const id = first.result.current.transcript?.queued[0]?.id ?? ''
      const removed = first.result.current.removeQueued(id)
      first.unmount()
      const second = open({
        ...before,
        queued: [{ turnId: echo.turnId, text: 'again' }],
      })
      expect(second.result.current.transcript?.queued).toMatchObject([{ id }])
      await act(async () => {
        withdrawal.resolve({})
        expect(await removed).toBeNull()
      })
      expect(second.result.current.transcript?.queued).toEqual([])
    })

    it('shows no extra copy when the new read already holds the message', async () => {
      const { first, open, held, sent } = await sending()
      first.unmount()
      const second = open({
        status: 'running',
        turnId: echo.turnId,
        lastSeq: echo.seq,
        history: [...(before.history ?? []), { kind: 'user', text: 'again' }],
      })
      expect(second.result.current.transcript?.queued).toEqual([])
      expect(second.result.current.transcript?.messages).toHaveLength(2)
      await act(async () => {
        held.resolve({ error: 'no answer', lost: true })
        expect(await sent).toBeNull()
      })
    })
  })

  it('reports the last applied seq as the resume cursor', () => {
    const { hook } = setup(async () => ({}))
    expect(hook.result.current.cursor()).toBe(0)
    act(() => {
      hook.result.current.onEvent({ seq: 7, type: 'chunk', content: 'a' })
    })
    expect(hook.result.current.cursor()).toBe(7)
  })

  it('never moves the cursor back when a refetch lags the stream', () => {
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({}),
          onEffect: () => {},
        }),
      { initialProps: { detail: idle } }
    )
    act(() => {
      hook.result.current.onEvent({ seq: 7, type: 'chunk', content: 'a' })
    })
    hook.rerender({ detail: { ...idle, history: [], lastSeq: 3 } })
    expect(hook.result.current.cursor()).toBe(7)
    expect(hook.result.current.transcript?.cursor).toBe(7)
  })

  describe('a refetch answered mid-turn', () => {
    const earlier: PwCodeHistoryItem[] = [
      { kind: 'assistant', text: 'earlier reply' },
    ]
    const shown = (transcript: TranscriptState | null) =>
      [
        ...(transcript?.messages ?? []),
        ...(transcript?.streaming ? [transcript.streaming] : []),
      ].map(m =>
        m.role === 'user'
          ? m.content
          : (m.parts ?? []).map(p => ('text' in p ? p.text : '')).join('')
      )

    function resumeInactive(onEffect: (e: StreamEffect) => void = () => {}) {
      return renderHook(
        ({ detail }) =>
          usePwCodeTranscript({
            detail,
            send: async () => ({ turnId: 't1' }),
            onEffect,
          }),
        {
          initialProps: {
            detail: { status: 'idle', history: earlier } as PwCodeSessionDetail,
          },
        }
      )
    }

    it('keeps a sent message the snapshot predates', async () => {
      const hook = resumeInactive()
      await act(async () => {
        await hook.result.current.sendMessage('did you make a pr')
      })
      hook.rerender({
        detail: { status: 'running', history: earlier, lastSeq: 100 },
      })
      act(() => {
        const { onEvent } = hook.result.current
        onEvent({
          seq: 101,
          type: 'user_message',
          turnId: 't1',
          content: 'did you make a pr',
        })
        onEvent({ seq: 102, type: 'chunk', content: 'No.' })
        onEvent({ seq: 103, type: 'done' })
      })
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'did you make a pr',
        'No.',
      ])
    })

    it('keeps frames that streamed before the snapshot arrived', async () => {
      const hook = resumeInactive()
      await act(async () => {
        await hook.result.current.sendMessage('did you make a pr')
      })
      act(() => {
        const { onEvent } = hook.result.current
        onEvent({
          seq: 101,
          type: 'user_message',
          turnId: 't1',
          content: 'did you make a pr',
        })
        onEvent({ seq: 102, type: 'chunk', content: 'No.' })
        onEvent({ seq: 103, type: 'done' })
      })
      hook.rerender({
        detail: { status: 'running', history: earlier, lastSeq: 100 },
      })
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'did you make a pr',
        'No.',
      ])
      expect(hook.result.current.cursor()).toBe(103)
    })

    it('keeps a sent message when a read from disk lands after the session it woke', async () => {
      const effects: StreamEffect[] = []
      const hook = resumeInactive(e => effects.push(e))
      await act(async () => {
        await hook.result.current.sendMessage('merged it')
      })
      act(() => {
        const { onEvent } = hook.result.current
        onEvent({
          seq: 101,
          type: 'user_message',
          turnId: 't1',
          content: 'merged it',
        })
        onEvent({ seq: 102, type: 'chunk', content: 'Checking.' })
      })
      hook.rerender({ detail: { status: 'idle', history: earlier } })
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'merged it',
        'Checking.',
      ])
      expect(effects).toEqual([{ type: 'refetch' }])

      hook.rerender({
        detail: {
          status: 'running',
          turnId: 't1',
          lastSeq: 102,
          history: [
            ...earlier,
            { kind: 'user', text: 'merged it' },
            { kind: 'assistant', text: 'Checking.' },
          ],
        },
      })
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'merged it',
        'Checking.',
      ])
    })

    it('seeds from a second read from disk when nothing streamed since the first', () => {
      const effects: StreamEffect[] = []
      const hook = resumeInactive(e => effects.push(e))
      act(() => {
        const { onEvent } = hook.result.current
        onEvent({ seq: 101, type: 'user_message', content: 'did you?' })
        onEvent({ seq: 102, type: 'chunk', content: 'No.' })
        onEvent({ seq: 103, type: 'done' })
      })
      const read: PwCodeHistoryItem[] = [
        ...earlier,
        { kind: 'user', text: 'did you?' },
        { kind: 'assistant', text: 'No.' },
        { kind: 'user', text: 'then do' },
        { kind: 'assistant', text: 'Done.' },
      ]
      hook.rerender({ detail: { status: 'idle', history: read } })
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'did you?',
        'No.',
      ])
      hook.rerender({ detail: { status: 'idle', history: read } })
      expect(effects).toEqual([{ type: 'refetch' }])
      expect(shown(hook.result.current.transcript)).toEqual([
        'earlier reply',
        'did you?',
        'No.',
        'then do',
        'Done.',
      ])
    })
  })

  it('keeps a failed prompt and its error when a settings refetch replaces live history', async () => {
    const error = "You've hit your limit"
    const prompt = 'continue the task'
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 't1' }),
          onEffect: () => {},
        }),
      { initialProps: { detail: idle } }
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({ seq: 1, type: 'user_message', content: prompt, turnId: 't1' })
      onEvent({ seq: 2, type: 'error', content: error, turnId: 't1' })
    })
    const shown = () =>
      hook.result.current.transcript?.messages.map(m =>
        m.role === 'user' ? m.content : m.parts
      )
    expect(shown()).toEqual([prompt, [{ kind: 'error', text: error }]])

    hook.rerender({
      detail: {
        status: 'idle',
        lastSeq: 2,
        history: [
          { kind: 'user', text: prompt },
          { kind: 'error', text: error, turnId: 't1' },
        ],
      },
    })
    expect(shown()).toEqual([prompt, [{ kind: 'error', text: error }]])
    expect(hook.result.current.transcript?.streaming).toBeNull()

    act(() => {
      hook.result.current.onEvent({
        seq: 3,
        type: 'error',
        content: error,
        turnId: 't2',
      })
    })
    expect(shown()).toEqual([
      prompt,
      [{ kind: 'error', text: error }],
      [{ kind: 'error', text: error }],
    ])
  })

  it('hands stream effects to the host', () => {
    const { hook, effects } = setup(async () => ({}))
    act(() => {
      hook.result.current.onEvent({ seq: 5, type: 'replay_truncated' })
    })
    expect(effects).toEqual([{ type: 'refetch' }])
  })
})

describe('usePwCodeTranscript showing a command the machine runs', () => {
  it('keeps it through a read taken while it runs, opening no turn', () => {
    const earlier: PwCodeHistoryItem[] = [
      { kind: 'assistant', text: 'earlier reply' },
    ]
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({}),
          onEffect: () => {},
        }),
      {
        initialProps: {
          detail: { ...idle, history: earlier } as PwCodeSessionDetail,
        },
      }
    )
    act(() => {
      hook.result.current.showCommand('/compact')
    })
    hook.rerender({ detail: { ...idle, history: earlier, lastSeq: 4 } })
    expect(
      hook.result.current.transcript?.messages
        .filter(m => m.role === 'user')
        .map(m => m.content)
    ).toEqual(['/compact'])
    expect(turnRunning(hook.result.current.transcript)).toBe(false)
  })

  function commandRunning(send: () => Promise<PwCodeSendResult>) {
    const hook = renderHook(
      ({ detail }) => usePwCodeTranscript({ detail, send, onEffect: () => {} }),
      { initialProps: { detail: idle } }
    )
    act(() => {
      hook.result.current.showCommand('/compact')
    })
    const shown = () => {
      const state = hook.result.current.transcript
      return {
        thread: state?.messages.map(m => m.content),
        queued: state?.queued.map(m => m.content),
        running: turnRunning(state ?? null),
      }
    }
    return { hook, shown }
  }

  it('queues a message sent while it runs for a turn of its own, through a read', async () => {
    const { hook, shown } = commandRunning(async () => ({
      turnId: 't1',
      queued: true,
    }))
    await act(async () => {
      await hook.result.current.sendMessage('next')
    })
    hook.rerender({ detail: { ...idle, lastSeq: 4 } })
    expect(shown()).toEqual({
      thread: ['/compact'],
      queued: ['next'],
      running: false,
    })
  })

  it('places a message the machine starts at once when its echo arrives', async () => {
    const { hook, shown } = commandRunning(async () => ({ turnId: 't1' }))
    await act(async () => {
      await hook.result.current.sendMessage('next')
    })
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'turn_start', turnId: 't1' })
      hook.result.current.onEvent({
        seq: 2,
        type: 'user_message',
        content: 'next',
        turnId: 't1',
      })
    })
    expect(shown()).toEqual({
      thread: ['/compact', 'next'],
      queued: [],
      running: true,
    })
  })
})

describe('usePwCodeTranscript told to stop resending', () => {
  it('ends the repeats of what was sent before it, not of what is sent after', async () => {
    const signals = new Map<string, AbortSignal | undefined>()
    const held = Promise.withResolvers<PwCodeSendResult>()
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: (text, _pastes, _images, resending) => {
          signals.set(text, resending?.signal)
          return text === 'first' ? held.promise : Promise.resolve({})
        },
        onEffect: () => {},
      })
    )
    const sent: Promise<unknown>[] = []
    act(() => {
      sent.push(
        hook.result.current.deliver('first'),
        hook.result.current.deliver('waiting')
      )
      hook.result.current.stopResending()
      sent.push(hook.result.current.deliver('after'))
    })
    await act(async () => {
      held.resolve({})
      await Promise.all(sent)
    })
    expect(signals.get('first')?.aborted).toBe(true)
    expect(signals.get('waiting')?.aborted).toBe(true)
    expect(signals.get('after')?.aborted).toBe(false)
  })
})

describe('usePwCodeTranscript while a turn runs', () => {
  function running(steer: (text: string) => Promise<PwCodeSteerResult>) {
    const send = vi.fn(
      async (_text: string): Promise<PwCodeSendResult> => ({ turnId: 't2' })
    )
    const hook = renderHook(() =>
      usePwCodeTranscript({ detail: idle, send, steer, onEffect: () => {} })
    )
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'working' })
    })
    return { hook, send }
  }

  it('steers plain text into the turn instead of queueing a turn', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook, send } = running(steer)
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
    })
    expect(steer).toHaveBeenCalledWith(
      'also the docs',
      undefined,
      undefined,
      expect.anything()
    )
    expect(send).not.toHaveBeenCalled()
    expect(hook.result.current.transcript?.steered.map(m => m.content)).toEqual(
      ['also the docs']
    )
    expect(hook.result.current.transcript?.queued).toEqual([])
  })

  it('queues a turn when no turn took the text, or steering failed', async () => {
    for (const answer of [{ delivered: false }, { error: 'not found' }]) {
      const { hook, send } = running(async () => answer)
      await act(async () => {
        await hook.result.current.sendMessage('also the docs')
      })
      expect(send).toHaveBeenCalledWith(
        'also the docs',
        undefined,
        undefined,
        expect.anything()
      )
      expect(hook.result.current.transcript?.steered).toEqual([])
      expect(
        hook.result.current.transcript?.queued.map(m => m.content)
      ).toEqual(['also the docs'])
    }
  })

  it('refuses instead of sending again when a steer got no answer', async () => {
    const { hook, send } = running(async () => ({ lost: 'connection lost' }))
    let refusal: string | null = null
    await act(async () => {
      refusal = await hook.result.current.sendMessage('also the docs')
    })
    expect(refusal).toBe('connection lost')
    expect(send).not.toHaveBeenCalled()
    expect(hook.result.current.sending).toBe(false)
    expect(hook.result.current.transcript?.steered).toEqual([])
  })

  it('sends commands and shell escapes as turns of their own, as the terminal does', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook, send } = running(steer)
    await act(async () => {
      await hook.result.current.sendMessage('/compact')
      await hook.result.current.sendMessage('!ls')
      await hook.result.current.sendMessage('  /review')
    })
    expect(steer).not.toHaveBeenCalled()
    expect(send).toHaveBeenCalledTimes(3)
  })

  it('keeps a follow-up behind a command even when both were sent before the reply', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook, send } = running(steer)
    const held = Promise.withResolvers<PwCodeSendResult>()
    send.mockReturnValueOnce(held.promise)
    let sent: Promise<(string | null)[]>
    await act(async () => {
      sent = Promise.all([
        hook.result.current.sendMessage('/compact'),
        hook.result.current.sendMessage('also the docs'),
      ])
    })
    expect(send).toHaveBeenCalledTimes(1)
    await act(async () => {
      held.resolve({ turnId: 't1', queued: true })
      await sent
    })
    expect(steer).not.toHaveBeenCalled()
    expect(send.mock.calls.map(([text]) => text)).toEqual([
      '/compact',
      'also the docs',
    ])
  })

  it('steers the images a message names along with its text', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook, send } = running(steer)
    const images: PwCodeImageRef[] = [
      { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
    ]
    await act(async () => {
      await hook.result.current.sendMessage('this one [Image #1]', { images })
    })
    expect(steer).toHaveBeenCalledWith(
      'this one [Image #1]',
      undefined,
      images,
      expect.anything()
    )
    expect(send).not.toHaveBeenCalled()
  })

  describe('showing the images it sent', () => {
    const images: PwCodeImageRef[] = [
      { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
    ]
    const previews = [{ mime: 'image/png', data: 'iVBORw0KGgo=' }]
    const local = 'data:image/png;base64,iVBORw0KGgo='

    it('shows them on a steered message before the model is handed it', async () => {
      const { hook } = running(async () => ({ delivered: true }))
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      expect(hook.result.current.transcript?.steered).toMatchObject([
        { attachments: [{ previewUrl: local }] },
      ])
    })

    it('shows them on a message queued behind the turn', async () => {
      const { hook } = running(async () => ({ delivered: true }))
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          steer: false,
          images,
          previews,
        })
      })
      expect(hook.result.current.transcript?.queued).toMatchObject([
        { attachments: [{ previewUrl: local }] },
      ])
    })

    it('keeps them on a message that falls back to a turn of its own', async () => {
      const { hook } = running(async () => ({ delivered: false }))
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      expect(hook.result.current.transcript?.queued).toMatchObject([
        { attachments: [{ previewUrl: local }] },
      ])
    })

    it('keeps them through a refetch that predates the echo', async () => {
      const hook = renderHook(
        ({ detail }) =>
          usePwCodeTranscript({
            detail,
            send: async () => ({ turnId: 't2' }),
            steer: async () => ({ delivered: true }),
            onEffect: () => {},
          }),
        { initialProps: { detail: idle } }
      )
      act(() => {
        hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'hm' })
      })
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      hook.rerender({ detail: { status: 'running', history: [], lastSeq: 1 } })
      expect(hook.result.current.transcript?.steered).toMatchObject([
        { attachments: [{ previewUrl: local }] },
      ])
    })

    it('gives way to the previews the echo brings', async () => {
      const { hook } = running(async () => ({ delivered: true }))
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      act(() => {
        hook.result.current.onEvent({
          seq: 2,
          type: 'user_note',
          content: 'this one [Image #1]',
          images: [{ mime: 'image/jpeg', data: '/9j/' }],
        })
      })
      const { notes, steered } = hook.result.current.transcript!
      expect(steered).toEqual([])
      expect(notes).toHaveLength(1)
      expect(notes[0]?.attachments).toHaveLength(1)
      expect(notes[0]?.attachments).toMatchObject([
        { previewUrl: 'data:image/jpeg;base64,/9j/' },
      ])
    })

    it('keeps them when the echo brings none', async () => {
      const { hook } = running(async () => ({ delivered: true }))
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      act(() => {
        hook.result.current.onEvent({
          seq: 2,
          type: 'user_note',
          content: 'this one [Image #1]',
        })
      })
      expect(hook.result.current.transcript?.notes).toMatchObject([
        { attachments: [{ previewUrl: local }] },
      ])
    })

    it('sends the machine only the references, never the previews', async () => {
      const steer = vi.fn(async () => ({ delivered: true }))
      const { hook } = running(steer)
      await act(async () => {
        await hook.result.current.sendMessage('this one [Image #1]', {
          images,
          previews,
        })
      })
      expect(steer).toHaveBeenCalledWith(
        'this one [Image #1]',
        undefined,
        images,
        expect.anything()
      )
    })
  })

  it('keeps a prompt a command resolved to out of the running turn', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook, send } = running(steer)
    await act(async () => {
      await hook.result.current.sendMessage('draft the plan', { steer: false })
    })
    expect(steer).not.toHaveBeenCalled()
    expect(send).toHaveBeenCalledWith(
      'draft the plan',
      undefined,
      undefined,
      expect.anything()
    )
  })

  it('steers the pastes a message names along with its text', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const { hook } = running(steer)
    const paste = {
      placeholder: '[Pasted text #1 +900 lines]',
      id: 1,
      lines: 900,
      bytes: 90_000,
    }
    await act(async () => {
      await hook.result.current.sendMessage(`also ${paste.placeholder}`, {
        pastes: [paste],
      })
    })
    expect(steer).toHaveBeenCalledWith(
      `also ${paste.placeholder}`,
      [paste],
      undefined,
      expect.anything()
    )
    expect(hook.result.current.transcript?.steered[0]?.pastes).toEqual([paste])
  })

  it('does not bring back queued messages an interrupt discarded when the page refetches', async () => {
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 't2', queued: true }),
          onEffect: () => {},
        }),
      { initialProps: { detail: idle } }
    )
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'working' })
    })
    await act(async () => {
      await hook.result.current.sendMessage('second')
    })
    act(() => {
      hook.result.current.onEvent({
        seq: 2,
        type: 'notice',
        content: 'interrupted: discarded 1 queued message(s)',
      })
      hook.result.current.onEvent({
        seq: 3,
        type: 'error',
        content: 'stream error: context canceled',
      })
    })
    hook.rerender({
      detail: {
        status: 'idle',
        history: [{ kind: 'assistant', text: 'working' }],
        lastSeq: 3,
      },
    })
    const transcript = hook.result.current.transcript
    expect(transcript?.queued).toEqual([])
    expect(transcript?.messages.some(m => m.content === 'second')).toBe(false)
  })
})

describe('usePwCodeTranscript before the page sees a turn start', () => {
  it('queues a message the daemon queued, though the page showed no turn', async () => {
    const replies: PwCodeSendResult[] = [
      { turnId: 't1', queued: false },
      { turnId: 't2', queued: true },
    ]
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => replies.shift() ?? {},
        onEffect: () => {},
      })
    )
    await act(async () => {
      await hook.result.current.sendMessage('first')
      await hook.result.current.sendMessage('second')
    })
    expect(
      hook.result.current.transcript?.messages.map(m => m.content)
    ).toEqual(['first'])
    expect(hook.result.current.transcript?.queued.map(m => m.content)).toEqual([
      'second',
    ])
  })

  it('leaves a message in place when its turn started before the reply said it was queued', async () => {
    let reply: (result: PwCodeSendResult) => void = () => {}
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: () =>
          new Promise<PwCodeSendResult>(resolve => {
            reply = resolve
          }),
        onEffect: () => {},
      })
    )
    let sent: Promise<string | null> = Promise.resolve(null)
    await act(async () => {
      sent = hook.result.current.sendMessage('second')
    })
    act(() => {
      hook.result.current.onEvent({
        seq: 1,
        type: 'user_message',
        content: 'second',
        turnId: 't2',
      })
    })
    await act(async () => {
      reply({ turnId: 't2', queued: true })
      await sent
    })
    expect(hook.result.current.transcript?.queued).toEqual([])
    expect(
      hook.result.current.transcript?.messages.map(m => m.content)
    ).toEqual(['second'])
  })

  it('queues a message behind a scheduled turn that opened with the same words before the reply', async () => {
    let reply: (result: PwCodeSendResult) => void = () => {}
    const withdraw = vi.fn(async () => ({}))
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: () =>
          new Promise<PwCodeSendResult>(resolve => {
            reply = resolve
          }),
        withdraw,
        onEffect: () => {},
      })
    )
    let sent: Promise<string | null> = Promise.resolve(null)
    await act(async () => {
      sent = hook.result.current.sendMessage('check the open PRs')
    })
    act(() => {
      hook.result.current.onEvent({
        seq: 1,
        type: 'user_message',
        content: 'check the open PRs',
        turnId: 'ts',
        scheduled: { taskId: 'a82adb24' },
      })
    })
    await act(async () => {
      reply({ turnId: 't2', queued: true })
      await sent
    })
    const queued = hook.result.current.transcript?.queued ?? []
    expect(queued.map(m => m.content)).toEqual(['check the open PRs'])
    expect(
      hook.result.current.transcript?.messages.some(m => m.role === 'user')
    ).toBe(false)
    const id = queued[0]?.id ?? ''
    expect(hook.result.current.canRemoveQueued(id)).toBe(true)
    await act(async () => {
      await hook.result.current.removeQueued(id)
    })
    expect(withdraw).toHaveBeenCalledWith('t2')
  })
})

describe('usePwCodeTranscript taking back a queued message', () => {
  function queuedBehindTurn(
    withdraw: (turnId: string) => Promise<PwCodeWithdrawResult>
  ) {
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: 'tn-2' }),
        withdraw,
        onEffect: () => {},
      })
    )
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'working' })
    })
    return hook
  }
  const queuedId = (hook: ReturnType<typeof queuedBehindTurn>) =>
    hook.result.current.transcript?.queued[0]?.id ?? ''

  it('removes it by the turn it was accepted as', async () => {
    const withdraw = vi.fn(async () => ({}))
    const hook = queuedBehindTurn(withdraw)
    await act(async () => {
      await hook.result.current.sendMessage('second')
    })
    const id = queuedId(hook)
    expect(hook.result.current.canRemoveQueued(id)).toBe(true)
    let refusal: string | null = 'unset'
    await act(async () => {
      refusal = await hook.result.current.removeQueued(id)
    })
    expect(refusal).toBeNull()
    expect(withdraw).toHaveBeenCalledWith('tn-2')
    expect(hook.result.current.transcript?.queued).toEqual([])
  })

  it('keeps it when its turn started first, and lets the echo place it', async () => {
    const hook = queuedBehindTurn(async () => ({
      error: 'its turn has started',
    }))
    await act(async () => {
      await hook.result.current.sendMessage('second')
    })
    const id = queuedId(hook)
    let refusal: string | null = null
    await act(async () => {
      refusal = await hook.result.current.removeQueued(id)
    })
    expect(refusal).toBe('its turn has started')
    act(() => {
      hook.result.current.onEvent({ seq: 2, type: 'done' })
      hook.result.current.onEvent({
        seq: 3,
        type: 'user_message',
        content: 'second',
        turnId: 'tn-2',
      })
    })
    expect(hook.result.current.transcript?.queued).toEqual([])
    expect(
      hook.result.current.transcript?.messages.map(m => m.content)
    ).toContain('second')
  })

  it('offers nothing to take back for a message that was not queued', async () => {
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: 'tn-1' }),
        withdraw: async () => ({}),
        onEffect: () => {},
      })
    )
    await act(async () => {
      await hook.result.current.sendMessage('hello')
    })
    const sent = hook.result.current.transcript?.messages[0]?.id ?? ''
    expect(hook.result.current.canRemoveQueued(sent)).toBe(false)
  })
})

describe('usePwCodeTranscript taking back a steered message', () => {
  function steeredIntoTurn(
    withdrawDirection: (noteId: string) => Promise<PwCodeWithdrawResult>,
    noteId?: string
  ) {
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: 'tn-2' }),
        steer: async () => ({ delivered: true, id: noteId }),
        withdrawDirection,
        onEffect: () => {},
      })
    )
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'working' })
    })
    return hook
  }
  const steeredId = (hook: ReturnType<typeof steeredIntoTurn>) =>
    hook.result.current.transcript?.steered[0]?.id ?? ''

  it('removes it by the note it was steered as, before the model reads it', async () => {
    const withdrawDirection = vi.fn(async () => ({}))
    const hook = steeredIntoTurn(withdrawDirection, 'note-1')
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
    })
    const id = steeredId(hook)
    expect(hook.result.current.canRemoveQueued(id)).toBe(true)
    let refusal: string | null = 'unset'
    await act(async () => {
      refusal = await hook.result.current.removeQueued(id)
    })
    expect(refusal).toBeNull()
    expect(withdrawDirection).toHaveBeenCalledWith('note-1')
    expect(hook.result.current.transcript?.steered).toEqual([])
  })

  it('keeps it once the model read it, and lets the echo hand it over', async () => {
    const hook = steeredIntoTurn(
      async () => ({ error: 'already read' }),
      'note-1'
    )
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
    })
    const id = steeredId(hook)
    let refusal: string | null = null
    await act(async () => {
      refusal = await hook.result.current.removeQueued(id)
    })
    expect(refusal).toBe('already read')
    act(() => {
      hook.result.current.onEvent({
        seq: 2,
        type: 'user_note',
        content: 'also the docs',
      })
    })
    const { notes, steered } = hook.result.current.transcript!
    expect(steered).toEqual([])
    expect(notes.map(m => m.content)).toEqual(['also the docs'])
    expect(hook.result.current.canRemoveQueued(notes[0]?.id ?? '')).toBe(false)
  })

  it('offers nothing to take back when the machine named no note', async () => {
    const hook = steeredIntoTurn(async () => ({}))
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
    })
    expect(hook.result.current.canRemoveQueued(steeredId(hook))).toBe(false)
  })
})

describe('usePwCodeTranscript taking back everything pending', () => {
  function busy(read: string[] = []) {
    let notes = 0
    let turns = 0
    // Each withdrawal's start and end, to show they never overlap.
    const log: string[] = []
    const settle = async (id: string, result: PwCodeWithdrawResult) => {
      log.push(`start ${id}`)
      await Promise.resolve()
      log.push(`end ${id}`)
      return result
    }
    const withdraw = vi.fn((turnId: string) => settle(turnId, {}))
    const withdrawDirection = vi.fn((noteId: string) =>
      settle(noteId, read.includes(noteId) ? { error: 'already read' } : {})
    )
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: `tn-${++turns}` }),
        steer: async () => ({ delivered: true, id: `note-${++notes}` }),
        withdraw,
        withdrawDirection,
        onEffect: () => {},
      })
    )
    act(() => {
      hook.result.current.onEvent({ seq: 1, type: 'chunk', content: 'working' })
    })
    return { hook, log }
  }

  it('takes back steered messages, then turns of their own, as they were sent', async () => {
    const { hook, log } = busy()
    const pastes = [
      { placeholder: '[Pasted text #1 +3 lines]', id: 1, lines: 3, bytes: 30 },
    ]
    const images: PwCodeImageRef[] = [
      { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
    ]
    const previews = [{ mime: 'image/png', data: 'iVBORw0KGgo=' }]
    await act(async () => {
      await hook.result.current.sendMessage('also the docs', {
        pastes,
        images,
        previews,
      })
      await hook.result.current.sendMessage('/compact')
      await hook.result.current.sendMessage('and the tests')
    })
    let result: Awaited<
      ReturnType<typeof hook.result.current.takeBackPending>
    > | null = null
    await act(async () => {
      result = await hook.result.current.takeBackPending()
    })
    expect(result).toEqual({
      taken: [
        { text: 'also the docs', pastes, images, previews },
        { text: '/compact' },
        { text: 'and the tests' },
      ],
      refusal: null,
    })
    // Newest first and one at a time, so what the model reads meanwhile is older than what comes back.
    expect(log).toEqual([
      'start tn-2',
      'end tn-2',
      'start tn-1',
      'end tn-1',
      'start note-1',
      'end note-1',
    ])
    expect(hook.result.current.transcript?.steered).toEqual([])
    expect(hook.result.current.transcript?.queued).toEqual([])
  })

  it('takes back what a command resolved to as it was typed', async () => {
    const { hook } = busy()
    await act(async () => {
      await hook.result.current.sendMessage('add a cache', {
        steer: false,
        typed: '/plan add a cache',
      })
    })
    let result: Awaited<
      ReturnType<typeof hook.result.current.takeBackPending>
    > | null = null
    await act(async () => {
      result = await hook.result.current.takeBackPending()
    })
    expect(result).toEqual({
      taken: [{ text: '/plan add a cache' }],
      refusal: null,
    })
  })

  it('leaves one the model read meanwhile, and says why', async () => {
    const { hook } = busy(['note-1'])
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
      await hook.result.current.sendMessage('and the tests')
    })
    let result: Awaited<
      ReturnType<typeof hook.result.current.takeBackPending>
    > | null = null
    await act(async () => {
      result = await hook.result.current.takeBackPending()
    })
    expect(result).toEqual({
      taken: [{ text: 'and the tests' }],
      refusal: 'already read',
    })
    expect(hook.result.current.transcript?.steered.map(m => m.content)).toEqual(
      ['also the docs']
    )
  })

  it('takes nothing back while a take-back runs', async () => {
    const { hook, log } = busy()
    await act(async () => {
      await hook.result.current.sendMessage('also the docs')
    })
    let results: unknown[] = []
    await act(async () => {
      results = await Promise.all([
        hook.result.current.takeBackPending(),
        hook.result.current.takeBackPending(),
      ])
    })
    expect(results).toEqual([
      { taken: [{ text: 'also the docs' }], refusal: null },
      { taken: [], refusal: null },
    ])
    expect(log).toEqual(['start note-1', 'end note-1'])
  })
})

describe('usePwCodeTranscript giving back a message its turn left unread', () => {
  const prompt = 'rerun the flaky checkout test'
  const failure = 'The model provider rejected the request'

  async function sent(turnId = 't1') {
    const { hook } = setup(async () => ({ turnId }))
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    return hook
  }

  type Hook = Pick<Awaited<ReturnType<typeof sent>>, 'result'>
  const feed = (
    hook: Hook,
    ...events: Parameters<Hook['result']['current']['onEvent']>[0][]
  ) =>
    act(() => {
      for (const ev of events) {
        hook.result.current.onEvent(ev)
      }
    })
  const takeBack = async (hook: Hook) => {
    let taken: string[] = []
    await act(async () => {
      const { taken: back } = await hook.result.current.takeBackPending()
      taken = back.map(m => m.text)
    })
    return taken
  }
  const shown = (hook: Hook) =>
    hook.result.current.transcript?.messages.map(m =>
      m.role === 'user' ? m.content : m.parts?.map(p => p.kind)
    )

  it.each([
    { read: false, earlyStop: false },
    { read: true, earlyStop: false },
    { read: false, earlyStop: true },
  ])(
    'recalls the opening prompt only if unread (read: $read, early stop: $earlyStop)',
    async ({ read, earlyStop }) => {
      const detail: PwCodeSessionDetail = earlyStop
        ? { status: 'idle', lastSeq: 4, history: [] }
        : {
            status: 'running',
            turnId: 't1',
            lastSeq: 3,
            history: [{ kind: 'user', text: prompt, turnId: 't1' }],
          }
      const openingPrompt = { turnId: 't1', text: prompt }
      const hook = renderHook(() =>
        usePwCodeTranscript({
          detail,
          openingPrompt,
          send: async () => ({}),
          onEffect: () => {},
        })
      )
      expect(hook.result.current.cursor()).toBe(0)
      feed(hook, {
        seq: 1,
        type: 'user_message',
        content: prompt,
        turnId: 't1',
      })
      if (read) {
        feed(hook, { seq: 2, type: 'prompt_read', turnId: 't1' })
      }
      feed(hook, {
        seq: 4,
        type: earlyStop ? 'done' : 'error',
        turnId: 't1',
        ...(earlyStop ? {} : { content: 'context canceled' }),
        interrupted: true,
      })
      expect(hook.result.current.cursor()).toBe(4)
      expect(
        hook.result.current.transcript?.messages
          .filter(m => m.role === 'user')
          .map(m => m.content)
      ).toEqual(read ? [prompt] : [])
      expect(await takeBack(hook)).toEqual(read ? [] : [prompt])
    }
  )

  it.each([
    { recorded: true, stoppedBeforeTheRead: true },
    { recorded: true, stoppedBeforeTheRead: false },
    { recorded: false, stoppedBeforeTheRead: false },
  ])(
    'takes back an opening prompt the machine named, stopped unread (named in the read: $recorded, stop before the read: $stoppedBeforeTheRead)',
    async ({ recorded, stoppedBeforeTheRead }) => {
      const opening: PwCodeHistoryItem = {
        kind: 'user',
        text: prompt,
        turnId: 't1',
        ...(recorded ? { messageId: 'm1', replyId: 'm1' } : {}),
      }
      const detail: PwCodeSessionDetail = {
        status: 'running',
        turnId: 't1',
        lastSeq: 3,
        history: [opening],
      }
      const openingPrompt = { turnId: 't1', text: prompt }
      const hook = renderHook(
        ({ detail }) =>
          usePwCodeTranscript({
            detail,
            openingPrompt,
            send: async () => ({}),
            onEffect: () => {},
          }),
        { initialProps: { detail } }
      )
      feed(
        hook,
        {
          seq: 1,
          type: 'user_message',
          content: prompt,
          turnId: 't1',
          messageId: 'm1',
        },
        {
          seq: 4,
          type: 'error',
          turnId: 't1',
          content: 'context canceled',
          interrupted: true,
        }
      )
      if (stoppedBeforeTheRead) {
        hook.rerender({ detail: { ...detail, lastSeq: 2 } })
      }
      expect(
        hook.result.current.transcript?.messages.filter(m => m.role === 'user')
      ).toEqual([])
      expect(await takeBack(hook)).toEqual([prompt])
    }
  )

  // A read between the prompt's announcement and its user_message draws it under the name its echo then gives it.
  it.each([false, true])(
    'keeps an opening prompt the machine named that a read drew before its echo (replayed: %s)',
    replayed => {
      const named = { messageId: 'm1', turnId: 't1' }
      const echo = {
        seq: 1,
        type: 'user_message',
        content: prompt,
        ...named,
      }
      const detail: PwCodeSessionDetail = {
        status: 'running',
        turnId: 't1',
        lastSeq: 0,
        history: [{ kind: 'user', text: prompt, replyId: 'm1', ...named }],
      }
      const openingPrompt = { turnId: 't1', text: prompt }
      const hook = renderHook(
        ({ detail }) =>
          usePwCodeTranscript({
            detail,
            openingPrompt,
            send: async () => ({}),
            onEffect: () => {},
          }),
        { initialProps: { detail } }
      )
      feed(hook, echo, { seq: 2, type: 'prompt_read', turnId: 't1' })
      if (replayed) {
        hook.rerender({ detail: { ...detail } })
      }
      expect(
        hook.result.current.transcript?.messages
          .filter(m => m.role === 'user')
          .map(m => [m.id, m.content])
      ).toEqual([['u:m1', prompt]])
    }
  )

  it('does not remove a later prompt with the same text when replaying the opening stop', async () => {
    const detail: PwCodeSessionDetail = {
      status: 'running',
      turnId: 't2',
      lastSeq: 4,
      history: [{ kind: 'user', text: prompt, turnId: 't2' }],
    }
    const openingPrompt = { turnId: 't1', text: prompt }
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail,
        openingPrompt,
        send: async () => ({}),
        onEffect: () => {},
      })
    )
    feed(
      hook,
      { seq: 1, type: 'user_message', turnId: 't1', content: prompt },
      { seq: 2, type: 'done', turnId: 't1', interrupted: true }
    )
    expect(shown(hook)).toEqual([prompt])
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('keeps a stopped opening prompt out of a refetch that predates the stop', async () => {
    const detail: PwCodeSessionDetail = {
      status: 'running',
      turnId: 't1',
      lastSeq: 1,
      history: [{ kind: 'user', text: prompt, turnId: 't1' }],
    }
    const openingPrompt = { turnId: 't1', text: prompt }
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          openingPrompt,
          send: async () => ({}),
          onEffect: () => {},
        }),
      { initialProps: { detail } }
    )
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      {
        seq: 3,
        type: 'error',
        turnId: 't1',
        content: 'context canceled',
        interrupted: true,
      }
    )
    expect(shown(hook)).toEqual([])
    hook.rerender({ detail: { ...detail, lastSeq: 2 } })
    expect(shown(hook)).toEqual([])
    expect(hook.result.current.cursor()).toBe(3)
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('gives back one its turn failed on, leaving it where it was sent with the error', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'error', content: failure, turnId: 't1' }
    )
    expect(hook.result.current.handedBack).toBe(1)
    expect(shown(hook)).toEqual([prompt, ['error']])
    expect(await takeBack(hook)).toEqual([prompt])
    expect(hook.result.current.handedBack).toBe(0)
    expect(await takeBack(hook)).toEqual([])
  })

  it('says when only failures wait to come back, and lets them go, leaving them drawn', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'error', content: failure, turnId: 't1' }
    )
    expect(hook.result.current.handedBackShown).toBe(true)
    act(() => hook.result.current.dropShownHandedBack())
    expect(hook.result.current.handedBack).toBe(0)
    expect(hook.result.current.handedBackShown).toBe(false)
    expect(shown(hook)).toEqual([prompt, ['error']])
    expect(await takeBack(hook)).toEqual([])
  })

  it('marks a failed one taken back as still shown, and a stopped one not', async () => {
    let next = 1
    const { hook } = setup(async () => ({ turnId: `t${next++}` }))
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'error', content: failure, turnId: 't1' }
    )
    await act(async () => {
      await hook.result.current.sendMessage('and then the docs')
    })
    feed(
      hook,
      {
        seq: 3,
        type: 'user_message',
        content: 'and then the docs',
        turnId: 't2',
      },
      {
        seq: 4,
        type: 'error',
        content: 'context canceled',
        turnId: 't2',
        interrupted: true,
      }
    )
    let taken: { text: string; shown?: boolean | undefined }[] = []
    await act(async () => {
      taken = (await hook.result.current.takeBackPending()).taken
    })
    expect(taken.map(m => [m.text, !!m.shown])).toEqual([
      [prompt, true],
      ['and then the docs', false],
    ])
  })

  it('lets go only of failures, keeping a message a stop gave back', async () => {
    let next = 1
    const { hook } = setup(async () => ({ turnId: `t${next++}` }))
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'error', content: failure, turnId: 't1' }
    )
    await act(async () => {
      await hook.result.current.sendMessage('and then the docs')
    })
    feed(
      hook,
      {
        seq: 3,
        type: 'user_message',
        content: 'and then the docs',
        turnId: 't2',
      },
      {
        seq: 4,
        type: 'error',
        content: 'context canceled',
        turnId: 't2',
        interrupted: true,
      }
    )
    expect(hook.result.current.handedBack).toBe(2)
    // One failure among them keeps them all out of a composer that holds something.
    expect(hook.result.current.handedBackShown).toBe(true)
    act(() => hook.result.current.dropShownHandedBack())
    expect(hook.result.current.handedBack).toBe(1)
    expect(hook.result.current.handedBackShown).toBe(false)
    expect(await takeBack(hook)).toEqual(['and then the docs'])
  })

  it('gives back one a stop handed back, taking it and its stop out of the transcript', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      {
        seq: 2,
        type: 'error',
        content: 'context canceled',
        turnId: 't1',
        interrupted: true,
      }
    )
    expect(hook.result.current.handedBack).toBe(1)
    expect(shown(hook)).toEqual([])
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('leaves the answer before one a stop handed back as it was', async () => {
    const { hook } = setup(async () => ({ turnId: 't2' }))
    feed(
      hook,
      {
        seq: 1,
        type: 'user_message',
        content: 'map the routes',
        turnId: 't1',
        messageId: 'msg_earlier',
      },
      {
        seq: 2,
        type: 'chunk',
        content: 'There are 21.',
        turnId: 't1',
        replyId: 'msg_earlier',
      },
      { seq: 3, type: 'done', turnId: 't1', replyId: 'msg_earlier' }
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    feed(
      hook,
      {
        seq: 4,
        type: 'user_message',
        content: prompt,
        turnId: 't2',
        messageId: 'msg_1',
      },
      {
        seq: 5,
        type: 'error',
        content: 'context canceled',
        turnId: 't2',
        interrupted: true,
        replyId: 'msg_1',
      }
    )
    expect(hook.result.current.handedBack).toBe(1)
    expect(shown(hook)).toEqual(['map the routes', ['text']])
  })

  // The machine files the session's line in the prompt's reply though the prompt goes, and drops the turn's own.
  it('keeps a line the session filed while the prompt a stop handed back waited, as a read draws it', async () => {
    const hook = await sent()
    const line = 'Model changed to: large'
    feed(
      hook,
      {
        seq: 1,
        type: 'user_message',
        content: prompt,
        turnId: 't1',
        messageId: 'msg_1',
      },
      {
        seq: 2,
        type: 'notice',
        content: line,
        recorded: true,
        replyId: 'msg_1',
      },
      {
        seq: 3,
        type: 'notice',
        content: 'Retrying the request',
        recorded: true,
        turnId: 't1',
        replyId: 'msg_1',
      },
      {
        seq: 4,
        type: 'error',
        content: 'context canceled',
        turnId: 't1',
        interrupted: true,
        replyId: 'msg_1',
      }
    )
    expect(hook.result.current.handedBack).toBe(1)
    const read = initialTranscript({
      status: 'idle',
      lastSeq: 4,
      history: [{ kind: 'notice', text: line, replyId: 'msg_1' }],
    })
    const rows = (messages: ChatMessage[] | undefined) =>
      messages?.map(m => [m.id, m.parts])
    expect(rows(hook.result.current.transcript?.messages)).toEqual(
      rows(read.messages)
    )
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('takes one a stop handed back out of the transcript under the name its echo gave it', async () => {
    const hook = await sent()
    feed(hook, {
      seq: 1,
      type: 'user_message',
      content: prompt,
      turnId: 't1',
      messageId: 'msg_1',
    })
    expect(hook.result.current.transcript?.messages.map(m => m.id)).toEqual([
      'u:msg_1',
    ])
    feed(hook, {
      seq: 2,
      type: 'error',
      content: 'context canceled',
      turnId: 't1',
      interrupted: true,
    })
    expect(hook.result.current.handedBack).toBe(1)
    expect(shown(hook)).toEqual([])
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('takes one a stop handed back out of the transcript though the session was read again after its echo', async () => {
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 't1' }),
          onEffect: () => {},
        }),
      { initialProps: { detail: idle } }
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt)
    })
    const onEvent = (ev: PwCodeStreamEvent) =>
      act(() => {
        hook.result.current.onEvent(ev)
      })
    onEvent({
      seq: 1,
      type: 'user_message',
      content: prompt,
      turnId: 't1',
      messageId: 'msg_1',
    })
    hook.rerender({
      detail: {
        status: 'running',
        turnId: 't1',
        lastSeq: 1,
        history: [{ kind: 'user', text: prompt, messageId: 'msg_1' }],
      },
    })
    onEvent({
      seq: 2,
      type: 'error',
      content: 'context canceled',
      turnId: 't1',
      interrupted: true,
    })
    expect(hook.result.current.handedBack).toBe(1)
    expect(hook.result.current.transcript?.messages).toEqual([])
  })

  it.each([
    ['failed', { content: failure }],
    ['was stopped', { content: 'context canceled', interrupted: true }],
  ])('keeps one the model read when its turn %s', async (_how, end) => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'prompt_read', turnId: 't1' },
      { seq: 3, type: 'error', turnId: 't1', ...end }
    )
    expect(hook.result.current.handedBack).toBe(0)
    expect(shown(hook)?.[0]).toBe(prompt)
    expect(await takeBack(hook)).toEqual([])
  })

  it('keeps one whose turn replied before it failed, as a skill does before its prompt counts as read', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Running the skill', turnId: 't1' },
      { seq: 3, type: 'error', content: failure, turnId: 't1' }
    )
    expect(hook.result.current.handedBack).toBe(0)
  })

  it('gives back one whose turn failed before the machine named it, with no echo to keep it drawn', async () => {
    let accept: (result: PwCodeSendResult) => void = () => {}
    const { hook } = setup(
      () =>
        new Promise(resolve => {
          accept = resolve
        })
    )
    let sending: Promise<string | null> | undefined
    await act(async () => {
      sending = hook.result.current.sendMessage(prompt)
    })
    feed(hook, {
      seq: 1,
      type: 'error',
      content: 'paste 3 was deleted',
      turnId: 't1',
    })
    expect(hook.result.current.handedBack).toBe(0)
    await act(async () => {
      accept({ turnId: 't1', queued: false })
      await sending
    })
    expect(hook.result.current.handedBack).toBe(1)
    expect(shown(hook)).toEqual([['error']])
    expect(await takeBack(hook)).toEqual([prompt])
  })

  it('gives back nothing over a gap in the feed, which may hold the read', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 5, type: 'replay_truncated' },
      { seq: 6, type: 'error', content: failure, turnId: 't1' }
    )
    expect(hook.result.current.handedBack).toBe(0)
  })

  it('gives back nothing of a turn another window sent', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'done', turnId: 't1' },
      {
        seq: 3,
        type: 'user_message',
        content: 'from the terminal',
        turnId: 't2',
      },
      { seq: 4, type: 'error', content: failure, turnId: 't2' }
    )
    expect(hook.result.current.handedBack).toBe(0)
  })

  it('gives back what was handed back ahead of what still waits', async () => {
    const effects: StreamEffect[] = []
    let next = 1
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: `t${next++}`, queued: next > 2 }),
        withdraw: async () => ({}),
        onEffect: e => effects.push(e),
      })
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt, { steer: false })
    })
    feed(hook, { seq: 1, type: 'user_message', content: prompt, turnId: 't1' })
    await act(async () => {
      await hook.result.current.sendMessage('and then the docs', {
        steer: false,
      })
    })
    feed(hook, { seq: 2, type: 'error', content: failure, turnId: 't1' })
    expect(await takeBack(hook)).toEqual([prompt, 'and then the docs'])
  })

  it('gives back one a turn handed back while a take-back waited, ahead of what it withdrew', async () => {
    let withdrawn: (result: PwCodeWithdrawResult) => void = () => {}
    let next = 1
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: `t${next++}`, queued: next > 2 }),
        withdraw: () =>
          new Promise(resolve => {
            withdrawn = resolve
          }),
        onEffect: () => {},
      })
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt, { steer: false })
    })
    feed(hook, { seq: 1, type: 'user_message', content: prompt, turnId: 't1' })
    await act(async () => {
      await hook.result.current.sendMessage('and then the docs', {
        steer: false,
      })
    })
    let taking: Promise<{ taken: { text: string }[] }> | undefined
    act(() => {
      taking = hook.result.current.takeBackPending()
    })
    feed(hook, { seq: 2, type: 'error', content: failure, turnId: 't1' })
    let taken: string[] = []
    await act(async () => {
      withdrawn({})
      taken = (await taking)?.taken.map(m => m.text) ?? []
    })
    expect(taken).toEqual([prompt, 'and then the docs'])
    expect(hook.result.current.handedBack).toBe(0)
  })

  it('leaves a failure to a take-back already running, though asked to let it go', async () => {
    let withdrawn: (result: PwCodeWithdrawResult) => void = () => {}
    let next = 1
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: idle,
        send: async () => ({ turnId: `t${next++}`, queued: next > 2 }),
        withdraw: () =>
          new Promise(resolve => {
            withdrawn = resolve
          }),
        onEffect: () => {},
      })
    )
    await act(async () => {
      await hook.result.current.sendMessage(prompt, { steer: false })
    })
    feed(hook, { seq: 1, type: 'user_message', content: prompt, turnId: 't1' })
    await act(async () => {
      await hook.result.current.sendMessage('and then the docs', {
        steer: false,
      })
    })
    let taking: Promise<{ taken: { text: string }[] }> | undefined
    act(() => {
      taking = hook.result.current.takeBackPending()
    })
    feed(hook, { seq: 2, type: 'error', content: failure, turnId: 't1' })
    // As a composer whose take is busy answers a second one with nothing.
    act(() => hook.result.current.dropShownHandedBack())
    expect(hook.result.current.handedBack).toBe(1)
    let taken: string[] = []
    await act(async () => {
      withdrawn({})
      taken = (await taking)?.taken.map(m => m.text) ?? []
    })
    expect(taken).toEqual([prompt, 'and then the docs'])
  })

  it('keeps one its turn replied to when a stop ends it on a machine that never reports a read', async () => {
    const hook = await sent()
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'chunk', content: 'Running the tests', turnId: 't1' },
      {
        seq: 3,
        type: 'error',
        content: 'context canceled',
        turnId: 't1',
        interrupted: true,
      }
    )
    expect(hook.result.current.handedBack).toBe(0)
    expect(shown(hook)?.[0]).toBe(prompt)
  })

  it('gives back a skill a stop ended before its read, on a machine that reports reads', async () => {
    const hook = await sent('t2')
    feed(
      hook,
      { seq: 1, type: 'prompt_read', turnId: 't1' },
      { seq: 2, type: 'done', turnId: 't1' },
      { seq: 3, type: 'user_message', content: prompt, turnId: 't2' },
      { seq: 4, type: 'chunk', content: 'Running the skill', turnId: 't2' },
      {
        seq: 5,
        type: 'error',
        content: 'context canceled',
        turnId: 't2',
        interrupted: true,
      }
    )
    expect(hook.result.current.handedBack).toBe(1)
  })

  it("takes another window's message and its stop out of the transcript when a stop hands it back there", async () => {
    const hook = await sent()
    const stop = (seq: number) => ({
      seq,
      type: 'error' as const,
      content: 'context canceled',
      turnId: 't2',
      interrupted: true,
    })
    const theirs = {
      seq: 3,
      type: 'user_message' as const,
      content: 'from the terminal',
      turnId: 't2',
    }
    feed(
      hook,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'done', turnId: 't1' },
      theirs,
      stop(4)
    )
    expect(hook.result.current.handedBack).toBe(0)
    expect(shown(hook)).toEqual([prompt])

    const read = await sent()
    feed(
      read,
      { seq: 1, type: 'user_message', content: prompt, turnId: 't1' },
      { seq: 2, type: 'done', turnId: 't1' },
      theirs,
      { seq: 4, type: 'prompt_read', turnId: 't2' },
      stop(5)
    )
    expect(shown(read)?.[1]).toBe('from the terminal')
  })

  it('follows no send the machine answers after a gap in the feed, which may hold its read', async () => {
    let accept: (result: PwCodeSendResult) => void = () => {}
    const { hook } = setup(
      () =>
        new Promise(resolve => {
          accept = resolve
        })
    )
    let sending: Promise<string | null> | undefined
    await act(async () => {
      sending = hook.result.current.sendMessage(prompt)
    })
    feed(hook, { seq: 5, type: 'replay_truncated' })
    await act(async () => {
      accept({ turnId: 't1', queued: false })
      await sending
    })
    feed(hook, {
      seq: 6,
      type: 'error',
      content: 'context canceled',
      turnId: 't1',
      interrupted: true,
    })
    expect(hook.result.current.handedBack).toBe(0)
  })
})

describe('usePwCodeTranscript reading a session again', () => {
  const ended = { durationMs: 900, endedAt: '2026-12-02T10:00:00Z' }
  const ids = (transcript: TranscriptState | null) =>
    [
      ...(transcript?.messages ?? []),
      ...(transcript?.streaming ? [transcript.streaming] : []),
    ].map(m => m.id)

  it('keeps the names of a turn it sent and streamed when a rewritten history is read', async () => {
    const effects: StreamEffect[] = []
    const first: PwCodeHistoryItem[] = [
      {
        kind: 'user',
        text: 'map the routes',
        messageId: 'msg_1',
        replyId: 'msg_1',
      },
      { kind: 'assistant', text: 'There are 21.', replyId: 'msg_1' },
      { kind: 'turn_end', turnEnd: ended, replyId: 'msg_1' },
    ]
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 't2' }),
          onEffect: e => effects.push(e),
        }),
      {
        initialProps: {
          detail: {
            status: 'idle',
            history: first,
            lastSeq: 10,
          } as PwCodeSessionDetail,
        },
      }
    )
    await act(async () => {
      await hook.result.current.sendMessage('now the tests')
    })
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({
        seq: 11,
        type: 'user_message',
        content: 'now the tests',
        turnId: 't2',
        messageId: 'msg_2',
      })
      onEvent({
        seq: 12,
        type: 'chunk',
        content: 'They pass.',
        turnId: 't2',
        replyId: 'msg_2',
      })
      onEvent({
        seq: 13,
        type: 'done',
        turnId: 't2',
        turnEnd: ended,
        replyId: 'msg_2',
      })
      onEvent({ seq: 14, type: 'history_changed' })
    })
    expect(effects).toContainEqual({ type: 'refetch' })
    const live = ids(hook.result.current.transcript)
    expect(live).toEqual(['u:msg_1', 'a:msg_1', 'u:msg_2', 'a:msg_2'])

    // The turn sits elsewhere in the history read again, where its place alone would rename it.
    hook.rerender({
      detail: {
        status: 'idle',
        lastSeq: 14,
        history: [
          { kind: 'compaction', text: '# Summary' },
          {
            kind: 'user',
            text: 'now the tests',
            messageId: 'msg_2',
            replyId: 'msg_2',
          },
          { kind: 'assistant', text: 'They pass.', replyId: 'msg_2' },
          { kind: 'turn_end', turnEnd: ended, replyId: 'msg_2' },
        ],
      },
    })
    expect(ids(hook.result.current.transcript)).toEqual(live.slice(2))
  })

  it('keeps the name of the reply a line after a typed command opened, across a read after a compaction', () => {
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 't1' }),
          onEffect: () => {},
        }),
      {
        initialProps: {
          detail: {
            status: 'idle',
            history: [],
            lastSeq: 0,
          } as PwCodeSessionDetail,
        },
      }
    )
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({
        seq: 1,
        type: 'user_message',
        content: 'ship',
        turnId: 't1',
        messageId: 'msg_1',
      })
      onEvent({
        seq: 2,
        type: 'chunk',
        content: 'shipped',
        turnId: 't1',
        replyId: 'msg_1',
      })
      onEvent({
        seq: 3,
        type: 'done',
        turnId: 't1',
        turnEnd: ended,
        replyId: 'msg_1',
      })
      onEvent({ seq: 4, type: 'history_changed' })
    })
    const compacted: PwCodeHistoryItem[] = [
      { kind: 'compaction', text: '# Summary' },
      { kind: 'goal_view', toolName: '/goal', text: 'Goal: ship' },
      { kind: 'notice', text: 'Goal: started', replyId: 'r2' },
    ]
    hook.rerender({
      detail: { status: 'idle', lastSeq: 4, history: compacted },
    })
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({ seq: 5, type: 'turn_start', turnId: 't2' })
      onEvent({
        seq: 6,
        type: 'chunk',
        content: 'step one',
        turnId: 't2',
        replyId: 'r2',
      })
      onEvent({
        seq: 7,
        type: 'done',
        turnId: 't2',
        turnEnd: ended,
        replyId: 'r2',
      })
    })
    const live = ids(hook.result.current.transcript)
    expect(live).toEqual(['h-u-1', 'a:r2'])

    hook.rerender({
      detail: {
        status: 'idle',
        lastSeq: 7,
        history: [
          ...compacted,
          { kind: 'assistant', text: 'step one', replyId: 'r2' },
          { kind: 'turn_end', turnEnd: ended, replyId: 'r2' },
        ],
      },
    })
    expect(ids(hook.result.current.transcript)).toEqual(live)
  })
})

describe('usePwCodeTranscript showing a subagent', () => {
  const child = (
    history: PwCodeHistoryItem[],
    lastSeq: number,
    running = false
  ): PwCodeSessionDetail => ({
    status: running ? 'running' : 'idle',
    history,
    lastSeq,
    ...(running
      ? { turnId: 'task-1', turnStartedAt: '2026-11-13T10:00:00Z' }
      : {}),
  })
  const task = [
    { kind: 'user' as const, text: 'Map the routes', fromMain: true },
    { kind: 'assistant' as const, text: 'Mapped.' },
  ]
  const texts = (transcript: TranscriptState | null) =>
    [
      ...(transcript?.messages ?? []),
      ...(transcript?.streaming ? [transcript.streaming] : []),
    ].map(m =>
      m.role === 'user'
        ? m.content
        : (m.parts ?? []).map(p => ('text' in p ? p.text : '')).join('')
    )

  function setupChild(
    initial: PwCodeSessionDetail | undefined,
    send: (text: string) => Promise<PwCodeSendResult> = async () => ({
      turnId: 'c1',
    }),
    steer?: (text: string) => Promise<PwCodeSteerResult>
  ) {
    const effects: StreamEffect[] = []
    const hook = renderHook(
      ({ detail }) =>
        usePwCodeTranscript({
          subagent: 'task-1',
          detail,
          send,
          ...(steer ? { steer } : {}),
          onEffect: e => effects.push(e),
        }),
      { initialProps: { detail: initial } }
    )
    return { hook, effects }
  }

  it('streams a turn prompted on it and leaves the main conversation out', () => {
    const { hook } = setupChild(child(task, 10))
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({ seq: 11, type: 'chunk', content: 'main reply' })
      onEvent({ seq: 12, type: 'chunk', id: 'task-2', content: 'other' })
      onEvent({ seq: 13, type: 'chunk', id: 'task-1', content: 'child reply' })
    })
    expect(texts(hook.result.current.transcript)).toEqual([
      'Map the routes',
      'Mapped.',
      'child reply',
    ])
  })

  it('asks for its history when the task it was given moves on', () => {
    const { hook, effects } = setupChild(child(task, 10, true))
    act(() => {
      hook.result.current.onEvent({
        seq: 11,
        type: 'subagent_action',
        id: 'task-1',
        content: 'ReadFile',
      })
    })
    expect(effects).toEqual([{ type: 'refetch' }])
  })

  it('keeps the frames that arrive before its history does', () => {
    const { hook } = setupChild(undefined)
    act(() => {
      const { onEvent } = hook.result.current
      onEvent({ seq: 9, type: 'chunk', id: 'task-1', content: 'old ' })
      onEvent({ seq: 11, type: 'chunk', id: 'task-1', content: 'new' })
    })
    hook.rerender({ detail: child(task, 10) })
    expect(texts(hook.result.current.transcript)).toEqual([
      'Map the routes',
      'Mapped.',
      'new',
    ])
  })

  it('shows a prompt once, whether its history has reached it or not', async () => {
    const { hook } = setupChild(child(task, 10))
    await act(async () => {
      await hook.result.current.sendMessage('Now check the tests')
    })
    act(() => {
      hook.result.current.onEvent({
        seq: 12,
        type: 'chunk',
        id: 'task-1',
        turnId: 'c1',
        content: 'Checking.',
      })
    })
    hook.rerender({ detail: child(task, 11, true) })
    expect(texts(hook.result.current.transcript)).toEqual([
      'Map the routes',
      'Mapped.',
      'Now check the tests',
      'Checking.',
    ])

    const told = { kind: 'user' as const, text: 'Now check the tests' }
    const reply = { kind: 'assistant' as const, text: 'Checking.' }
    hook.rerender({ detail: child([...task, told, reply], 12, true) })
    expect(texts(hook.result.current.transcript)).toEqual([
      'Map the routes',
      'Mapped.',
      'Now check the tests',
      'Checking.',
    ])
  })

  it('places a note it was handed where the daemon says it read it', async () => {
    const { hook, effects } = setupChild(
      child(task, 10, true),
      async () => ({ turnId: 'c1' }),
      async () => ({ delivered: true })
    )
    await act(async () => {
      await hook.result.current.sendMessage('Skip the vendored code')
    })
    expect(hook.result.current.transcript?.steered.map(m => m.content)).toEqual(
      ['Skip the vendored code']
    )
    act(() => {
      hook.result.current.onEvent({
        seq: 11,
        type: 'subagent_user_note',
        id: 'task-1',
        content: 'Skip the vendored code',
      })
    })
    expect(hook.result.current.transcript?.steered).toEqual([])
    expect(hook.result.current.transcript?.notes.map(m => m.content)).toEqual([
      'Skip the vendored code',
    ])
    expect(effects).toEqual([{ type: 'refetch' }])

    // Its history, read again, has the note where it was read, and nothing waits.
    const told = { kind: 'user' as const, text: 'Skip the vendored code' }
    hook.rerender({ detail: child([...task, told], 11, true) })
    expect(texts(hook.result.current.transcript)).toEqual([
      'Map the routes',
      'Mapped.',
      'Skip the vendored code',
    ])
    expect(hook.result.current.transcript?.steered).toEqual([])
  })

  it('reads its history again for a note the main session handed it', () => {
    const { hook, effects } = setupChild(child(task, 10, true))
    act(() => {
      hook.result.current.onEvent({
        seq: 11,
        type: 'subagent_user_note',
        id: 'task-1',
        content: '[Direction from the main session]\nCheck the tests too',
      })
    })
    expect(effects).toEqual([{ type: 'refetch' }])
  })
})

describe('usePwCodeTranscript messaging a subagent the page thinks is running', () => {
  const running: PwCodeSessionDetail = {
    status: 'running',
    history: [{ kind: 'assistant', text: 'Working.' }],
    lastSeq: 10,
    turnId: 'task-1',
    turnStartedAt: '2026-11-13T10:00:00Z',
  }
  const setupRunning = (send: () => Promise<PwCodeSendResult>) => {
    const effects: StreamEffect[] = []
    const hook = renderHook(() =>
      usePwCodeTranscript({
        subagent: 'task-1',
        detail: running,
        send,
        steer: async () => ({ delivered: false }),
        onEffect: e => effects.push(e),
      })
    )
    return { hook, effects }
  }

  it('starts its next turn with a message no running turn took', async () => {
    const { hook } = setupRunning(async () => ({ turnId: 'c1' }))
    await act(async () => {
      await hook.result.current.sendMessage('Now check the tests')
    })
    const { transcript } = hook.result.current
    expect(transcript?.queued).toEqual([])
    expect(transcript?.messages.at(-1)?.content).toBe('Now check the tests')
    expect(turnRunning(transcript)).toBe(true)
  })

  it('reads its history again when it refuses the message', async () => {
    const { hook, effects } = setupRunning(async () => ({ error: 'busy' }))
    await act(async () => {
      await hook.result.current.sendMessage('Now check the tests')
    })
    expect(effects).toEqual([{ type: 'refetch' }])
  })
})

describe('usePwCodeTranscript opened while messages wait on the machine', () => {
  const pastes = [
    { placeholder: '[Pasted text #1 +3 lines]', id: 1, lines: 3, bytes: 13 },
  ]
  const previews = [{ mime: 'image/png', data: 'iVBORw0KGgo=' }]
  const images: PwCodeImageRef[] = [
    { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
  ]
  const text = 'and then [Pasted text #1 +3 lines] [Image #1]'
  const running: PwCodeSessionDetail = {
    status: 'running',
    turnId: 'tn-1',
    turnStartedAt: '2026-12-11T17:00:00Z',
    lastSeq: 4,
    history: [{ kind: 'user', text: 'first', turnId: 'tn-1' }],
    queued: [
      { text, pastes, images: previews, imageRefs: images, turnId: 'tn-2' },
    ],
    steered: [{ text: 'also the docs', noteId: 'note-1' }],
  }

  function opened(detail = running) {
    const withdraw = vi.fn(async (_turnId: string) => ({}))
    const withdrawDirection = vi.fn(async (_noteId: string) => ({}))
    const hook = renderHook(
      ({ detail }: { detail: PwCodeSessionDetail }) =>
        usePwCodeTranscript({
          detail,
          send: async () => ({ turnId: 'tn-3', queued: true }),
          withdraw,
          withdrawDirection,
          onEffect: () => {},
        }),
      { initialProps: { detail } }
    )
    return { hook, withdraw, withdrawDirection }
  }
  type Hook = ReturnType<typeof opened>['hook']
  const feed = (
    hook: Hook,
    ...events: Parameters<Hook['result']['current']['onEvent']>[0][]
  ) =>
    act(() => {
      for (const ev of events) {
        hook.result.current.onEvent(ev)
      }
    })
  const waiting = (hook: Hook) => {
    const { queued = [], steered = [] } = hook.result.current.transcript ?? {}
    return {
      queued: queued.map(m => m.content),
      steered: steered.map(m => m.content),
    }
  }
  const users = (hook: Hook) =>
    hook.result.current.transcript?.messages
      .filter(m => m.role === 'user')
      .map(m => m.content)

  it('queues follow-ups until the last waiting message starts its turn', async () => {
    const steer = vi.fn(async () => ({ delivered: true }))
    const send = vi.fn(async () => ({ turnId: 'tn-3', queued: true }))
    const hook = renderHook(() =>
      usePwCodeTranscript({ detail: running, send, steer, onEffect: () => {} })
    )
    await act(async () => {
      await hook.result.current.sendMessage('third')
    })
    expect(steer).not.toHaveBeenCalled()
    expect(send).toHaveBeenCalledWith(
      'third',
      undefined,
      undefined,
      expect.anything()
    )
    expect(waiting(hook).queued).toEqual([text, 'third'])

    feed(
      hook,
      { seq: 5, type: 'done', turnId: 'tn-1' },
      { seq: 6, type: 'user_message', content: text, turnId: 'tn-2' },
      { seq: 7, type: 'done', turnId: 'tn-2' },
      { seq: 8, type: 'user_message', content: 'third', turnId: 'tn-3' }
    )
    await act(async () => {
      await hook.result.current.sendMessage('also the tests')
    })
    expect(steer).toHaveBeenCalledWith(
      'also the tests',
      undefined,
      undefined,
      expect.anything()
    )
    expect(send).toHaveBeenCalledTimes(1)
  })

  it('shows what the machine holds, as it was sent', () => {
    const { hook } = opened()
    expect(waiting(hook)).toEqual({
      queued: [text],
      steered: ['also the docs'],
    })
    const queued = hook.result.current.transcript?.queued[0]
    expect(queued?.pastes).toEqual(pastes)
    expect(queued?.attachments).toHaveLength(1)
    expect(turnRunning(hook.result.current.transcript)).toBe(true)
  })

  it('places each once where its echo says', () => {
    const { hook } = opened()
    feed(
      hook,
      { seq: 5, type: 'user_note', content: 'also the docs', noteId: 'note-1' },
      { seq: 6, type: 'chunk', content: 'reading the docs', turnId: 'tn-1' },
      { seq: 7, type: 'done', turnId: 'tn-1' },
      { seq: 8, type: 'user_message', content: text, turnId: 'tn-2' }
    )
    expect(waiting(hook)).toEqual({ queued: [], steered: [] })
    expect(users(hook)).toEqual(['first', 'also the docs', text])
  })

  it('takes them back from the machine with the uploads they were sent with', async () => {
    const { hook, withdraw, withdrawDirection } = opened()
    const queued = hook.result.current.transcript?.queued[0]?.id ?? ''
    const steered = hook.result.current.transcript?.steered[0]?.id ?? ''
    expect(hook.result.current.canRemoveQueued(queued)).toBe(true)
    expect(hook.result.current.canRemoveQueued(steered)).toBe(true)
    let result: Awaited<
      ReturnType<typeof hook.result.current.takeBackPending>
    > | null = null
    await act(async () => {
      result = await hook.result.current.takeBackPending()
    })
    expect(result).toEqual({
      taken: [{ text: 'also the docs' }, { text, pastes, images, previews }],
      refusal: null,
    })
    expect(withdraw).toHaveBeenCalledWith('tn-2')
    expect(withdrawDirection).toHaveBeenCalledWith('note-1')
    expect(waiting(hook)).toEqual({ queued: [], steered: [] })
  })

  it('shows none twice through a read that lists them again, its own sends included', async () => {
    const { hook } = opened()
    await act(async () => {
      await hook.result.current.sendMessage('third', { steer: false })
    })
    hook.rerender({
      detail: {
        ...running,
        queued: [...(running.queued ?? []), { text: 'third', turnId: 'tn-3' }],
      },
    })
    expect(waiting(hook)).toEqual({
      queued: [text, 'third'],
      steered: ['also the docs'],
    })
  })

  it('keeps its own message waiting through a read that shows no turn but lists it', async () => {
    const { hook } = opened()
    await act(async () => {
      await hook.result.current.sendMessage('third', { steer: false })
    })
    hook.rerender({
      detail: {
        status: 'idle',
        lastSeq: 4,
        history: running.history ?? [],
        queued: [{ text: 'third', turnId: 'tn-3' }],
      },
    })
    expect(waiting(hook)).toEqual({ queued: ['third'], steered: [] })
    expect(turnRunning(hook.result.current.transcript)).toBe(false)
  })

  it('keeps a queued turn between leaving the queue and echoing its prompt', async () => {
    const { hook } = opened()
    await act(async () => {
      await hook.result.current.sendMessage('third', { steer: false })
    })
    hook.rerender({
      detail: { ...running, queued: [{ text: 'third', turnId: 'tn-3' }] },
    })
    hook.rerender({
      detail: { ...running, turnId: 'tn-3', queued: [], lastSeq: 5 },
    })
    feed(hook, {
      seq: 6,
      type: 'user_message',
      turnId: 'tn-3',
      content: 'third',
    })
    expect(waiting(hook).queued).toEqual([])
    expect(users(hook)).toEqual(['first', 'third'])
  })

  it.each([
    [
      'in its history',
      {
        history: [
          { kind: 'user', text: 'first' },
          { kind: 'assistant', text: 'done' },
          { kind: 'user', text },
          { kind: 'assistant', text: 'reading' },
        ],
      },
    ],
    [
      'above where its history starts',
      {
        historyStart: 3,
        history: [{ kind: 'assistant', text: 'reading' }],
        earlier: { prompts: ['first', text] },
      },
    ],
  ] satisfies [string, Partial<PwCodeSessionDetail>][])(
    'lets go of one whose turn a read shows running with the prompt %s, as after its echo was missed',
    (_where, read) => {
      const { hook } = opened()
      hook.rerender({
        detail: {
          status: 'running',
          turnId: 'tn-2',
          turnStartedAt: '2026-12-11T17:05:00Z',
          lastSeq: 9,
          ...read,
        },
      })
      expect(waiting(hook)).toEqual({ queued: [], steered: [] })
      expect(users(hook)?.filter(content => content === text)).toHaveLength(
        read.history.filter(item => item.kind === 'user' && item.text === text)
          .length
      )
    }
  )

  it('keeps one that repeats an earlier prompt until its own is placed', () => {
    const repeated: PwCodeSessionDetail = {
      ...running,
      history: [{ kind: 'user', text: 'continue', turnId: 'tn-1' }],
      queued: [{ text: 'continue', turnId: 'tn-2' }],
      steered: [{ text: 'continue', noteId: 'note-1' }],
    }
    const { hook } = opened(repeated)
    const started: PwCodeSessionDetail = {
      status: 'running',
      turnId: 'tn-2',
      turnStartedAt: '2026-12-11T17:05:00Z',
      lastSeq: 7,
      history: [
        { kind: 'user', text: 'continue' },
        { kind: 'user', text: 'continue' },
      ],
    }
    hook.rerender({ detail: started })
    expect(waiting(hook)).toEqual({ queued: ['continue'], steered: [] })
    hook.rerender({
      detail: {
        ...started,
        lastSeq: 9,
        history: [
          ...(started.history ?? []),
          { kind: 'user', text: 'continue' },
        ],
      },
    })
    expect(waiting(hook)).toEqual({ queued: [], steered: [] })
    expect(users(hook)).toEqual(['continue', 'continue', 'continue'])
  })

  it('reads the session again when the machine refuses to give one back', async () => {
    const effects: StreamEffect[] = []
    const hook = renderHook(() =>
      usePwCodeTranscript({
        detail: running,
        send: async () => ({}),
        withdraw: async () => ({ error: 'its turn has started' }),
        onEffect: e => effects.push(e),
      })
    )
    const id = hook.result.current.transcript?.queued[0]?.id ?? ''
    await act(async () => {
      expect(await hook.result.current.removeQueued(id)).toBe(
        'its turn has started'
      )
    })
    expect(effects).toEqual([{ type: 'refetch' }])
  })

  it('lets go of what a later read no longer lists', () => {
    const { hook } = opened()
    hook.rerender({ detail: { ...running, queued: [], steered: [] } })
    expect(waiting(hook)).toEqual({ queued: [], steered: [] })
  })

  it('does not restore a withdrawn direction when a stale read still lists it', () => {
    const { hook } = opened()
    feed(hook, { seq: 5, type: 'user_note_withdrawn', noteId: 'note-1' })
    hook.rerender({ detail: { ...running } })
    expect(waiting(hook)).toEqual({ queued: [text], steered: [] })
    expect(users(hook)).toEqual(['first'])
  })

  it('leaves out one whose echo came after the read it is listed in', () => {
    const { hook } = opened()
    feed(
      hook,
      { seq: 5, type: 'done', turnId: 'tn-1' },
      { seq: 6, type: 'user_message', content: text, turnId: 'tn-2' }
    )
    hook.rerender({ detail: { ...running } })
    expect(waiting(hook).queued).toEqual([])
    expect(users(hook)).toEqual(['first', text])
  })

  it('gives back one a stop hands back before the model read it', () => {
    const { hook } = opened({ ...running, steered: [] })
    feed(
      hook,
      { seq: 5, type: 'done', turnId: 'tn-1' },
      { seq: 6, type: 'user_message', content: text, turnId: 'tn-2' },
      {
        seq: 7,
        type: 'error',
        content: 'context canceled',
        turnId: 'tn-2',
        interrupted: true,
      }
    )
    expect(hook.result.current.handedBack).toBe(1)
    expect(users(hook)).toEqual(['first'])
  })

  it('adopts nothing into a subagent, whose read holds no queue', () => {
    const hook = renderHook(() =>
      usePwCodeTranscript({
        subagent: 'task-1',
        detail: running,
        send: async () => ({}),
        onEffect: () => {},
      })
    )
    expect(hook.result.current.transcript?.queued).toEqual([])
    expect(hook.result.current.transcript?.steered).toEqual([])
  })
})
