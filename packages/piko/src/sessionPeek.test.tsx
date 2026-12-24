// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import agentTranscript from '../locales/en/agentTranscript.json'
import type { Schemas } from './apiClient'
import type { PwCodeMachine } from './machine'
import { NOTHING_POINTED, type PwCodePointedRead } from './pointedReads'
import { useSessionPeek } from './sessionPeek'

type Session = Schemas['AgentSession']

const NOW = '2026-12-23T12:00:00Z'
const machine = (over: Partial<PwCodeMachine> = {}): PwCodeMachine => ({
  id: 'm1',
  name: 'mac-studio',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  ...over,
})
const session = (id: string, over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id,
  name: `Session ${id}`,
  preview: 'p',
  createdAt: '2026-12-23T10:00:00Z',
  updatedAt: '2026-12-23T11:48:00Z',
  workspace: '/home/carol/core',
  branch: 'fix/export',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})
const answered = (
  s: Session,
  history: Schemas['HistoryItem'][]
): PwCodePointedRead => ({
  detail: { ...s, history },
  error: undefined,
  reading: false,
  readAt: Date.parse(NOW),
})
const EXCHANGE: Schemas['HistoryItem'][] = [
  { kind: 'user', text: 'Open a PR' },
  { kind: 'assistant', text: 'Opened **#12**.' },
]

const [a, b, c] = [session('a'), session('b'), session('c')]

beforeEach(() => {
  vi.useFakeTimers({ now: Date.parse(NOW) })
})
afterEach(() => {
  vi.useRealTimers()
})

function peek(
  initial: {
    sessions?: Session[]
    machines?: PwCodeMachine[]
    open?: { machine: string; sessionId: string }
    saveData?: boolean
    reads?: Record<string, PwCodePointedRead>
  } = {}
) {
  const read = vi.fn((_: Session) => {})
  const giveUp = vi.fn()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider
      locale='en'
      messages={{ agents, agentTranscript }}
      timeZone='UTC'
    >
      {children}
    </IntlProvider>
  )
  const hook = renderHook(
    ({ sessions = [a, b, c], machines = [machine()], open, saveData, reads }) =>
      useSessionPeek<string>({
        api: {
          usePointedSession: s => ({
            ...((s && reads?.[s.id]) ?? NOTHING_POINTED),
            point: read,
            leave: giveUp,
          }),
        },
        sessions,
        machineById: new Map(machines.map(m => [m.id, m])),
        open: open ?? {},
        saveData: () => !!saveData,
      }),
    { wrapper, initialProps: initial }
  )
  const now = () => hook.result.current
  return {
    ...hook,
    now,
    giveUp,
    reads: () => read.mock.calls.map(([s]) => s.id),
    readRows: () => read.mock.calls.map(([s]) => s),
    shown: () => now().shown?.session.id,
    wait: (ms: number) => act(() => vi.advanceTimersByTime(ms)),
    does: (run: (p: ReturnType<typeof now>) => void) => act(() => run(now())),
  }
}

describe('a peek at a session', () => {
  it('reads the session once the pointer stays on its row, then opens', () => {
    const { does, wait, reads, shown, now } = peek()
    does(p => p.point(a, 'row a'))
    wait(199)
    expect(reads()).toEqual([])
    wait(1)
    expect(reads()).toEqual(['a'])
    wait(299)
    expect(shown()).toBeUndefined()
    wait(1)
    expect(shown()).toBe('a')
    expect(now().shown?.row).toBe('row a')
  })

  it('neither reads nor opens for a pointer on its way down the list', () => {
    const { does, wait, reads, shown } = peek()
    for (const s of [a, b, c]) {
      does(p => p.point(s, s.id))
      wait(100)
    }
    does(p => p.leave())
    wait(1000)
    expect(reads()).toEqual([])
    expect(shown()).toBeUndefined()
  })

  it('waits from when the pointer reached the row, however much it moves there', () => {
    const { does, wait, shown } = peek()
    for (let ms = 0; ms < 500; ms += 100) {
      does(p => p.point(a, 'row a'))
      wait(100)
    }
    expect(shown()).toBe('a')
  })

  it('moves at once while open, and reads only where the pointer stays', () => {
    const { does, wait, reads, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.point(b, 'row b'))
    expect(shown()).toBe('b')
    wait(100)
    does(p => p.point(c, 'row c'))
    expect(shown()).toBe('c')
    wait(200)
    expect(reads().filter(id => id !== 'a')).toEqual(['c'])
  })

  it('stays open while the pointer crosses to it, and closes once it leaves', () => {
    const { does, wait, shown, giveUp } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.leave())
    wait(150)
    does(p => p.hold())
    wait(1000)
    expect(shown()).toBe('a')
    does(p => p.leave())
    wait(200)
    expect(shown()).toBeUndefined()
    expect(giveUp).toHaveBeenCalled()
  })

  it('stays put for a pointer that crosses other rows on its way to it', () => {
    const { does, wait, reads, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.leave())
    does(p => p.point(b, 'row b', true))
    wait(250)
    does(p => p.leave())
    does(p => p.point(c, 'row c', true))
    wait(250)
    does(p => p.leave())
    wait(100)
    does(p => p.hold())
    wait(1000)
    expect(shown()).toBe('a')
    expect(new Set(reads())).toEqual(new Set(['a']))
    // The row it crossed last is one it can go back to.
    does(p => p.leave())
    does(p => p.point(c, 'row c'))
    expect(shown()).toBe('c')
  })

  it('stays for as long as a slow pointer keeps moving toward it', () => {
    const { does, wait, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.leave())
    for (let ms = 0; ms < 1000; ms += 100) {
      does(p => p.approach())
      wait(100)
    }
    does(p => p.point(b, 'row b', true))
    for (let ms = 0; ms < 1000; ms += 100) {
      does(p => p.point(b, 'row b', true))
      wait(100)
    }
    expect(shown()).toBe('a')
    does(p => p.leave())
    wait(200)
    expect(shown()).toBeUndefined()
  })

  it('is not opened, nor kept from opening, by a pointer that happens to move its way', () => {
    const { does, wait, shown } = peek()
    does(p => p.approach())
    wait(1000)
    expect(shown()).toBeUndefined()
    does(p => p.point(a, 'row a'))
    does(p => p.approach())
    wait(500)
    expect(shown()).toBe('a')
    does(p => p.approach())
    wait(1000)
    expect(shown()).toBe('a')
  })

  it('moves to a row the pointer stops at on its way to it', () => {
    const { does, wait, reads, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.point(b, 'row b', true))
    wait(299)
    expect(shown()).toBe('a')
    wait(1)
    expect(shown()).toBe('b')
    expect(reads().at(-1)).toBe('b')
  })

  it('reads the session it moved to when the pointer reaches it first', () => {
    const { does, wait, reads, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.point(b, 'row b'))
    wait(50)
    does(p => p.leave())
    does(p => p.hold())
    expect(shown()).toBe('b')
    expect(reads().at(-1)).toBe('b')
  })

  it('stays closed under a pointer still on the row it was closed at', () => {
    const { does, wait, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.close())
    does(p => p.point(a, 'row a'))
    wait(1000)
    expect(shown()).toBeUndefined()
    does(p => p.leave())
    does(p => p.point(a, 'row a'))
    wait(500)
    expect(shown()).toBe('a')
  })

  it('opens and closes at once from the keyboard, and follows focus while open', () => {
    const { does, reads, shown } = peek()
    does(p => p.focus(a, 'row a'))
    expect(shown()).toBeUndefined()
    does(p => p.toggle(a, 'row a'))
    expect(shown()).toBe('a')
    expect(reads()).toEqual(['a'])
    does(p => p.focus(b, 'row b'))
    expect(shown()).toBe('b')
    does(p => p.toggle(b, 'row b'))
    expect(shown()).toBeUndefined()
  })

  it('reads at once on a press, and does not open over the page it opens', () => {
    const { does, wait, reads, shown } = peek()
    does(p => p.point(a, 'row a'))
    wait(50)
    does(p => p.press(a))
    expect(reads()).toEqual(['a'])
    wait(1000)
    expect(shown()).toBeUndefined()
  })

  it('leaves the open session alone, and closes as the one it shows opens', () => {
    const open = { machine: 'm1', sessionId: 'a' }
    const { does, wait, reads, shown, rerender } = peek({ open })
    does(p => p.point(a, 'row a'))
    does(p => p.press(a))
    wait(1000)
    expect(shown()).toBeUndefined()
    expect(reads()).toEqual([])
    does(p => p.point(b, 'row b'))
    wait(500)
    expect(shown()).toBe('b')
    rerender({ open: { machine: 'm1', sessionId: 'b' } })
    expect(shown()).toBeUndefined()
  })

  it('moves off the row it shows onto the open session by closing', () => {
    const { does, wait, shown } = peek({
      open: { machine: 'm1', sessionId: 'b' },
    })
    does(p => p.point(a, 'row a'))
    wait(500)
    // A pointer that keeps moving there does not put the close off.
    for (let ms = 0; ms < 200; ms += 50) {
      does(p => p.point(b, 'row b'))
      wait(50)
    }
    expect(shown()).toBeUndefined()
  })

  it('waits for the peek to open before reading for a reader who saves data', () => {
    const { does, wait, reads } = peek({ saveData: true })
    does(p => p.point(a, 'row a'))
    wait(499)
    expect(reads()).toEqual([])
    wait(1)
    expect(reads()).toEqual(['a'])
  })

  it('reads the session again when its row moves on, but not for each step of a turn', () => {
    const { does, reads, rerender } = peek()
    does(p => p.toggle(a, 'row a'))
    rerender({ sessions: [session('a', { messages: 2 }), b] })
    expect(reads()).toHaveLength(2)
    rerender({ sessions: [session('a', { status: 'running' }), b] })
    expect(reads()).toHaveLength(3)
    rerender({
      sessions: [session('a', { status: 'running', messages: 3 }), b],
    })
    expect(reads()).toHaveLength(3)
  })

  it('reads a session at work in another process once, however often its row moves', () => {
    const elsewhere = (messages: number) =>
      session('a', { status: 'live_elsewhere', messages })
    const read = { a: answered(elsewhere(1), EXCHANGE) }
    const { does, reads, rerender } = peek({
      sessions: [elsewhere(1)],
      reads: read,
    })
    does(p => p.toggle(elsewhere(1), 'row a'))
    for (const messages of [2, 3, 4]) {
      rerender({ sessions: [elsewhere(messages)], reads: read })
    }
    expect(reads()).toHaveLength(1)
    // The copy it showed is gone, and nothing reads.
    rerender({ sessions: [elsewhere(5)], reads: {} })
    expect(reads()).toHaveLength(2)
  })

  it('reads the session as it is listed when the pointer has waited, not as it was', () => {
    const { does, wait, rerender, readRows } = peek()
    does(p => p.point(a, 'row a'))
    wait(100)
    const moved = session('a', { messages: 2 })
    rerender({ sessions: [moved, b, c] })
    wait(100)
    expect(readRows()).toEqual([moved])
  })

  it('waits for a read on its way before it reads again what changed meanwhile', () => {
    const reading = { ...NOTHING_POINTED, reading: true }
    const { does, reads, rerender } = peek({ reads: { a: reading } })
    does(p => p.toggle(a, 'row a'))
    const moved = [session('a', { messages: 2 }), b]
    rerender({ sessions: moved, reads: { a: reading } })
    expect(reads()).toHaveLength(1)
    rerender({ sessions: moved, reads: { a: answered(a, EXCHANGE) } })
    expect(reads()).toHaveLength(2)
    rerender({ sessions: moved, reads: { a: answered(a, EXCHANGE) } })
    expect(reads()).toHaveLength(2)
  })

  it('reads a session once its machine is back', () => {
    const { does, reads, rerender } = peek({
      machines: [machine({ status: 'unreachable' })],
    })
    does(p => p.toggle(a, 'row a'))
    expect(reads()).toEqual([])
    rerender({ machines: [machine()] })
    expect(reads()).toEqual(['a'])
  })

  // A press outside a peek closes it before the row under the press hears of it.
  it('goes on with the read of the row a press closes it with', () => {
    const { does, wait, giveUp } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => {
      p.close()
      p.press(a)
    })
    wait(100)
    expect(giveUp).not.toHaveBeenCalled()
  })

  it('gives up its read once closed, and when the list goes', () => {
    const { does, wait, giveUp, unmount } = peek()
    does(p => p.toggle(a, 'row a'))
    does(p => p.close())
    wait(0)
    expect(giveUp).toHaveBeenCalledTimes(1)
    unmount()
    expect(giveUp).toHaveBeenCalledTimes(2)
  })

  it('says whether the reader asked for it, which moving it with the keys keeps', () => {
    const { does, wait, now } = peek()
    does(p => p.toggle(a, 'row a'))
    expect(now().shown?.asked).toBe(true)
    does(p => p.blur())
    does(p => p.focus(b, 'row b'))
    wait(1000)
    expect(now().shown).toMatchObject({ row: 'row b', asked: true })
    does(p => p.point(c, 'row c'))
    expect(now().shown).toMatchObject({ row: 'row c', asked: false })
  })

  it('goes with focus when the reader asked for it, and not when they point at it', () => {
    const { does, wait, shown } = peek()
    does(p => p.toggle(a, 'row a'))
    does(p => p.blur())
    wait(200)
    expect(shown()).toBeUndefined()
    does(p => p.point(b, 'row b'))
    wait(500)
    does(p => p.blur())
    wait(1000)
    expect(shown()).toBe('b')
  })

  it('opens at the first pointer after its key closed it with the pointer elsewhere', () => {
    const { does, wait, shown } = peek()
    does(p => p.toggle(a, 'row a'))
    does(p => p.toggle(a, 'row a'))
    does(p => p.point(a, 'row a'))
    wait(500)
    expect(shown()).toBe('a')
  })

  it('follows a session to the row it moved to', () => {
    const { does, wait, now } = peek()
    does(p => p.point(a, 'row a'))
    wait(500)
    does(p => p.leave())
    does(p => p.point(a, 'row a below'))
    expect(now().shown?.row).toBe('row a below')
  })
})

describe('what a peek shows', () => {
  const viewOf = (
    s: Session,
    read?: PwCodePointedRead,
    machines?: PwCodeMachine[]
  ) => {
    const { does, now, reads } = peek({
      sessions: [s],
      ...(machines ? { machines } : {}),
      ...(read ? { reads: { [s.id]: read } } : {}),
    })
    does(p => p.toggle(s, 'row'))
    const { view, messages } = now().shown ?? {}
    return { view, messages, reads: reads() }
  }

  it('is what the list knows, until the session is read', () => {
    expect(viewOf(a).view).toMatchObject({
      title: 'Session a',
      state: 'idle',
      live: false,
      updated: '12m',
      machine: 'mac-studio',
      branch: 'fix/export',
      directory: undefined,
      loading: 'Reading the conversation…',
      prompt: undefined,
      latest: undefined,
    })
  })

  it('is then the last exchange', () => {
    expect(viewOf(a, answered(a, EXCHANGE)).view).toMatchObject({
      loading: undefined,
      prompt: { label: 'You', text: 'Open a PR' },
      latest: { label: 'Reply', text: 'Opened #12.', code: false },
      note: undefined,
    })
  })

  it('is the conversation itself, once read', () => {
    expect(viewOf(a).messages).toBeUndefined()
    expect(viewOf(a, answered(a, [])).messages).toBeUndefined()
    expect(viewOf(a, answered(a, EXCHANGE)).messages).toMatchObject([
      { role: 'user', content: 'Open a PR' },
      { role: 'assistant', parts: [{ kind: 'text', text: 'Opened **#12**.' }] },
    ])
  })

  it('has a conversation to show when its only prompt is an image, or its turn failed before it said anything', () => {
    const image = { data: 'aGk=', mime: 'image/png' }
    const only = viewOf(
      a,
      answered(a, [
        { kind: 'user', text: '', images: [image] },
        { kind: 'error', text: 'Out of budget' },
      ])
    )
    expect(only.view?.prompt).toBeUndefined()
    expect(only.view?.latest).toBeUndefined()
    expect(only.view?.note).toBeUndefined()
    expect(only.messages).toHaveLength(2)
  })

  it('leaves an approval out of the conversation, where it could not be answered', () => {
    const approvals = [
      { id: '1', kind: 'confirm', createdAt: NOW, command: 'git push' },
    ] as NonNullable<Session['approvals']>
    const s = session('a', { status: 'awaiting_approval', approvals })
    const read = answered(s, EXCHANGE)
    const { view, messages } = viewOf(s, {
      ...read,
      detail: read.detail && { ...read.detail, approvals },
    })
    expect(view?.live).toBe(true)
    expect(view?.waiting?.text).toBe('git push')
    const kinds = messages?.flatMap(m => m.parts ?? []).map(p => p.kind)
    expect(kinds).toEqual(['text'])
  })

  it('marks the call an approval is for as waiting, and one beside it as running', () => {
    const approvals = [
      {
        id: '1',
        kind: 'confirm',
        createdAt: NOW,
        command: 'git push',
        callId: 'push',
      },
    ] as NonNullable<Session['approvals']>
    const s = session('a', { status: 'awaiting_approval', approvals })
    const call = (callId: string, command: string) => ({
      kind: 'tool_call' as const,
      callId,
      toolName: 'Bash',
      toolArgs: JSON.stringify({ command }),
    })
    const read = answered(s, [
      ...EXCHANGE,
      call('push', 'git push'),
      call('test', 'go test ./...'),
    ])
    const { messages } = viewOf(s, {
      ...read,
      detail: read.detail && { ...read.detail, approvals },
    })
    const calls = messages
      ?.flatMap(m => m.parts ?? [])
      .flatMap(p => (p.kind === 'tool_call' ? [[p.id, p.status]] : []))
    expect(calls).toEqual([
      ['push', 'waiting'],
      ['test', 'running'],
    ])
  })

  it('is the latest step of one that runs, and when that was read', () => {
    const s = session('a', { status: 'running' })
    const read = answered(s, [
      ...EXCHANGE,
      {
        kind: 'tool_call',
        callId: '1',
        toolName: 'Bash',
        toolArgs: '{"command":"go test ./..."}',
      },
    ])
    expect(viewOf(s, read).view?.latest).toEqual({
      label: 'Latest',
      text: 'Bash(go test ./...)',
      code: true,
      asOf: expect.stringMatching(/^As of 12:00\sPM$/),
    })
  })

  it.each([
    [
      { kind: 'confirm', tool: 'Bash', command: 'git push' },
      { label: 'Wants approval for', text: 'git push', code: true },
    ],
    [
      { kind: 'ask', questions: [{ question: 'Which *branch*?' }] },
      { label: 'Asks', text: 'Which branch?', code: false },
    ],
    [
      { kind: 'plan', plan: '# Move the export\n1. Stream rows' },
      {
        label: 'Plan to approve',
        text: 'Move the export\n1. Stream rows',
        code: false,
      },
    ],
  ] as const)('starts with what a waiting one asks: %j', (first, lines) => {
    const at = { createdAt: NOW }
    const s = session('a', {
      status: 'awaiting_approval',
      approvals: [
        { ...first, ...at, id: '1' },
        { kind: 'confirm', ...at, id: '2' },
      ] as unknown as NonNullable<Session['approvals']>,
    })
    expect(viewOf(s).view).toMatchObject({
      waiting: { ...lines, more: '1 more waiting' },
    })
    expect(viewOf(s, answered(s, EXCHANGE)).view).toMatchObject({
      prompt: { text: 'Open a PR' },
      latest: undefined,
    })
  })

  it('is why a session on a machine that is down can’t be read, which it does not try', () => {
    const { view, reads } = viewOf(a, undefined, [
      machine({ status: 'unreachable' }),
    ])
    expect(view).toMatchObject({
      state: 'unreachable',
      loading: undefined,
      note: expect.stringContaining('cannot be read until it is back'),
    })
    expect(reads).toEqual([])
  })

  it('says when a reply was read that its row has moved past, and leaves it out once reading again failed', () => {
    const moved = session('a', { messages: 2 })
    const read = answered(a, EXCHANGE)
    expect(viewOf(moved, read).view?.latest).toMatchObject({
      text: 'Opened #12.',
      asOf: expect.stringMatching(/^As of 12:00/),
    })
    expect(viewOf(a, read).view?.latest?.asOf).toBeUndefined()
    const error = { message: 'unreachable' }
    expect(viewOf(moved, { ...read, error }).view).toMatchObject({
      latest: undefined,
      error,
    })
  })

  it('marks what would reorder the command it wants approval for', () => {
    const s = session('a', {
      status: 'awaiting_approval',
      approvals: [
        {
          id: '1',
          kind: 'confirm',
          createdAt: NOW,
          command: 'rm \u202Etxt.x',
        },
      ],
    })
    expect(viewOf(s).view?.waiting?.text).not.toContain('\u202E')
  })

  it('is why the read failed, or that nothing was said yet', () => {
    const error = { message: 'unreachable' }
    expect(viewOf(a, { ...NOTHING_POINTED, error }).view).toMatchObject({
      error,
      loading: undefined,
    })
    expect(viewOf(a, answered(a, [])).view).toMatchObject({
      note: 'No messages yet',
    })
  })

  it('names the folder of a session on no branch, and why its last turn failed', () => {
    const { branch: _, ...plain } = session('a', { lastError: 'Out of budget' })
    expect(viewOf(plain).view).toMatchObject({
      branch: undefined,
      directory: 'core',
      failure: { label: 'The last turn failed', text: 'Out of budget' },
    })
  })
})
