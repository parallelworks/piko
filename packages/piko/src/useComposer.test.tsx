// @vitest-environment jsdom
import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import en from '../locales/en/agents.json'
import { heldAnswers } from '../test/fakeApi'
import { feedSockets, lastSocket } from '../test/fakeSocket'
import {
  detail,
  frames,
  hostApi,
  machine,
  openSession,
  opened,
  png,
  session,
} from '../test/sessionHost'
import { historyToMessages } from './transcript'
import type { PwCodeHistoryItem } from './types'
import {
  promptHistory,
  stopTurn,
  typedPrompts,
  useCommandOutputs,
} from './useComposer'

const item = (
  kind: PwCodeHistoryItem['kind'],
  rest: Partial<PwCodeHistoryItem> = {}
): PwCodeHistoryItem => ({ kind, ...rest })

const messages = '/api/code/machines/m1/sessions/s1/messages'
const direction = '/api/code/machines/m1/sessions/s1/direction'
const shell = '/api/code/machines/m1/sessions/s1/shell'
const commands = '/api/code/machines/m1/sessions/s1/commands'
const compact = '/api/code/machines/m1/sessions/s1/compact'
const archive = '/api/code/machines/m1/sessions/s1/archive'
const stop = '/api/code/machines/m1/sessions/s1/stop'

type Open = ReturnType<typeof openSession>

async function send(open: Open, text: string) {
  let accepted: boolean | undefined
  await act(async () => {
    accepted = await open.hook.result.current.composer.send(text)
  })
  return accepted
}

const composer = (open: Open) => open.hook.result.current.composer
const notice = (open: Open) =>
  open.hook.result.current.conversation.notice?.text

/** A turn the feed says has started, so typed text steers it. */
function turnRuns() {
  frames({ seq: 1, type: 'turn_start', turnId: 't0' })
}

describe('promptHistory', () => {
  it('keeps each person apart', () => {
    expect(promptHistory('carol').name).not.toBe(promptHistory('alice').name)
  })

  it('keeps each conversation apart', () => {
    const names = [
      promptHistory('carol').name,
      promptHistory('carol', { id: 's1', messages: [] }).name,
      promptHistory('carol', { id: 's2', messages: [] }).name,
      promptHistory('carol', { id: 's1:sub1', messages: [] }).name,
    ]
    expect(new Set(names).size).toBe(names.length)
  })

  it('seeds a conversation with what was typed into it', () => {
    const messages = historyToMessages([
      item('user', { text: 'started from the new session page' }),
    ])
    expect(promptHistory('carol', { id: 's1', messages }).seed).toEqual([
      'started from the new session page',
    ])
  })

  // A session read from its end holds only the end's messages; what was typed before comes with it.
  it('seeds a conversation read from its end with every prompt typed into it', () => {
    const messages = historyToMessages([item('user', { text: 'latest' })])
    expect(
      promptHistory('carol', {
        id: 's1',
        messages,
        typed: ['first', 'second', 'latest'],
      }).seed
    ).toEqual(['first', 'second', 'latest'])
  })

  it.each([
    ['/auth', true],
    ['/auth sk-secret', true],
    ['/auth\tsk-secret', true],
    ['/authors of this file', false],
    ['tell me about /auth', false],
    ['/review', false],
  ])('skip(%j) is %s', (text, skipped) => {
    expect(promptHistory('carol').skip?.(text)).toBe(skipped)
  })
})

describe('typedPrompts', () => {
  it('keeps what the reader typed, oldest first, and nothing the session recorded', () => {
    const messages = historyToMessages([
      item('user', { text: 'first prompt' }),
      item('assistant', { text: 'a reply' }),
      item('user', { text: '<command-input>/help</command-input>' }),
      item('user', {
        text: '<shell-input>ls</shell-input>\n<shell-stdout>a.go</shell-stdout>',
      }),
      item('goal_view', { toolName: '/goal pause', text: 'Goal paused' }),
      item('user', { text: 'from the main session', fromMain: true }),
      item('user', { text: 'second prompt' }),
      item('user', { text: '/deploy staging' }),
      item('notice', { text: '⚡ activated skill /deploy · user skill' }),
    ])
    expect(messages.at(-1)?.commandAnswer).toBeDefined()
    expect(typedPrompts(messages)).toEqual([
      'first prompt',
      'second prompt',
      '/deploy staging',
    ])
  })
})

describe('typedPrompts of text nobody typed', () => {
  // As the machine sends it, which the platform's spec does not list.
  const marked: object = { untyped: true }
  const recalled = (...items: PwCodeHistoryItem[]) =>
    typedPrompts(historyToMessages(items))

  it.each([
    '!touch ran',
    '\n !touch ran',
    '/clear and more',
    '/permissions allow Bash(touch *)',
    '/clear\uFEFF/x',
  ])('leaves out %j, which needs no mark', text => {
    expect(recalled(item('user', { text }))).toEqual([])
  })

  it.each([
    '/review it',
    '/fix.all it',
    '/déploie it',
    '/mcp__gh__a/b x',
    '/notes.txt is odd',
  ])(
    'leaves out %j where the machine marks it, and keeps it unmarked',
    text => {
      expect(recalled(item('user', { text }))).toEqual([text])
      expect(recalled(item('user', { text, ...marked }))).toEqual([])
    }
  )

  it.each(['/* a comment */', '/etc/passwd is odd'])(
    'keeps %j, which the machine never marks',
    text => {
      expect(recalled(item('user', { text }))).toEqual([text])
    }
  )

  it('keeps the prompts a session runs as messages', () => {
    const typed = ['/loop 5m check the build', '/code-review high', '/deploy']
    expect(recalled(...typed.map(text => item('user', { text })))).toEqual(
      typed
    )
  })
})

describe('useCommandOutputs', () => {
  it('keeps each output until it is dismissed or the conversation moves on', () => {
    const { result } = renderHook(() => useCommandOutputs())
    act(() => result.current.add('/status', 'Model: gpt'))
    act(() => result.current.add('/cost', '$0.10'))
    expect(result.current.outputs.map(o => o.command)).toEqual([
      '/status',
      '/cost',
    ])
    act(() => result.current.dismiss(result.current.outputs[0]?.id ?? 0))
    expect(result.current.outputs.map(o => o.command)).toEqual(['/cost'])
    act(() => result.current.clear())
    expect(result.current.outputs).toEqual([])
  })
})

describe('usePwCodeComposer sending what was typed', () => {
  it('keeps follow-ups editable and sends them in order even if the first message fails', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${messages}`] = held.answer
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note' },
    }
    const open = await opened(openSession(host))
    const conversation = () => open.hook.result.current.conversation
    expect(composer(open).canRewind).toBe(true)
    let first: Promise<boolean>
    await act(async () => {
      first = composer(open).send('one')
    })
    expect(composer(open).composer.disabled).toBe(false)
    expect(composer(open).canRewind).toBe(false)
    let second: Promise<boolean>
    let third: Promise<boolean>
    await act(async () => {
      second = composer(open).send('two')
      third = composer(open).send('three')
    })
    expect(conversation().queued.map(m => m.content)).toEqual(['two', 'three'])
    expect(host.posts(direction)).toHaveLength(0)
    expect(host.posts(messages)).toHaveLength(1)

    await act(async () => {
      held.release({ status: 502, body: { code: 'agents_unreachable' } })
      expect(await first).toBe(false)
    })
    expect(conversation().notice?.unreachable).toBe(true)
    expect(conversation().sending).toBe(true)
    expect(host.posts(messages).map(p => p.body)).toMatchObject([
      { text: 'one' },
      { text: 'two' },
    ])
    expect(host.posts(direction)).toHaveLength(0)
    await act(async () => {
      held.release({ body: { turnId: 't2' } })
      expect(await second).toBe(true)
      expect(await third).toBe(true)
    })
    expect(host.posts(direction).map(p => p.body)).toMatchObject([
      { text: 'three' },
    ])
    expect(conversation().sending).toBe(false)
    expect(conversation().notice).toBeNull()
    expect(conversation().all.map(m => m.content)).toEqual(['two', 'three'])
  })

  it('sends a message with the images waiting to go with it', async () => {
    const host = hostApi()
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    host.state.routes['POST /api/code/machines/m1/sessions/s1/images'] = {
      body: { path: '/cache/s1/image-1.png' },
    }
    const open = await opened(openSession(host))
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )

    expect(await send(open, 'compare these')).toBe(true)
    expect(host.posts(messages)[0]?.body).toEqual({
      text: 'compare these [Image #1]',
      images: [
        {
          placeholder: '[Image #1]',
          path: '/cache/s1/image-1.png',
          mime: 'image/png',
        },
      ],
    })
    expect(open.hook.result.current.images.images).toEqual([])
    expect(
      open.hook.result.current.conversation.messages.map(m => m.content)
    ).toEqual(['compare these [Image #1]'])
  })

  it('hands back a message the session refused, with its images, and says why', async () => {
    const host = hostApi()
    host.state.routes[`POST ${messages}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    host.state.routes['POST /api/code/machines/m1/sessions/s1/images'] = {
      body: { path: '/cache/s1/image-1.png' },
    }
    const open = await opened(openSession(host))
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )

    expect(await send(open, 'hello')).toBe(false)
    expect(notice(open)).toBe('refused: forbidden')
    expect(
      open.hook.result.current.images.images.map(i => i.placeholder)
    ).toEqual(['[Image #1]'])
  })

  it.each([false, true])(
    'checks for a new copy after losing the reply while away (accepted: %s)',
    async accepted => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.routes[`POST ${messages}`] = held.answer
      const prompt = item('user', { text: 'try again' })
      host.state.detail = detail({ history: [prompt] })
      const open = await opened(openSession(host))
      let sent: Promise<boolean> = Promise.resolve(false)
      act(() => {
        sent = composer(open).send('try again')
      })
      await waitFor(() => expect(held.held).toHaveLength(1))
      open.hook.unmount()
      if (accepted) {
        host.state.detail = detail({ history: [prompt, prompt], lastSeq: 4 })
      }
      held.release({ status: 504, body: { code: 'upstream_no_answer' } })
      expect(await sent).toBe(accepted)
      expect(host.posts(messages)).toHaveLength(1)
    }
  )

  it.each([
    ['a message', messages, false],
    ['a direction', direction, true],
  ])(
    'sends %s that got no answer again under the same name, showing it once',
    async (_case, path, steers) => {
      const host = hostApi()
      host.state.machine = machine({ sendIds: true })
      let tries = 0
      host.state.routes[`POST ${path}`] = () => {
        tries += 1
        return tries === 1
          ? { status: 504, body: { code: 'upstream_no_answer' } }
          : {
              body: steers
                ? { delivered: true, id: 'note-1' }
                : { turnId: 't1' },
            }
      }
      const open = await opened(openSession(host))
      if (steers) {
        turnRuns()
      }
      expect(await send(open, 'merged')).toBe(true)
      const names = host
        .posts(path)
        .map(call => (call.body as { sendId?: string }).sendId)
      expect(names).toHaveLength(2)
      expect(names[0]).toBeTruthy()
      expect(names[1]).toBe(names[0])
      expect(host.posts(steers ? messages : direction)).toHaveLength(0)
      expect(notice(open)).toBeUndefined()
      const { transcript } = open.hook.result.current.conversation
      expect(
        [
          ...(transcript?.messages ?? []),
          ...(transcript?.steered ?? []),
          ...(transcript?.queued ?? []),
        ].map(m => m.content)
      ).toEqual(['merged'])
    }
  )

  it.each([
    ['its answer', { status: 504, body: { code: 'upstream_no_answer' } }],
    ['a repeat refused', { status: 403, body: { code: 'forbidden' } }],
  ])(
    'does not hand back or repeat a message the session holds, for all that was lost was %s',
    async (_case, later) => {
      const host = hostApi()
      host.state.machine = machine({ sendIds: true })
      host.state.detail = detail({ lastSeq: 1 })
      const landed = () => {
        host.state.detail = detail({
          history: [item('user', { text: 'merged' })],
          lastSeq: 4,
        })
      }
      let tries = 0
      host.state.routes[`POST ${messages}`] = () => {
        tries += 1
        if (tries === 1 && later.status === 504) {
          landed()
        } else if (tries === 2) {
          landed()
          return later
        }
        return { status: 504, body: { code: 'upstream_no_answer' } }
      }
      const open = await opened(openSession(host))
      expect(await send(open, 'merged')).toBe(true)
      expect(host.posts(messages)).toHaveLength(later.status === 504 ? 1 : 2)
      expect(notice(open)).toBeUndefined()
    }
  )

  it('does not run a direction as a turn when only its repeat was refused', async () => {
    const host = hostApi()
    host.state.machine = machine({ sendIds: true })
    let tries = 0
    host.state.routes[`POST ${direction}`] = () => {
      tries += 1
      return tries === 1
        ? { status: 504, body: { code: 'upstream_no_answer' } }
        : { status: 404, body: { code: 'agents_session_not_live' } }
    }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(false)
    expect(host.posts(direction)).toHaveLength(2)
    expect(host.posts(messages)).toHaveLength(0)
    expect(notice(open)).toBe(en.detail.steerUncertain)
  })

  it('stops without waiting out the repeats of a message no answer comes for', async () => {
    const host = hostApi()
    host.state.machine = machine({ sendIds: true })
    host.state.routes[`POST ${messages}`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    const open = await opened(openSession(host))
    let sent: Promise<boolean> = Promise.resolve(true)
    act(() => {
      sent = composer(open).send('merged')
    })
    await waitFor(() => expect(host.posts(messages)).toHaveLength(1))
    await act(() => composer(open).turn.stop())
    expect(await sent).toBe(false)
    expect(host.posts(messages)).toHaveLength(1)
    expect(host.posts(stop)).toHaveLength(1)

    let tries = 0
    host.state.routes[`POST ${messages}`] = () => {
      tries += 1
      return tries === 1
        ? { status: 504, body: { code: 'upstream_no_answer' } }
        : { body: { turnId: 't1' } }
    }
    expect(await send(open, 'try again')).toBe(true)
    expect(tries).toBe(2)
  })

  it('takes back word that the machine cannot be reached once a message gets through', async () => {
    const host = hostApi()
    host.state.routes[`POST ${messages}`] = {
      status: 502,
      body: { code: 'agents_unreachable' },
    }
    const open = await opened(openSession(host))
    expect(await send(open, 'yes')).toBe(false)
    expect(open.hook.result.current.conversation.notice).toMatchObject({
      text: 'refused: agents_unreachable',
      unreachable: true,
    })

    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    expect(await send(open, 'yes')).toBe(true)
    expect(open.hook.result.current.conversation.notice).toBeNull()
  })

  it.each([
    ['takes back', 'agents_unreachable', null],
    ['keeps', 'agents_session_busy', 'refused: agents_session_busy'],
  ])(
    '%s a refusal like %s once the feed reconnects',
    async (_case, code, kept) => {
      const host = hostApi()
      host.state.routes[`POST ${messages}`] = { status: 502, body: { code } }
      const open = await opened(openSession(host))
      expect(await send(open, 'yes')).toBe(false)
      act(() => lastSocket().close())
      expect(notice(open)).toBe(`refused: ${code}`)

      await waitFor(() => expect(feedSockets()).toHaveLength(2), {
        timeout: 2000,
      })
      act(() => lastSocket().open())
      expect(notice(open) ?? null).toBe(kept)
    }
  )

  // A computer's daemon reconnecting is briefly unknown to the platform, while its turn runs on.
  it('takes back that a computer was not found once the feed reconnects', async () => {
    const host = hostApi()
    const answered = '/api/code/machines/m1/sessions/s1/approvals/ap-1'
    host.state.routes[`POST ${answered}`] = {
      status: 404,
      body: { code: 'agents_machine_not_found' },
    }
    const open = await opened(openSession(host))
    frames({
      seq: 1,
      type: 'approval_request',
      approval: {
        id: 'ap-1',
        kind: 'confirm',
        createdAt: '2026-12-08T10:00:00Z',
      },
    })
    act(() => lastSocket().close())
    await act(() =>
      open.hook.result.current.conversation.answerApproval('ap-1', {
        kind: 'confirm',
        allowed: true,
      })
    )
    expect(notice(open)).toBe('refused: agents_machine_not_found')

    await waitFor(() => expect(feedSockets()).toHaveLength(2), {
      timeout: 2000,
    })
    act(() => lastSocket().open())
    expect(notice(open)).toBeUndefined()
  })

  it('hands the running turn what is typed as direction', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = { body: { delivered: true } }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(true)
    expect(host.posts(direction)[0]?.body).toEqual({ text: 'also the docs' })
    expect(host.posts(messages)).toHaveLength(0)
  })

  it('never runs a direction twice when no answer came back', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(false)
    expect(host.posts(messages)).toHaveLength(0)
    expect(notice(open)).toBe(en.detail.steerUncertain)
  })

  it('offers to have the turn read a steered message now while the model has not read it', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await opened(openSession(host))
    expect(composer(open).sendNow.available).toBe(false)
    turnRuns()
    expect(composer(open).sendNow.available).toBe(false)
    expect(await send(open, 'also the docs')).toBe(true)
    expect(composer(open).sendNow.available).toBe(true)

    await act(() => composer(open).sendNow.send())
    expect(host.posts(`${direction}/now`)).toHaveLength(1)

    frames({
      seq: 2,
      type: 'user_note',
      content: 'also the docs',
      turnId: 't0',
    })
    expect(composer(open).sendNow.available).toBe(false)
    expect(composer(open).sendNow.sending).toBe(false)
  })

  it('keeps a snapshot direction pending between leaving the queue and reaching history', async () => {
    const host = hostApi()
    const text = 'Check the docs'
    const previous = { kind: 'user' as const, text }
    host.state.detail = detail({
      status: 'running',
      turnId: 't0',
      lastSeq: 1,
      history: [previous],
      steered: [{ text, noteId: 'one' }],
    })
    const open = await opened(openSession(host))
    await act(() => composer(open).sendNow.send())
    const transcript = () => open.hook.result.current.conversation.transcript
    host.state.detail = { ...host.state.detail, lastSeq: 4, steered: [] }
    frames({ seq: 3, type: 'replay_truncated' })
    await waitFor(() => expect(transcript()?.cursor).toBe(4))
    expect(composer(open).sendNow.sending).toBe(true)
    expect(transcript()?.steered).toHaveLength(1)
    host.state.detail = {
      ...host.state.detail,
      history: [previous, previous],
      lastSeq: 7,
    }
    frames({ seq: 6, type: 'replay_truncated' })
    await waitFor(() => expect(transcript()?.cursor).toBe(7))
    expect(composer(open).sendNow.sending).toBe(false)
    expect(transcript()?.steered).toEqual([])
  })

  it('does not accept another window’s same-text echo as acknowledgment', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'mine' },
    }
    const open = await opened(openSession(host))
    turnRuns()
    const content = 'Check the docs'
    expect(await send(open, content)).toBe(true)
    await act(() => composer(open).sendNow.send())
    frames({ seq: 2, type: 'user_note', noteId: 'other', content })
    expect(composer(open).sendNow.sending).toBe(true)
    frames({ seq: 3, type: 'user_note', noteId: 'mine', content })
    expect(composer(open).sendNow.sending).toBe(false)
  })

  it.each(['mine', 'other'])(
    'matches an early echo from %s only by the eventual receipt',
    async noteId => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.routes[`POST ${direction}`] = held.answer
      const open = await opened(openSession(host))
      turnRuns()
      const content = 'Check the docs'
      await act(async () => {
        void composer(open).send(content, undefined, { now: true })
      })
      frames({ seq: 2, type: 'user_note', noteId, content })
      await act(async () =>
        held.release({ body: { delivered: true, id: 'mine' } })
      )
      const pending = noteId === 'other'
      expect(host.posts(`${direction}/now`)).toHaveLength(pending ? 1 : 0)
      expect(composer(open).sendNow.sending).toBe(pending)
      if (pending) {
        frames({ seq: 3, type: 'user_note', noteId: 'mine', content })
      }
      expect(open.hook.result.current.conversation.transcript?.steered).toEqual(
        []
      )
      expect(composer(open).sendNow.sending).toBe(false)
    }
  )

  it.each(['mine', 'other', 'neither'])(
    'matches same-text snapshot directions by receipt after withdrawing %s',
    async withdrawn => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.routes[`POST ${direction}`] = held.answer
      host.state.detail = detail({
        status: 'running',
        turnId: 't0',
        turnStartedAt: '2026-01-01T00:00:00Z',
        lastSeq: 1,
        history: [{ kind: 'user', text: 'Starting prompt' }],
      })
      const open = await opened(openSession(host))
      const text = 'Check the docs'
      await act(async () => {
        void composer(open).send(text, undefined, { now: true })
      })
      const transcript = () => open.hook.result.current.conversation.transcript
      const localId = transcript()?.steered[0]?.id
      const ids = withdrawn === 'neither' ? ['other', 'mine'] : [withdrawn]
      host.state.detail = {
        ...host.state.detail,
        lastSeq: 4,
        steered: ids.map(noteId => ({ text, noteId })),
      }
      frames({ seq: 3, type: 'replay_truncated' })
      await waitFor(() => expect(transcript()?.cursor).toBe(4))
      expect(transcript()?.steered.map(m => m.id)).toEqual([localId])
      if (withdrawn !== 'neither') {
        frames({ seq: 5, type: 'user_note_withdrawn', noteId: withdrawn })
      }
      await act(async () =>
        held.release({ body: { delivered: true, id: 'mine' } })
      )
      const pending = withdrawn !== 'mine'
      expect(host.posts(`${direction}/now`)).toHaveLength(pending ? 1 : 0)
      expect(composer(open).sendNow.sending).toBe(pending)
      if (withdrawn === 'neither') {
        expect(transcript()?.steered).toHaveLength(2)
        expect(composer(open).sendNow.pendingIds).toEqual(new Set([localId]))
        frames({ seq: 5, type: 'user_note_withdrawn', noteId: 'other' })
      }
      if (pending) {
        expect(transcript()?.steered.map(m => m.id)).toEqual([localId])
        frames({ seq: 6, type: 'user_note', noteId: 'mine', content: text })
      }
      expect(transcript()?.steered).toEqual([])
      expect(composer(open).sendNow.sending).toBe(false)
    }
  )

  it('does not request a read again if the feed confirmed it but the receipt was lost', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${direction}`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    const content = 'Check the docs'
    let sent: Promise<boolean>
    await act(async () => {
      sent = composer(open).send(content, undefined, { now: true })
    })
    frames({ seq: 2, type: 'user_note', noteId: 'one', content })
    host.state.detail = detail({
      lastSeq: 2,
      history: [{ kind: 'user', text: content }],
    })
    await act(async () => {
      held.release({ status: 504, body: { code: 'upstream_no_answer' } })
      expect(await sent).toBe(true)
    })
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
    expect(composer(open).sendNow.sending).toBe(false)
    expect(open.hook.result.current.conversation.transcript?.steered).toEqual(
      []
    )
  })

  it('honors a withdrawal while recovering the receipt from a snapshot', async () => {
    const host = hostApi()
    const held = heldAnswers()
    const open = await opened(openSession(host))
    turnRuns()
    host.state.routes[`POST ${direction}`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = held.answer
    const text = 'Check the docs'
    let sent: Promise<boolean>
    await act(async () => {
      sent = composer(open).send(text, undefined, { now: true })
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    frames({ seq: 2, type: 'user_note_withdrawn', noteId: 'one' })
    await act(async () => {
      held.release({ body: detail({ steered: [{ noteId: 'one', text }] }) })
      expect(await sent).toBe(true)
    })
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
    expect(composer(open).sendNow.sending).toBe(false)
    expect(open.hook.result.current.conversation.transcript?.steered).toEqual(
      []
    )
  })

  it.each(['feed', 'snapshot'])(
    'reconciles a withdrawn duplicate from the %s before counting a later read',
    async via => {
      const host = hostApi()
      const text = 'Check the docs'
      host.state.detail = detail({
        status: 'running',
        turnId: 't0',
        lastSeq: 1,
        history: [{ kind: 'user', text: 'Starting prompt' }],
        steered: [
          { text, noteId: 'one' },
          { text, noteId: 'two' },
        ],
      })
      const open = await opened(openSession(host))
      await act(() => composer(open).sendNow.send())
      if (via === 'feed') {
        frames({ seq: 2, type: 'user_note_withdrawn', noteId: 'one' })
      }
      host.state.detail = {
        ...host.state.detail,
        lastSeq: 4,
        steered: [],
        ...(via === 'snapshot' && { withdrawnNoteIds: ['one'] }),
      }
      const transcript = () => open.hook.result.current.conversation.transcript
      frames({ seq: 3, type: 'replay_truncated' })
      await waitFor(() => expect(transcript()?.cursor).toBe(4))
      expect(transcript()?.steered).toHaveLength(1)
      expect(composer(open).sendNow.sending).toBe(true)
      host.state.detail = {
        ...host.state.detail,
        lastSeq: 7,
        history: [{ kind: 'user', text }],
      }
      frames({ seq: 6, type: 'replay_truncated' })
      await waitFor(() => expect(transcript()?.cursor).toBe(7))
      expect(transcript()?.steered).toEqual([])
      expect(composer(open).sendNow.sending).toBe(false)
    }
  )

  it('settles only the direction another window withdrew, even when the text repeats', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    turnRuns()
    const steer = async (id: string) => {
      host.state.routes[`POST ${direction}`] = { body: { delivered: true, id } }
      expect(await send(open, 'also the docs')).toBe(true)
    }
    await steer('first')
    await act(() => composer(open).sendNow.send())
    await steer('later')
    const withdrawn = { type: 'user_note_withdrawn', noteId: 'first' }
    frames({ ...withdrawn, seq: 2, id: 'task-1' })
    expect(composer(open).sendNow.sending).toBe(true)
    frames({ ...withdrawn, seq: 3 })
    expect(composer(open).sendNow).toMatchObject({
      sending: false,
      available: true,
    })
    expect(
      open.hook.result.current.conversation.transcript?.steered
    ).toHaveLength(1)
    await act(() => composer(open).sendNow.send())
    expect(host.posts(`${direction}/now`)).toHaveLength(2)
  })

  it('skips Send now if another window withdrew the direction before its receipt arrived', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${direction}`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    await act(async () => {
      void composer(open).send('Check the docs', undefined, { now: true })
    })
    frames({ seq: 2, type: 'user_note_withdrawn', noteId: 'one' })
    await act(async () =>
      held.release({ body: { delivered: true, id: 'one' } })
    )
    expect(composer(open).sendNow).toMatchObject({
      sending: false,
      available: false,
    })
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
  })

  it('waits for every original direction, but not a later one, after acceptance', async () => {
    const host = hostApi()
    const held = heldAnswers()
    const now = `${direction}/now`
    host.state.routes[`POST ${now}`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    const steer = async (id: string) => {
      host.state.routes[`POST ${direction}`] = { body: { delivered: true, id } }
      expect(await send(open, id)).toBe(true)
    }
    await steer('one')
    await steer('two')
    const ids = new Set(
      open.hook.result.current.conversation.transcript?.steered.map(m => m.id)
    )
    const { sendNow } = composer(open)
    act(() => {
      void sendNow.send()
      void sendNow.send()
    })
    expect(composer(open).sendNow.sending).toBe(true)
    await waitFor(() => expect(held.held).toHaveLength(1))
    await steer('later')
    expect(composer(open).sendNow.pendingIds).toEqual(ids)
    await act(async () => held.release({ body: {} }))
    expect(composer(open).sendNow.pendingIds).toEqual(ids)
    frames({ seq: 2, type: 'user_note', noteId: 'one', content: 'one' })
    expect(composer(open).sendNow.sending).toBe(true)
    await act(() => composer(open).sendNow.send())
    expect(host.posts(now)).toHaveLength(1)
    frames({ seq: 3, type: 'user_note', noteId: 'two', content: 'two' })
    expect(composer(open).sendNow).toMatchObject({
      available: true,
      sending: false,
    })
    host.state.routes[`POST ${now}`] = { body: {} }
    await act(() => composer(open).sendNow.send())
    expect(host.posts(now)).toHaveLength(2)
  })

  it.each([false, true])(
    'releases an interrupted batch without losing unread directions (accepted: %s)',
    async accepted => {
      const host = hostApi()
      const held = heldAnswers()
      const now = `${direction}/now`
      host.state.routes[`POST ${direction}`] = {
        body: { delivered: true, id: 'note-1' },
      }
      host.state.routes[`POST ${now}`] = held.answer
      const open = await opened(openSession(host))
      turnRuns()
      expect(await send(open, 'Read the docs')).toBe(true)
      await act(async () => {
        void composer(open).sendNow.send()
      })
      if (accepted) {
        await act(async () => held.release({ body: {} }))
      }
      expect(composer(open).sendNow.sending).toBe(true)
      frames({
        seq: 2,
        type: 'error',
        content: 'stream error: context canceled',
      })
      expect(composer(open).sendNow.sending).toBe(false)
      frames({ seq: 3, type: 'turn_start', turnId: 't1' })
      expect(composer(open).sendNow.available).toBe(true)
      host.state.routes[`POST ${now}`] = { body: {} }
      await act(() => composer(open).sendNow.send())
      expect(host.posts(now)).toHaveLength(2)
      if (!accepted) {
        await act(async () =>
          held.release({ status: 403, body: { code: 'forbidden' } })
        )
        expect(notice(open)).not.toBe('refused: forbidden')
      }
      expect(composer(open).sendNow.sending).toBe(true)
      frames({
        seq: 4,
        type: 'user_note',
        noteId: 'note-1',
        content: 'Read the docs',
      })
      expect(composer(open).sendNow.sending).toBe(false)
    }
  )

  it('keeps the shortcut and its guard when reopening before a follow-up leaves the outbox', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${messages}`] = held.answer
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const first = await opened(openSession(host))
    await act(async () => {
      void composer(first).send('Start')
    })
    await act(async () => {
      void composer(first).send('Check the docs', undefined, { now: true })
    })
    expect(composer(first).sendNow.sending).toBe(true)
    first.hook.unmount()
    const open = await opened(openSession(host))
    expect(composer(open).sendNow.sending).toBe(true)
    await act(() => composer(open).sendNow.send())
    await act(async () => held.release({ body: { turnId: 't1' } }))
    expect(host.posts(`${direction}/now`)).toHaveLength(1)
    expect(composer(open).sendNow.sending).toBe(true)
    frames({
      seq: 1,
      type: 'user_note',
      noteId: 'note-1',
      content: 'Check the docs',
    })
    expect(composer(open).sendNow.sending).toBe(false)
  })

  it('guards the shortcut and the queue while typed text is still being delivered', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${direction}`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    const { send, sendNow } = composer(open)
    const typed = () => send('stop and look', undefined, { now: true })
    await act(async () => {
      void typed()
      expect(await typed()).toBe(false)
      await sendNow.send()
    })
    expect(composer(open).sendNow.sending).toBe(true)
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
    await act(async () =>
      held.release({ body: { delivered: true, id: 'note-1' } })
    )
    expect(host.posts(direction)).toHaveLength(1)
    expect(host.posts(`${direction}/now`)).toHaveLength(1)
    expect(composer(open).sendNow.sending).toBe(true)
  })

  it('does not wait for a later ordinary send or include it in the shortcut’s batch', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${direction}`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    act(() => {
      void composer(open).send('first', undefined, { now: true })
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    await act(async () => {
      void composer(open).send('later')
    })
    const first = open.hook.result.current.conversation.transcript?.steered[0]
    expect(composer(open).sendNow.pendingIds).toEqual(new Set([first?.id]))
    await act(async () =>
      held.release({ body: { delivered: true, id: 'one' } })
    )
    expect(
      host.calls.map(c => c.path).filter(p => p.includes('direction'))
    ).toEqual([direction, `${direction}/now`, direction])
    await act(async () =>
      held.release({ body: { delivered: true, id: 'two' } })
    )
    frames({ seq: 2, type: 'user_note', noteId: 'one', content: 'first' })
    expect(composer(open).sendNow).toMatchObject({
      available: true,
      sending: false,
    })
  })

  it('sends what is typed, then has the turn read it now', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await opened(openSession(host))
    turnRuns()
    await act(() =>
      composer(open).send('stop and look', undefined, { now: true })
    )
    await waitFor(() => expect(host.posts(`${direction}/now`)).toHaveLength(1))
    expect(
      host.calls.map(c => c.path).filter(p => p.includes('direction'))
    ).toEqual([direction, `${direction}/now`])
  })

  it('asks for nothing now when what is typed starts a turn of its own', async () => {
    const host = hostApi()
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    const open = await opened(openSession(host))
    await act(() => composer(open).send('hello', undefined, { now: true }))
    expect(host.posts(messages)).toHaveLength(1)
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
  })

  it.each([false, true])(
    'asks for the steered message now only once the machine has it (reopened: %s)',
    async reopened => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.routes[`POST ${direction}`] = held.answer
      let open = await opened(openSession(host))
      turnRuns()
      let sent: Promise<boolean> = Promise.resolve(false)
      act(() => {
        sent = composer(open).send('also the docs')
      })
      await waitFor(() => expect(composer(open).sendNow.available).toBe(true))
      if (reopened) {
        open.hook.unmount()
        host.state.detail = detail({ status: 'running', turnId: 't0' })
        open = await opened(openSession(host))
        expect(composer(open).sendNow.available).toBe(true)
      }
      let now: Promise<void> = Promise.resolve()
      act(() => {
        now = composer(open).sendNow.send()
      })
      await waitFor(() => expect(held.held).toHaveLength(1))
      expect(host.posts(`${direction}/now`)).toHaveLength(0)

      await act(async () =>
        held.release({ body: { delivered: true, id: 'note-1' } })
      )
      await act(() => now)
      expect(await sent).toBe(true)
      expect(host.posts(`${direction}/now`)).toHaveLength(1)
    }
  )

  it('ignores a late refusal when the turn already read the batch', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[`POST ${direction}/now`] = held.answer
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(true)
    await act(async () => {
      void composer(open).sendNow.send()
    })
    expect(held.held).toHaveLength(1)
    frames({
      seq: 2,
      type: 'user_note',
      noteId: 'note-1',
      content: 'also the docs',
    })
    expect(composer(open).sendNow.sending).toBe(false)
    await act(async () =>
      held.release({ status: 403, body: { code: 'forbidden' } })
    )
    expect(notice(open)).toBeUndefined()
  })

  it('leaves an unrelated delivery warning visible when asking for an earlier message now', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(true)
    host.state.routes[`POST ${direction}`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    expect(await send(open, 'and the examples')).toBe(false)
    expect(notice(open)).toBe(en.detail.steerUncertain)
    await act(() => composer(open).sendNow.send())
    expect(host.posts(`${direction}/now`)).toHaveLength(1)
    expect(notice(open)).toBe(en.detail.steerUncertain)
  })

  it('says why the machine refused to send now', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[`POST ${direction}/now`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(true)
    await act(() => composer(open).sendNow.send())
    expect(notice(open)).toBe('refused: forbidden')
    expect(composer(open).sendNow.sending).toBe(false)
    vi.spyOn(host.api, 'sendDirectionNow').mockRejectedValueOnce(
      new Error('offline')
    )
    await act(() => composer(open).sendNow.send())
    expect(composer(open).sendNow.sending).toBe(false)
    host.state.routes[`POST ${direction}/now`] = { body: {} }
    await act(() => composer(open).sendNow.send())
    expect(composer(open).sendNow.sending).toBe(true)
    expect(notice(open)).toBeUndefined()
    expect(host.posts(direction)).toHaveLength(1)
  })

  it('keeps a recalled follow-up’s image and never sends it now', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${messages}`] = held.answer
    host.state.routes[`POST ${direction}`] = { body: { delivered: true } }
    host.state.routes['POST /api/code/machines/m1/sessions/s1/images'] = {
      body: { path: '/cache/s1/image-1.png' },
    }
    const open = await opened(openSession(host))
    let first: Promise<boolean>
    await act(async () => {
      first = composer(open).send('one')
    })
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )
    let second: Promise<boolean>
    await act(async () => {
      second = composer(open).send('compare', undefined, { now: true })
    })
    await act(async () => {
      expect(await composer(open).recall.take()).toMatchObject([
        { text: 'compare' },
      ])
    })
    await act(async () => {
      held.release({ body: { turnId: 't1' } })
      await Promise.all([first, second])
    })
    expect(host.posts(`${direction}/now`)).toHaveLength(0)
    expect(host.posts(direction)).toHaveLength(0)
    expect(await send(open, 'compare again')).toBe(true)
    expect(host.posts(direction)[0]?.body).toMatchObject({
      text: 'compare again [Image #1]',
      images: [{ path: '/cache/s1/image-1.png' }],
    })
  })

  it('takes back what waits into the composer, its images as chips again, as ↑ does', async () => {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes['POST /api/code/machines/m1/sessions/s1/images'] = {
      body: { path: '/cache/s1/image-1.png' },
    }
    host.state.routes[`POST ${direction}/withdraw`] = {
      body: { withdrawn: ['note-1'] },
    }
    const open = await opened(openSession(host))
    turnRuns()
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )
    expect(await send(open, 'compare these')).toBe(true)
    expect(composer(open).recall.available).toBe(true)

    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(open).recall.take()
    })
    expect(taken).toEqual([{ text: 'compare these', pastes: undefined }])
    expect(host.posts(`${direction}/withdraw`)[0]?.body).toEqual({
      ids: ['note-1'],
    })
    expect(open.hook.result.current.images.images).toMatchObject([
      { placeholder: '[Image #1]', saved: true },
    ])
    expect(open.hook.result.current.conversation.queued).toEqual([])
    expect(composer(open).recall.available).toBe(false)
  })

  it("holds a failed message's images until the composer says it took the message", async () => {
    const host = hostApi()
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    host.state.routes['POST /api/code/machines/m1/sessions/s1/images'] = {
      body: { path: '/cache/s1/image-1.png' },
    }
    const open = await opened(openSession(host))
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )
    expect(await send(open, 'compare these')).toBe(true)
    frames(
      {
        seq: 1,
        type: 'user_message',
        content: 'compare these [Image #1]',
        turnId: 't1',
      },
      { seq: 2, type: 'error', content: 'the allocation ran out', turnId: 't1' }
    )
    await waitFor(() => expect(composer(open).handedBackShown).toBe(true))

    let taken: { text: string; shown?: boolean | undefined }[] = []
    await act(async () => {
      taken = await composer(open).recall.take()
    })
    expect(taken).toMatchObject([{ text: 'compare these', shown: true }])
    // Typed into meanwhile, the box can still let the message go.
    expect(open.hook.result.current.images.images).toEqual([])

    act(() => composer(open).recall.placed([]))
    expect(open.hook.result.current.images.images).toEqual([])
    act(() => composer(open).recall.placed(taken))
    expect(open.hook.result.current.images.images).toMatchObject([
      { placeholder: '[Image #1]', saved: true },
    ])
  })

  it('takes back a /plan sent mid-turn as it was typed, so it runs as its own turn again', async () => {
    const host = hostApi()
    host.state.routes['POST /api/code/machines/m1/sessions/s1/plan'] = {
      body: { action: 'turn' },
    }
    host.state.routes[`POST ${messages}`] = {
      body: { turnId: 't2', queued: true },
    }
    host.state.routes['DELETE /api/code/machines/m1/sessions/s1/queued/t2'] = {
      status: 204,
    }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, '/plan add a cache')).toBe(true)
    expect(host.posts(messages)[0]?.body).toMatchObject({ text: 'add a cache' })

    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(open).recall.take()
    })
    expect(taken).toEqual([{ text: '/plan add a cache', pastes: undefined }])
  })

  it('runs a ! command on the machine, locking the composer until it ends, and draws it in the reply the machine names', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${shell}`] = held.answer
    const open = await opened(openSession(host))
    let sent: Promise<boolean> = Promise.resolve(false)
    act(() => {
      sent = composer(open).send('!ls')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(composer(open).shellRun).toBe('ls')
    expect(composer(open).composer).toMatchObject({
      locked: true,
      placeholder: en.detail.composerShellRunning,
      hint: 'Running ! ls on the machine…',
    })

    await act(async () => {
      held.release({ body: { output: 'a.txt', replyId: 'msg_r' } })
      await sent
    })
    expect(await sent).toBe(true)
    expect(host.posts(shell)[0]?.body).toEqual({ command: 'ls' })
    expect(host.posts(messages)).toHaveLength(0)
    expect(composer(open).composer.locked).toBe(false)
    expect(open.hook.result.current.conversation.messages.at(-1)).toMatchObject(
      { id: 'a:msg_r', parts: [{ kind: 'notice', text: '! ls' }] }
    )
  })

  it('says why the model did not react to a ! command', async () => {
    const host = hostApi()
    host.state.routes[`POST ${shell}`] = {
      body: { output: 'a.txt', stop: 'policy' },
    }
    const open = await opened(openSession(host))
    expect(await send(open, '!ls')).toBe(true)
    expect(notice(open)).toBe('A hook stopped the agent from reacting: policy')
  })

  it('hands back a ! command while a turn runs, without asking the machine', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, '!ls')).toBe(false)
    expect(host.posts(shell)).toHaveLength(0)
    expect(notice(open)).toBe(en.detail.shellWhileRunning)
  })

  describe('a /compact while it runs', () => {
    const typed = '/compact keep the API'
    const echoes = (view: { conversation: { messages: ChatMessage[] } }) =>
      view.conversation.messages.filter(m => m.content === typed)
    /** The feed saying the machine began the nth /compact sent. */
    const begins = (
      host: ReturnType<typeof hostApi>,
      nth: number,
      seq: number
    ) => {
      const body = host.posts(compact)[nth]?.body as { client?: string }
      expect(body.client).toBeTruthy()
      frames({
        seq,
        type: 'command_started',
        name: 'compact',
        client: body.client,
      })
    }

    async function compacting(host: ReturnType<typeof hostApi>) {
      const held = heldAnswers()
      host.state.routes[`POST ${compact}`] = held.answer
      let sending = false
      const counts: number[] = []
      const open = await opened(
        openSession(host, {
          onRender: view => {
            if (sending) {
              counts.push(echoes(view).length)
            }
          },
        })
      )
      let sent: Promise<boolean> = Promise.resolve(false)
      act(() => {
        sending = true
        sent = composer(open).send(typed)
      })
      await waitFor(() => expect(held.held).toHaveLength(1))
      return { open, held, counts, sent: () => sent }
    }

    it('shows it as typed and names it in the activity line, leaving the composer open', async () => {
      const host = hostApi()
      const { open } = await compacting(host)
      expect(echoes(open.hook.result.current)).toMatchObject([
        { role: 'user', content: typed },
      ])
      expect(composer(open).runningCommands).toMatchObject([
        { word: en.detail.compacting },
      ])
      expect(composer(open).composer.locked).toBe(false)
      expect(composer(open).turn.running).toBe(false)
      begins(host, 0, 1)
      expect(echoes(open.hook.result.current)).toHaveLength(1)
      expect(composer(open).runningCommands).toHaveLength(1)
    })

    it('gives way to the compaction the machine filed, without a render that loses it', async () => {
      const host = hostApi()
      const { open, held, counts, sent } = await compacting(host)
      host.state.detail = detail({
        history: [{ kind: 'compaction', toolName: typed, text: '# Summary' }],
        lastSeq: 1,
      })
      await act(async () => {
        held.release({ body: { output: '# Summary', compacted: true } })
        await sent()
      })
      await waitFor(() =>
        expect(echoes(open.hook.result.current)).toMatchObject([
          { commandAnswer: { text: en.detail.compacted, detail: '# Summary' } },
        ])
      )
      expect(composer(open).runningCommands).toEqual([])
      expect(new Set(counts.slice(counts.indexOf(1)))).toEqual(new Set([1]))
    })

    it.each([
      [
        'announces the compaction',
        { seq: 1, type: 'history_changed', content: 'compact' },
      ],
      ["cuts the feed's replay short", { seq: 1, type: 'replay_truncated' }],
    ])(
      'shows it once when the machine %s before answering',
      async (_, frame) => {
        const host = hostApi()
        const { open, held, counts, sent } = await compacting(host)
        const reads = () =>
          host.calls.filter(c => c.path === '/api/code/machines/m1/sessions/s1')
            .length
        const before = reads()
        host.state.detail = detail({
          history: [{ kind: 'compaction', toolName: typed, text: '# Summary' }],
          lastSeq: 1,
        })
        frames(frame)
        await act(() => new Promise(resolve => setTimeout(resolve)))
        expect(reads()).toBe(before)
        await act(async () => {
          held.release({ body: { output: '# Summary', compacted: true } })
          await sent()
        })
        await waitFor(() =>
          expect(echoes(open.hook.result.current)).toMatchObject([
            {
              commandAnswer: { text: en.detail.compacted, detail: '# Summary' },
            },
          ])
        )
        expect(Math.max(...counts)).toBe(1)
      }
    )

    it('keeps naming the first while a second sent meanwhile is refused', async () => {
      const { open, held, sent } = await compacting(hostApi())
      const [first] = composer(open).runningCommands
      let again: Promise<boolean> = Promise.resolve(false)
      act(() => {
        again = composer(open).send(typed)
      })
      await waitFor(() => expect(held.held).toHaveLength(2))
      // The machine waits for the first before it refuses the second.
      expect(echoes(open.hook.result.current)).toHaveLength(1)
      expect(composer(open).runningCommands).toEqual([first])
      await act(async () => {
        held.held[1]?.({ status: 409, body: { code: 'conflict' } })
        await again
      })
      expect(notice(open)).toBe('refused: conflict')
      expect(composer(open).runningCommands).toHaveLength(1)
      expect(composer(open).runningCommands[0]).toBe(first)
      expect(echoes(open.hook.result.current)).toHaveLength(1)
      await act(async () => {
        held.release({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await sent()
      })
      expect(composer(open).runningCommands).toEqual([])
    })

    it('queues what is sent meanwhile, each for a turn of its own, as the terminal does', async () => {
      const host = hostApi()
      let turns = 0
      host.state.routes[`POST ${messages}`] = () => ({
        body: { queued: true, turnId: `t${++turns}` },
      })
      host.state.routes[`POST ${direction}`] = {
        body: { delivered: true, id: 'note-1' },
      }
      const { open, held, sent } = await compacting(host)
      await send(open, 'one')
      await send(open, 'two')
      const queued = () =>
        open.hook.result.current.conversation.queued.map(m => m.content)
      expect(host.posts(direction)).toEqual([])
      expect(queued()).toEqual(['one', 'two'])
      expect(composer(open).turn.running).toBe(false)
      expect(composer(open).runningCommands).toMatchObject([
        { word: en.detail.compacting },
      ])
      expect(composer(open).recall.available).toBe(true)
      await act(async () => {
        held.release({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await sent()
      })
      frames(
        { seq: 1, type: 'turn_start', turnId: 't1' },
        { seq: 2, type: 'user_message', content: 'one', turnId: 't1' }
      )
      expect(queued()).toEqual(['two'])
      expect(
        open.hook.result.current.conversation.messages.at(-1)?.content
      ).toBe('one')
      expect(composer(open).turn.running).toBe(true)
    })

    it('queues behind it until it answers, though a queued turn starts as it ends', async () => {
      const host = hostApi()
      let turns = 0
      host.state.routes[`POST ${messages}`] = () => ({
        body: { queued: true, turnId: `t${++turns}` },
      })
      const { open, held, sent } = await compacting(host)
      await send(open, 'one')
      frames(
        { seq: 1, type: 'turn_start', turnId: 't1' },
        { seq: 2, type: 'user_message', content: 'one', turnId: 't1' }
      )
      await send(open, 'two')
      expect(host.posts(direction)).toEqual([])
      expect(
        open.hook.result.current.conversation.queued.map(m => m.content)
      ).toEqual(['two'])
      await act(async () => {
        held.release({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await sent()
      })
    })

    it('goes when nothing was compacted, leaving the reason under the command', async () => {
      const { open, held, sent } = await compacting(hostApi())
      await act(async () => {
        held.release({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await sent()
      })
      expect(echoes(open.hook.result.current)).toEqual([])
      expect(composer(open).runningCommands).toEqual([])
      expect(composer(open).outputs).toMatchObject([
        { command: typed, text: 'Not enough messages to compact.' },
      ])
    })

    it('shows a second sent meanwhile once the machine begins it after the first', async () => {
      const host = hostApi()
      const { open, held, sent } = await compacting(host)
      let again: Promise<boolean> = Promise.resolve(false)
      act(() => {
        again = composer(open).send(typed)
      })
      await waitFor(() => expect(held.held).toHaveLength(2))
      await act(async () => {
        held.held[0]?.({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await sent()
      })
      expect(echoes(open.hook.result.current)).toEqual([])
      expect(composer(open).runningCommands).toEqual([])

      begins(host, 1, 1)
      expect(echoes(open.hook.result.current)).toHaveLength(1)
      expect(composer(open).runningCommands).toMatchObject([
        { word: en.detail.compacting },
      ])
      await act(async () => {
        held.held[1]?.({
          body: { output: 'Not enough messages to compact.', compacted: false },
        })
        await again
      })
      expect(echoes(open.hook.result.current)).toEqual([])
      expect(composer(open).runningCommands).toEqual([])
    })

    describe('sent while a turn runs', () => {
      async function behindATurn(host: ReturnType<typeof hostApi>) {
        const held = heldAnswers()
        host.state.routes[`POST ${compact}`] = held.answer
        const open = await opened(openSession(host))
        turnRuns()
        let sent: Promise<boolean> = Promise.resolve(false)
        act(() => {
          sent = composer(open).send(typed)
        })
        await waitFor(() => expect(held.held).toHaveLength(1))
        expect(echoes(open.hook.result.current)).toEqual([])
        expect(composer(open).runningCommands).toEqual([])
        return { open, held, sent: () => sent }
      }

      it('keeps Send now available while a shortcut command waits for its own turn', async () => {
        const host = hostApi()
        const held = heldAnswers()
        host.state.routes[`POST ${compact}`] = held.answer
        host.state.routes[`POST ${direction}`] = {
          body: { delivered: true, id: 'note-1' },
        }
        const open = await opened(openSession(host))
        turnRuns()
        expect(await send(open, 'also the docs')).toBe(true)
        await act(async () => {
          void composer(open).send(typed, undefined, { now: true })
        })
        await waitFor(() => expect(held.held).toHaveLength(1))
        expect(composer(open).sendNow.sending).toBe(false)
        await act(() => composer(open).sendNow.send())
        expect(host.posts(`${direction}/now`)).toHaveLength(1)
        await act(async () => held.release({ body: { compacted: false } }))
        expect(composer(open).sendNow.sending).toBe(true)
      })

      it('shows nothing when the machine refuses it', async () => {
        const { open, held, sent } = await behindATurn(hostApi())
        await act(async () => {
          held.release({ status: 409, body: { code: 'conflict' } })
          await sent()
        })
        expect(echoes(open.hook.result.current)).toEqual([])
        expect(notice(open)).toBe('refused: conflict')
      })

      it('shows it once the turn ends and the machine begins it', async () => {
        const host = hostApi()
        host.state.routes[`POST ${messages}`] = {
          body: { queued: true, turnId: 't1' },
        }
        const { open, held, sent } = await behindATurn(host)
        frames({ seq: 2, type: 'done', turnId: 't0' })
        begins(host, 0, 3)
        expect(echoes(open.hook.result.current)).toHaveLength(1)
        expect(composer(open).runningCommands).toMatchObject([
          { word: en.detail.compacting },
        ])
        await send(open, 'next')
        expect(
          open.hook.result.current.conversation.queued.map(m => m.content)
        ).toEqual(['next'])
        await act(async () => {
          held.release({
            body: {
              output: 'Not enough messages to compact.',
              compacted: false,
            },
          })
          await sent()
        })
        expect(composer(open).runningCommands).toEqual([])
      })
    })

    it('goes when the machine refuses it, saying why', async () => {
      const { open, held, sent } = await compacting(hostApi())
      await act(async () => {
        held.release({ status: 409, body: { code: 'conflict' } })
        await sent()
      })
      expect(echoes(open.hook.result.current)).toEqual([])
      expect(composer(open).runningCommands).toEqual([])
      expect(notice(open)).toBe('refused: conflict')
    })
  })

  it('shows what a command printed until the conversation moves on', async () => {
    const host = hostApi()
    host.state.routes[`POST ${commands}`] = { body: { output: 'Model: gpt' } }
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    const open = await opened(openSession(host))
    expect(await send(open, ' /status ')).toBe(true)
    expect(composer(open).outputs).toMatchObject([
      { command: '/status', text: 'Model: gpt' },
    ])
    expect(host.posts(messages)).toHaveLength(0)

    expect(await send(open, 'thanks')).toBe(true)
    expect(composer(open).outputs).toEqual([])
  })

  it('leaves a command the host acts on to it, sending nothing', async () => {
    const host = hostApi()
    const opens: string[] = []
    const open = await opened(
      openSession(host, {
        handleLocally: typed => {
          if (typed === '/model') {
            opens.push(typed)
            return true
          }
          return false
        },
      })
    )
    const before = host.calls.length
    expect(await send(open, '/model')).toBe(true)
    expect(opens).toEqual(['/model'])
    expect(host.calls).toHaveLength(before)
  })

  it('leaves the composer open after a ! command the host takes', async () => {
    const host = hostApi()
    const open = await opened(
      openSession(host, { handleLocally: typed => typed.startsWith('!') })
    )
    expect(await send(open, '!ls')).toBe(true)
    expect(host.posts(shell)).toHaveLength(0)
    expect(composer(open).shellRun).toBeNull()
    expect(composer(open).composer.locked).toBe(false)
  })

  it('shows the session a /clear started', async () => {
    const host = hostApi()
    host.state.routes['POST /api/code/machines/m1/sessions/s1/clear'] = {
      body: { id: 's2' },
    }
    const open = await opened(openSession(host))
    expect(await send(open, '/clear')).toBe(true)
    expect(open.onCleared).toHaveBeenCalledWith('s2')
    expect(open.notify).not.toHaveBeenCalled()
  })

  it('leaves the reader where they went once they have left before a /clear finished', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes['POST /api/code/machines/m1/sessions/s1/clear'] =
      held.answer
    const open = await opened(openSession(host))
    let sent: Promise<boolean> = Promise.resolve(false)
    act(() => {
      sent = composer(open).send('/clear')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    open.leave()
    await act(async () => held.release({ body: { id: 's2' } }))
    expect(await sent).toBe(true)
    expect(open.onCleared).not.toHaveBeenCalled()
  })

  it('hands back a command when the palette cannot load', async () => {
    const host = hostApi()
    host.state.routes['GET /api/code/machines/m1/sessions/s1/palette'] = () => {
      throw new TypeError('Failed to fetch')
    }
    const open = await opened(openSession(host))
    expect(await send(open, '/review this')).toBe(false)
    expect(notice(open)).toBe('refused: TypeError: Failed to fetch')
    expect(host.posts(messages)).toHaveLength(0)
  })

  it("reads the palette again when the session's skills change", async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    const reads = () =>
      host.calls.filter(
        c =>
          c.method === 'GET' &&
          c.path === '/api/code/machines/m1/sessions/s1/palette'
      )
    await send(open, '/status')
    expect(reads()).toHaveLength(1)

    frames({ seq: 1, type: 'skills_changed' })
    await waitFor(() => expect(reads()).toHaveLength(2))
  })

  it('reads the palette again when an MCP server connects or changes, for its prompts', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    const reads = () =>
      host.calls.filter(
        c =>
          c.method === 'GET' &&
          c.path === '/api/code/machines/m1/sessions/s1/palette'
      )
    await send(open, '/status')
    expect(reads()).toHaveLength(1)

    frames({
      seq: 1,
      type: 'mcp_status',
      mcp: { server: 'github', prompts: 2 },
    })
    await waitFor(() => expect(reads()).toHaveLength(2))
  })
})

describe('usePwCodeComposer /archive', () => {
  it('archives an idle session and leaves it, saying so', async () => {
    const host = hostApi()
    host.state.routes[`POST ${archive}`] = { body: {} }
    const open = await opened(openSession(host))
    expect(await send(open, '/archive')).toBe(true)
    expect(open.notify).toHaveBeenCalledWith(
      'Archived “Fix the tests”. Restore it from the Archived group to use it again.'
    )
    expect(open.onArchived).toHaveBeenCalled()
  })

  it('says it archived but leaves the reader where they went once they have left before it finished', async () => {
    const host = hostApi()
    const held = heldAnswers()
    host.state.routes[`POST ${archive}`] = held.answer
    const open = await opened(openSession(host))
    let sent: Promise<boolean> = Promise.resolve(false)
    act(() => {
      sent = composer(open).send('/archive')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    open.leave()
    await act(async () => held.release({ body: {} }))
    expect(await sent).toBe(true)
    expect(open.notify).toHaveBeenCalledWith(
      'Archived “Fix the tests”. Restore it from the Archived group to use it again.'
    )
    expect(open.onArchived).not.toHaveBeenCalled()
  })

  it('waits for the running turn on a machine that can', async () => {
    const host = hostApi()
    host.state.machine = machine({ archiveAfterTurn: true })
    host.state.routes[`POST ${archive}`] = { body: { deferred: true } }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, '/archive')).toBe(true)
    expect(host.posts(archive)[0]?.body).toEqual({ afterTurn: true })
    expect(open.onArchived).not.toHaveBeenCalled()
  })

  it('asks for the turn to end first on a machine that would stop it', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, '/archive')).toBe(false)
    expect(host.posts(archive)).toHaveLength(0)
    expect(notice(open)).toBe(en.detail.archiveWhileRunning)
  })
})

describe('usePwCodeComposer sending what no answer comes for', () => {
  const noAnswer = { status: 504, body: { code: 'upstream_no_answer' } }
  const upload = '/api/code/machines/m1/sessions/s1/images'
  const path = '/cache/s1/image-1.png'

  /** The session with `text` sent and its answer lost. */
  async function unanswered({
    host = hostApi(),
    turn = false,
    text = 'merged',
  } = {}) {
    host.state.routes[`POST ${turn ? direction : messages}`] ??= noAnswer
    const open = await opened(openSession(host, { showsUnsent: true }))
    if (turn) {
      turnRuns()
    }
    const accepted = await send(open, text)
    const conversation = () => open.hook.result.current.conversation
    const drawn = () => conversation().all.map(m => m.content)
    const id = () => conversation().all.at(-1)?.id ?? ''
    return { host, open, accepted, conversation, drawn, id }
  }

  it('keeps it where it was sent, never in the composer too, and settles it when it lands late', async () => {
    const { open, accepted, drawn, id } = await unanswered()
    expect(accepted).toBe(true)
    expect(drawn()).toEqual(['merged'])
    expect(composer(open).unsent.get(id())).toEqual({
      state: 'failed',
      text: 'refused: upstream_no_answer',
    })
    expect(notice(open)).toBeUndefined()
    expect(composer(open).turn.running).toBe(false)

    frames({ seq: 1, type: 'user_message', turnId: 't1', content: 'merged' })
    expect(drawn()).toEqual(['merged'])
    expect(composer(open).unsent.size).toBe(0)
    expect(composer(open).handedBack).toBe(0)
    expect(composer(open).turn.running).toBe(true)
  })

  it('gives it back when a stop ends the turn it landed as before the model read it', async () => {
    const { open, drawn } = await unanswered()
    frames(
      { seq: 1, type: 'user_message', turnId: 't1', content: 'merged' },
      { seq: 2, type: 'done', turnId: 't1', interrupted: true }
    )
    expect(composer(open).handedBack).toBe(1)
    expect(drawn()).not.toContain('merged')
  })

  it('sends what is typed after it, and leaves it to be retried', async () => {
    const { host, open, drawn, conversation } = await unanswered()
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't2' } }
    expect(await send(open, 'and the docs')).toBe(true)
    expect(host.posts(messages).map(p => p.body)).toMatchObject([
      { text: 'merged' },
      { text: 'and the docs' },
    ])
    expect(drawn()).toEqual(['and the docs', 'merged'])
    expect(conversation().queued.map(m => m.content)).toEqual(['merged'])
    expect(composer(open).unsent.size).toBe(1)
  })

  it.each([
    ['settles', 'landed', true],
    ['still shows', 'did not land', false],
  ])(
    '%s it once the session is opened again, when it %s',
    async (_does, _when, landed) => {
      const { host, open } = await unanswered()
      open.leave()
      if (landed) {
        host.state.detail = detail({
          history: [item('user', { text: 'merged' })],
          lastSeq: 4,
        })
      }
      const again = await opened(openSession(host, { showsUnsent: true }))
      await waitFor(() =>
        expect(composer(again).unsent.size).toBe(landed ? 0 : 1)
      )
      expect(
        again.hook.result.current.conversation.all.map(m => m.content)
      ).toEqual(['merged'])
    }
  )

  it('sends it again under the same name on a retry', async () => {
    const host = hostApi()
    host.state.machine = machine({ sendIds: true })
    let tries = 0
    host.state.routes[`POST ${messages}`] = () => {
      tries += 1
      return tries === 1
        ? noAnswer
        : tries === 2
          ? { status: 403, body: { code: 'forbidden' } }
          : { body: { turnId: 't1' } }
    }
    const { open, accepted, drawn, id } = await unanswered({ host })
    expect(accepted).toBe(true)
    expect(composer(open).unsent.size).toBe(1)
    act(() => composer(open).retryUnsent(id()))
    await waitFor(() => expect(host.posts(messages)).toHaveLength(3))
    await waitFor(() =>
      expect(open.hook.result.current.conversation.sending).toBe(false)
    )
    const names = host
      .posts(messages)
      .map(p => (p.body as { sendId?: string }).sendId)
    expect(names[0]).toBeTruthy()
    expect(new Set(names).size).toBe(1)
    expect(drawn()).toEqual(['merged'])
    expect(composer(open).unsent.size).toBe(0)
    expect(composer(open).turn.running).toBe(true)
  })

  it('does not send it again when a retry finds it in the session', async () => {
    const { host, open, drawn, id } = await unanswered()
    const held = id()
    host.state.detail = detail({
      history: [item('user', { text: 'merged' })],
      lastSeq: 4,
    })
    act(() => composer(open).retryUnsent(held))
    // The session's own copy takes its place.
    await waitFor(() => expect(id()).not.toBe(held))
    expect(drawn()).toEqual(['merged'])
    expect(composer(open).unsent.size).toBe(0)
    expect(host.posts(messages)).toHaveLength(1)
  })

  it('leaves it to be retried when the session cannot be read', async () => {
    const { host, open, drawn, id } = await unanswered()
    host.state.routes['GET /api/code/machines/m1/sessions/s1'] = {
      status: 502,
      body: { code: 'agents_unreachable' },
    }
    act(() => composer(open).retryUnsent(id()))
    expect(composer(open).unsent.size).toBe(0)
    await waitFor(() => expect(composer(open).unsent.size).toBe(1))
    expect(drawn()).toEqual(['merged'])
    expect(host.posts(messages)).toHaveLength(1)
  })

  it('gives it back, saying why, when a retry is refused', async () => {
    const { host, open, drawn, id } = await unanswered()
    host.state.routes[`POST ${messages}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    act(() => composer(open).retryUnsent(id()))
    await waitFor(() => expect(composer(open).handedBack).toBe(1))
    expect(notice(open)).toBe('refused: forbidden')
    expect(drawn()).toEqual([])
    expect(composer(open).unsent.size).toBe(0)
  })

  it('goes back to the composer when taken back', async () => {
    const { open, drawn } = await unanswered()
    expect(composer(open).recall.available).toBe(true)
    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(open).recall.take()
    })
    expect(taken).toMatchObject([{ text: 'merged' }])
    expect(drawn()).toEqual([])
    expect(composer(open).unsent.size).toBe(0)
    expect(composer(open).recall.available).toBe(false)
  })

  it('keeps a direction waiting on the turn until the model is handed it', async () => {
    const { host, open, accepted, conversation } = await unanswered({
      turn: true,
    })
    expect(accepted).toBe(true)
    expect(host.posts(messages)).toEqual([])
    const [queued] = conversation().queued
    expect(queued?.content).toBe('merged')
    expect(composer(open).unsent.get(queued?.id ?? '')?.text).toBe(
      en.detail.steerUncertain
    )
    expect(composer(open).sendNow.available).toBe(false)

    frames({ seq: 2, type: 'user_note', turnId: 't0', content: 'merged' })
    expect(composer(open).unsent.size).toBe(0)
    expect(conversation().all.map(m => m.content)).toEqual(['merged'])
  })

  it('keeps its image with it, and sends both on a retry', async () => {
    const host = hostApi()
    host.state.routes[`POST ${upload}`] = { body: { path } }
    host.state.routes[`POST ${messages}`] = noAnswer
    const open = await opened(openSession(host, { showsUnsent: true }))
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )
    expect(await send(open, 'compare these')).toBe(true)
    const [message] = open.hook.result.current.conversation.all
    expect(message?.attachments).toHaveLength(1)
    expect(open.hook.result.current.images.images).toEqual([])

    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    act(() => composer(open).retryUnsent(message?.id ?? ''))
    await waitFor(() => expect(host.posts(messages)).toHaveLength(2))
    expect(host.posts(messages)[1]?.body).toMatchObject({
      text: 'compare these [Image #1]',
      images: [{ path }],
    })
    await waitFor(() => expect(composer(open).turn.running).toBe(true))
  })
})

describe('usePwCodeComposer sending while an image goes up', () => {
  const upload = '/api/code/machines/m1/sessions/s1/images'
  const path = '/cache/s1/image-1.png'
  const refused = { status: 409, body: { code: 'agents_session_busy' } }

  /** The session with a message sent whose image is still going up. */
  async function sending(
    { showsUnsent = true, turn = false } = {},
    host = hostApi()
  ) {
    const uploads = heldAnswers()
    host.state.routes[`POST ${upload}`] = uploads.answer
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await opened(openSession(host, { showsUnsent }))
    if (turn) {
      turnRuns()
    }
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(1))
    let sent: Promise<boolean> = Promise.resolve(false)
    await act(async () => {
      sent = composer(open).send('compare these')
    })
    const release = (reply: Parameters<typeof uploads.release>[0]) =>
      act(async () => uploads.release(reply))
    const conversation = () => open.hook.result.current.conversation
    const images = () => open.hook.result.current.images
    return { host, open, uploads, release, sent, conversation, images }
  }

  const drawn = (m: ChatMessage | undefined) => ({
    id: m?.id,
    content: m?.content,
    images: m?.attachments?.length,
  })

  it('shows the message with its image at once, and keeps its place once sent', async () => {
    const { host, open, release, sent, conversation, images } = await sending()
    const [message] = conversation().messages
    expect(message?.content).toBe('compare these [Image #1]')
    expect(message?.attachments).toMatchObject([
      { id: '[Image #1]', contentType: 'image/png' },
    ])
    expect(images().images).toEqual([])
    expect(composer(open).composer.disabled).toBe(false)
    expect(composer(open).uploading?.word).toBe('Uploading the image')
    expect(composer(open).turn.running).toBe(true)
    expect(composer(open).working).toBe(false)
    expect(host.posts(messages)).toEqual([])

    await release({ body: { path } })
    expect(await sent).toBe(true)
    expect(host.posts(messages)[0]?.body).toMatchObject({
      text: 'compare these [Image #1]',
      images: [{ path }],
    })
    expect(conversation().messages.map(drawn)).toEqual([drawn(message)])
    expect(composer(open).uploading).toBeNull()
    expect(composer(open).working).toBe(true)
  })

  it('sends it again under the same name, with its image, when no answer came', async () => {
    const host = hostApi()
    host.state.machine = machine({ sendIds: true })
    const { release, sent, conversation } = await sending({}, host)
    let tries = 0
    host.state.routes[`POST ${messages}`] = () => {
      tries += 1
      return tries === 1
        ? { status: 504, body: { code: 'upstream_no_answer' } }
        : { body: { turnId: 't1' } }
    }
    await release({ body: { path } })
    await act(async () => {
      expect(await sent).toBe(true)
    })
    const bodies = host.posts(messages).map(p => p.body as { sendId?: string })
    expect(bodies).toHaveLength(2)
    expect(bodies[0]?.sendId).toBeTruthy()
    expect(bodies[1]).toEqual(bodies[0])
    expect(bodies[1]).toMatchObject({ images: [{ path }] })
    expect(host.posts(upload)).toHaveLength(1)
    expect(conversation().all.map(m => m.content)).toEqual([
      'compare these [Image #1]',
    ])
  })

  it('stops repeating it on a stop, and gives it back with its image', async () => {
    const host = hostApi()
    host.state.machine = machine({ sendIds: true })
    host.state.routes[`POST ${stop}`] = { body: {} }
    const { open, release, sent, images } = await sending({}, host)
    host.state.routes[`POST ${messages}`] = {
      status: 504,
      body: { code: 'upstream_no_answer' },
    }
    await release({ body: { path } })
    await waitFor(() => expect(host.posts(messages)).toHaveLength(1))
    await act(() => composer(open).turn.stop())
    expect(await sent).toBe(false)
    expect(host.posts(messages)).toHaveLength(1)
    expect(images().images).toMatchObject([
      { placeholder: '[Image #1]', saved: true },
    ])
  })

  it('sends what was typed meanwhile after it', async () => {
    const { host, open, release, sent, conversation } = await sending()
    let next: Promise<boolean> = Promise.resolve(false)
    await act(async () => {
      next = composer(open).send('and the docs')
    })
    expect(conversation().queued.map(m => m.content)).toEqual(['and the docs'])
    expect(host.posts(messages)).toEqual([])

    await release({ body: { path } })
    await act(async () => {
      expect(await Promise.all([sent, next])).toEqual([true, true])
    })
    expect(host.posts(messages)).toHaveLength(1)
    expect(host.posts(direction).map(p => p.body)).toMatchObject([
      { text: 'and the docs' },
    ])
  })

  it('keeps a second message with an image behind the first', async () => {
    const { open, uploads, release, conversation, images } = await sending()
    const [first] = conversation().messages
    act(() => images().add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(2))
    await act(async () => {
      void composer(open).send('and this one')
    })
    const next = () => conversation().queued.map(m => m.content)
    expect(conversation().messages.map(m => m.id)).toEqual([first?.id])
    expect(next()).toEqual(['and this one [Image #2]'])
    await release({ body: { path } })
    expect(conversation().messages.map(m => m.id)).toEqual([first?.id])
    expect(next()).toEqual(['and this one [Image #2]'])
  })

  it('waits under a running turn, saying what for, then steers it', async () => {
    const { host, open, release, sent, conversation } = await sending({
      turn: true,
    })
    const [queued] = conversation().queued
    expect(conversation().messages).toEqual([])
    expect([...composer(open).unsent]).toEqual([
      [queued?.id, { state: 'uploading', text: 'Uploading the image' }],
    ])
    expect(composer(open).uploading).toBeNull()

    await release({ body: { path } })
    expect(await sent).toBe(true)
    expect(host.posts(direction)[0]?.body).toMatchObject({ images: [{ path }] })
    expect(conversation().queued.map(drawn)).toEqual([drawn(queued)])
    expect(composer(open).unsent.size).toBe(0)
  })

  it('never sends the text without its image, and sends both once a retry saves it', async () => {
    const { host, open, uploads, release, sent, conversation } = await sending()
    const id = conversation().messages[0]?.id ?? ''
    await release(refused)
    expect(host.posts(messages)).toEqual([])
    expect(composer(open).unsent.get(id)).toEqual({
      state: 'failed',
      text: "The image didn't upload, so this message wasn't sent. refused: agents_session_busy",
    })
    expect(composer(open).turn.running).toBe(false)

    act(() => composer(open).retryUnsent(id))
    await waitFor(() => expect(uploads.held).toHaveLength(1))
    expect(composer(open).uploading).not.toBeNull()
    await release({ body: { path } })
    expect(await sent).toBe(true)
    expect(host.posts(messages)).toHaveLength(1)
    expect(conversation().messages.map(m => m.id)).toEqual([id])
  })

  it('never sends the text alone when the image failed just before', async () => {
    const host = hostApi()
    host.state.routes[`POST ${upload}`] = refused
    const open = await opened(openSession(host, { showsUnsent: true }))
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() =>
      expect(open.hook.result.current.images.images[0]?.saved).toBe(true)
    )
    await act(async () => {
      void composer(open).send('compare these')
    })
    await waitFor(() =>
      expect([...composer(open).unsent.values()]).toMatchObject([
        { state: 'failed' },
      ])
    )
    expect(host.posts(upload)).toHaveLength(2)
    expect(host.posts(messages)).toEqual([])
  })

  it('holds what was sent after a message that failed', async () => {
    const { host, open, release } = await sending()
    await act(async () => {
      void composer(open).send('and the docs')
    })
    await release(refused)
    expect(host.posts(messages)).toEqual([])
    expect(host.posts(direction)).toEqual([])
  })

  it.each([
    ['going up', false],
    ['failed', true],
  ])(
    'takes back a message whose image is %s, with the image',
    async (_, fails) => {
      const { host, open, uploads, release, sent, conversation, images } =
        await sending()
      if (fails) {
        await release(refused)
      }
      expect(composer(open).recall.available).toBe(true)
      let taken: { text: string }[] = []
      await act(async () => {
        taken = await composer(open).recall.take()
      })
      expect(taken).toMatchObject([{ text: 'compare these' }])
      expect(await sent).toBe(true)
      expect(conversation().all).toEqual([])
      expect(images().images).toMatchObject([
        { placeholder: '[Image #1]', saved: fails },
      ])
      // One that failed waits for the next send, rather than fail again and be lost.
      expect(host.posts(upload)).toHaveLength(1)
      let again: Promise<boolean> = Promise.resolve(false)
      await act(async () => {
        again = composer(open).send('compare these again')
      })
      await waitFor(() => expect(uploads.held).toHaveLength(1))
      expect(host.posts(upload)).toHaveLength(fails ? 2 : 1)
      await release({ body: { path } })
      expect(await again).toBe(true)
      expect(host.posts(messages).map(p => p.body)).toMatchObject([
        { text: 'compare these again [Image #1]', images: [{ path }] },
      ])
    }
  )

  it('gives it back on a stop, with what waits behind it, and stops no turn', async () => {
    const { host, open, conversation } = await sending()
    await act(async () => {
      void composer(open).send('and the docs')
    })
    await act(() => composer(open).turn.stop())
    expect(host.posts(stop)).toEqual([])
    expect(composer(open).handedBack).toBe(2)
    expect(conversation().all).toEqual([])
    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(open).recall.take()
    })
    expect(taken.map(m => m.text)).toEqual(['compare these', 'and the docs'])
  })

  it('puts back the images of several messages in the order they were sent', async () => {
    const { open, uploads, images } = await sending()
    act(() => images().add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(2))
    await act(async () => {
      void composer(open).send('and this one')
    })
    await act(async () => {
      await composer(open).recall.take()
    })
    expect(images().images.map(i => i.placeholder)).toEqual([
      '[Image #1]',
      '[Image #2]',
    ])
  })

  it('says each message whose image failed did, though another waits before it', async () => {
    const { open, uploads, conversation, images } = await sending()
    act(() => images().add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(2))
    await act(async () => {
      void composer(open).send('and this one')
    })
    const second = conversation().queued[0]?.id ?? ''
    await act(async () => uploads.held[1]?.(refused))
    expect(composer(open).unsent.get(second)?.state).toBe('failed')
    expect(composer(open).uploading).not.toBeNull()
  })

  it('has the turn read now what reached it, whatever failed behind that', async () => {
    const host = hostApi()
    const uploads = heldAnswers()
    host.state.routes[`POST ${upload}`] = uploads.answer
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    const open = await opened(openSession(host, { showsUnsent: true }))
    turnRuns()
    expect(await send(open, 'first')).toBe(true)
    act(() => open.hook.result.current.images.add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(1))
    await act(async () => {
      void composer(open).send('second')
    })
    await act(async () => uploads.release(refused))
    expect(composer(open).sendNow.available).toBe(true)
    await act(() => composer(open).sendNow.send())
    expect(host.posts(`${direction}/now`)).toHaveLength(1)
  })

  it('offers to have nothing read now when all that waits failed', async () => {
    const { open, release } = await sending({ turn: true })
    expect(composer(open).sendNow.available).toBe(true)
    await release(refused)
    expect(composer(open).sendNow.available).toBe(false)
  })

  it('numbers past the image of a message still waiting', async () => {
    const { host, open } = await sending({ turn: true })
    open.leave()
    const again = await opened(openSession(host, { showsUnsent: true }))
    turnRuns()
    act(() => again.hook.result.current.images.add([png()]))
    expect(
      again.hook.result.current.images.images.map(i => i.placeholder)
    ).toEqual(['[Image #2]'])
  })

  it('gives a message refused after its view closed to the one open now, saying why', async () => {
    const { host, open, uploads, release, sent } = await sending()
    await release(refused)
    open.leave()
    const again = await opened(openSession(host, { showsUnsent: true }))
    const current = () => again.hook.result.current
    const id = current().conversation.messages[0]?.id ?? ''
    expect(current().composer.unsent.get(id)?.state).toBe('failed')

    host.state.routes[`POST ${messages}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    act(() => current().composer.retryUnsent(id))
    await waitFor(() => expect(uploads.held).toHaveLength(1))
    await release({ body: { path } })
    expect(await sent).toBe(true)
    await waitFor(() => expect(current().composer.handedBack).toBe(1))
    expect(current().conversation.notice?.text).toBe('refused: forbidden')
    let taken: { text: string }[] = []
    await act(async () => {
      taken = await current().composer.recall.take()
    })
    expect(taken.map(m => m.text)).toEqual(['compare these'])
    expect(current().images.images).toMatchObject([
      { placeholder: '[Image #1]', saved: true },
    ])
  })

  it('stops no turn for a Stop that takes the message back first', async () => {
    const { host, open } = await sending()
    let taken: { text: string }[] = []
    await act(async () => {
      await stopTurn(composer(open), async () => {
        taken = await composer(open).recall.take()
      })
    })
    expect(taken.map(m => m.text)).toEqual(['compare these'])
    expect(host.posts(stop)).toEqual([])
  })

  it('stops a turn whose message went since it was last drawn', async () => {
    const { host, open, uploads } = await sending()
    host.state.routes[`POST ${stop}`] = { body: {} }
    const stale = composer(open)
    await act(async () => {
      uploads.release({ body: { path } })
      await vi.waitFor(() => expect(host.posts(messages)).toHaveLength(1))
      await stale.turn.stop()
    })
    expect(host.posts(stop)).toHaveLength(1)
  })

  it('stops the running turn without waiting on an image that failed', async () => {
    const { host, open, release } = await sending({ turn: true })
    host.state.routes[`POST ${stop}`] = { body: {} }
    await release(refused)
    await act(() => composer(open).turn.stop())
    expect(host.posts(stop)).toHaveLength(1)
    expect(composer(open).handedBack).toBe(1)
    expect(host.posts(direction)).toEqual([])
  })

  it.each(['/compact', '/status', '!ls'])(
    'hands back %s, which would run ahead of the message',
    async typed => {
      const { host, open } = await sending()
      expect(await send(open, typed)).toBe(false)
      expect(notice(open)).toBe(en.detail.commandWhileUploading)
      expect(host.posts(compact)).toEqual([])
      expect(host.posts(commands)).toEqual([])
      expect(host.posts(shell)).toEqual([])
    }
  )

  it('gives back what waited behind a message refused after its view closed too', async () => {
    const { host, open, release } = await sending()
    await act(async () => {
      void composer(open).send('and the docs')
    })
    host.state.routes[`POST ${messages}`] = {
      status: 403,
      body: { code: 'forbidden' },
    }
    open.leave()
    await release({ body: { path } })
    await waitFor(() => expect(host.posts(messages)).toHaveLength(2))
    const again = await opened(openSession(host, { showsUnsent: true }))
    await waitFor(() => expect(composer(again).handedBack).toBe(2))
    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(again).recall.take()
    })
    expect(taken.map(m => m.text)).toEqual(['compare these', 'and the docs'])
  })

  it('keeps what came back for the next view when this one closes before its composer takes it', async () => {
    const { host, open } = await sending()
    await act(() => composer(open).turn.stop())
    expect(composer(open).handedBack).toBe(1)
    open.leave()
    const again = await opened(openSession(host, { showsUnsent: true }))
    await waitFor(() => expect(composer(again).handedBack).toBe(1))
    expect(notice(again)).toBeUndefined()
    let taken: { text: string }[] = []
    await act(async () => {
      taken = await composer(again).recall.take()
    })
    expect(taken.map(m => m.text)).toEqual(['compare these'])
    expect(
      again.hook.result.current.images.images.map(i => i.placeholder)
    ).toEqual(['[Image #1]'])
  })

  it('takes back only what failed where the host cannot show it, and sends the rest', async () => {
    const { host, open, uploads, images, sent } = await sending({
      showsUnsent: false,
    })
    act(() => images().add([png()]))
    await waitFor(() => expect(uploads.held).toHaveLength(2))
    await act(async () => {
      void composer(open).send('and this one')
    })
    await act(async () => uploads.held[1]?.(refused))
    await waitFor(() => expect(composer(open).handedBack).toBe(1))
    await act(async () => uploads.held[0]?.({ body: { path } }))
    expect(await sent).toBe(true)
    expect(host.posts(messages).map(p => p.body)).toMatchObject([
      { text: 'compare these [Image #1]' },
    ])
  })

  it('gives a failed message back, saying why, where the host cannot show it', async () => {
    const { host, open, release, conversation } = await sending({
      showsUnsent: false,
    })
    await release(refused)
    await waitFor(() => expect(composer(open).handedBack).toBe(1))
    expect(notice(open)).toBe('refused: agents_session_busy')
    expect(conversation().all).toEqual([])
    expect(host.posts(messages)).toEqual([])
  })
})

describe('usePwCodeComposer sending to an archived session', () => {
  const palette = '/api/code/machines/m1/sessions/s1/palette'

  async function archivedSession() {
    const host = hostApi()
    host.state.sessions = [session({ archivedAt: '2026-11-12T11:00:00Z' })]
    host.state.routes[`POST ${messages}`] = { body: { turnId: 't1' } }
    const open = await opened(openSession(host))
    await waitFor(() => expect(composer(open).archived).toBe(true))
    return { host, open }
  }

  const sent = (host: ReturnType<typeof hostApi>) =>
    host.calls.filter(c => c.method !== 'GET').map(c => `${c.method} ${c.path}`)

  it('restores the session, then sends the message', async () => {
    const { host, open } = await archivedSession()
    host.state.routes[`DELETE ${archive}`] = () => {
      host.state.sessions = [session()]
      return { status: 204 }
    }
    expect(await send(open, 'keep going')).toBe(true)
    expect(sent(host)).toEqual([`DELETE ${archive}`, `POST ${messages}`])
    expect(composer(open).archived).toBe(false)
    expect(composer(open).composer.placeholder).toBe(
      en.detail.composerPlaceholder
    )
  })

  it('restores the session before a command too', async () => {
    const { host, open } = await archivedSession()
    host.state.routes[`DELETE ${archive}`] = { status: 204 }
    host.state.routes[`POST ${commands}`] = { body: { output: 'Model: gpt' } }
    expect(await send(open, '/status')).toBe(true)
    expect(sent(host)).toEqual([`DELETE ${archive}`, `POST ${commands}`])
  })

  it('hands the message back and says why when the session cannot be restored', async () => {
    const { host, open } = await archivedSession()
    host.state.routes[`DELETE ${archive}`] = {
      status: 502,
      body: { code: 'agents_unreachable' },
    }
    expect(await send(open, 'keep going')).toBe(false)
    expect(host.posts(messages)).toHaveLength(0)
    expect(notice(open)).toBe('refused: agents_unreachable')
    await waitFor(() => expect(composer(open).archived).toBe(true))
    expect(composer(open).composer.disabled).toBe(false)
  })

  it('holds the composer while the session is restored', async () => {
    const { host, open } = await archivedSession()
    const held = heldAnswers()
    host.state.routes[`DELETE ${archive}`] = held.answer
    let delivered: Promise<boolean> = Promise.resolve(false)
    act(() => {
      delivered = composer(open).send('keep going')
    })
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(composer(open).composer.disabled).toBe(true)
    await act(async () => held.release({ status: 204 }))
    expect(await delivered).toBe(true)
    expect(host.posts(messages)).toHaveLength(1)
  })

  // As in the terminal, where /archive moves the window off the session without restoring it.
  it('leaves the session archived on /archive, asking the machine nothing', async () => {
    const { host, open } = await archivedSession()
    expect(await send(open, '/archive')).toBe(true)
    expect(open.onArchived).toHaveBeenCalled()
    expect(sent(host)).toEqual([])
    expect(host.calls.some(c => c.path === palette)).toBe(false)
  })

  it('does not load its commands, since that would restore it', async () => {
    const { host, open } = await archivedSession()
    await act(async () => composer(open).openPalette())
    expect(host.calls.some(c => c.path === palette)).toBe(false)
  })
})

describe('usePwCodeComposer stopping a turn', () => {
  it.each([false, true])(
    'waits for the machine to take the message before stopping it (reopened: %s)',
    async reopened => {
      const host = hostApi()
      const held = heldAnswers()
      host.state.routes[`POST ${messages}`] = held.answer
      let open = await opened(openSession(host))
      expect(composer(open).turn.running).toBe(false)
      let sent: Promise<boolean> = Promise.resolve(false)
      act(() => {
        sent = composer(open).send('hello')
      })
      await waitFor(() => expect(held.held).toHaveLength(1))
      if (reopened) {
        open.hook.unmount()
        open = await opened(openSession(host))
      }
      expect(composer(open).turn.running).toBe(true)

      act(() => {
        void composer(open).turn.stop()
      })
      expect(composer(open).turn.stopping).toBe(true)
      await act(async () => {})
      expect(host.posts(stop)).toHaveLength(0)

      await act(async () => {
        held.release({ body: { turnId: 't1' } })
        await sent
      })
      await waitFor(() => expect(host.posts(stop)).toHaveLength(1))
      await waitFor(() => expect(composer(open).turn.stopping).toBe(false))
    }
  )
})

describe('stopTurn', () => {
  async function waiting() {
    const host = hostApi()
    host.state.routes[`POST ${direction}`] = {
      body: { delivered: true, id: 'note-1' },
    }
    host.state.routes[`POST ${direction}/withdraw`] = {
      body: { withdrawn: ['note-1'] },
    }
    host.state.routes[`POST ${stop}`] = { body: {} }
    const open = await opened(openSession(host))
    turnRuns()
    expect(await send(open, 'also the docs')).toBe(true)
    return { host, open }
  }

  const order = (host: ReturnType<typeof hostApi>) =>
    host.calls
      .filter(c => c.method === 'POST')
      .map(c => c.path)
      .filter(path => path === stop || path === `${direction}/withdraw`)

  it('takes back what waits into the composer, then stops the turn', async () => {
    const { host, open } = await waiting()
    const box: string[] = []
    await act(async () => {
      await stopTurn(composer(open), async () => {
        const taken = await composer(open).recall.take()
        box.push(...taken.map(m => m.text))
      })
    })
    expect(box).toEqual(['also the docs'])
    expect(order(host)).toEqual([`${direction}/withdraw`, stop])
    expect(open.hook.result.current.conversation.queued).toEqual([])
  })

  it('only stops while nothing waits', async () => {
    const host = hostApi()
    host.state.routes[`POST ${stop}`] = { body: {} }
    const open = await opened(openSession(host))
    turnRuns()
    expect(composer(open).recall.available).toBe(false)
    const takeBack = vi.fn(async () => {})
    await act(() => stopTurn(composer(open), takeBack))
    expect(takeBack).not.toHaveBeenCalled()
    expect(order(host)).toEqual([stop])
  })

  it('stops the turn even when taking back failed, resolving to why', async () => {
    const { host, open } = await waiting()
    const failed = new Error('the box is gone')
    let failure: unknown
    await act(async () => {
      failure = await stopTurn(composer(open), async () => {
        throw failed
      })
    })
    expect(failure).toBe(failed)
    expect(order(host)).toEqual([stop])
  })

  it('takes back once, so a second stop while it runs stops at once', async () => {
    const { host, open } = await waiting()
    const box: string[] = []
    const takeBack = async () => {
      const taken = await composer(open).recall.take()
      box.push(...taken.map(m => m.text))
    }
    await act(async () => {
      await Promise.all([
        stopTurn(composer(open), takeBack),
        stopTurn(composer(open), takeBack),
      ])
    })
    expect(box).toEqual(['also the docs'])
    expect(host.posts(`${direction}/withdraw`)).toHaveLength(1)
    expect(host.posts(stop)).toHaveLength(2)
    expect(notice(open)).toBeUndefined()
  })
})

describe('usePwCodeComposer and how the session stands', () => {
  it('locks the composer while the machine cannot be reached, until its feed opens', async () => {
    const host = hostApi()
    host.state.machine = machine({ status: 'unreachable' })
    const open = openSession(host)
    await waitFor(() =>
      expect(open.hook.result.current.conversation.transcript).not.toBeNull()
    )
    expect(composer(open)).toMatchObject({
      unreachable: true,
      endNote:
        'End of transcript. This is the last state read from Workstation.',
      composer: {
        locked: true,
        disabled: true,
        placeholder:
          'Workstation is unreachable, so messages cannot be delivered',
        hint: 'Read-only, last read 5m',
      },
    })
    expect(composer(open).sessionLock).not.toBeNull()

    act(() => lastSocket().open())
    expect(composer(open)).toMatchObject({
      unreachable: false,
      endNote: undefined,
      composer: { locked: false, placeholder: en.detail.composerPlaceholder },
      sessionLock: null,
    })
  })

  it('reads as reconnecting once the feed drops from a machine still listed', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    expect(composer(open).reconnecting).toBe(false)
    expect(composer(open).idle).toBe(true)
    act(() => lastSocket().close())
    expect(composer(open).reconnecting).toBe(true)
    expect(composer(open).idle).toBe(false)
  })

  it('takes a message for an archived session, saying that sending restores it', async () => {
    const host = hostApi()
    host.state.sessions = [session({ archivedAt: '2026-11-12T11:00:00Z' })]
    const open = await opened(openSession(host))
    await waitFor(() => expect(composer(open).archived).toBe(true))
    expect(composer(open).composer).toMatchObject({
      locked: false,
      disabled: false,
      placeholder: en.detail.composerArchived,
      hint: en.detail.footerArchived,
    })
    expect(composer(open).sessionLock).toEqual({
      placeholder: en.switcher.archived,
      hint: en.switcher.archivedHint,
      locked: true,
    })
    expect(composer(open).idle).toBe(false)
  })

  it('locks a session running in piko elsewhere', async () => {
    const host = hostApi()
    host.state.detail = detail({
      status: 'live_elsewhere',
      liveHost: 'login2',
    })
    const open = openSession(host)
    await waitFor(() => expect(composer(open).status).toBe('live_elsewhere'))
    expect(composer(open).composer).toMatchObject({
      locked: true,
      placeholder: 'Running in piko on login2',
    })
    expect(composer(open).sessionLock).not.toBeNull()
  })

  it('locks the composer while an approval waits, and runs the turn', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    frames({
      seq: 1,
      type: 'approval_request',
      approval: {
        id: 'ap-1',
        kind: 'confirm',
        createdAt: '2026-11-13T10:00:00Z',
      },
    })
    expect(composer(open)).toMatchObject({
      status: 'awaiting_approval',
      approvals: [{ kind: 'confirm' }],
      composer: { locked: true, placeholder: en.detail.composerAwaiting },
      sessionLock: null,
    })
  })

  it('reads as working while a turn runs, and idle once it ends', async () => {
    const host = hostApi()
    const open = await opened(openSession(host))
    turnRuns()
    expect(composer(open)).toMatchObject({
      status: 'running',
      working: true,
      idle: false,
      turn: { running: true },
    })
    frames({ seq: 2, type: 'done', turnId: 't0' })
    expect(composer(open)).toMatchObject({
      status: 'idle',
      working: false,
      idle: true,
      turn: { running: false },
    })
  })
})
