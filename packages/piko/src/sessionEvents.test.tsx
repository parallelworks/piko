// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { type ReactNode, useState } from 'react'
import { SWRConfig } from 'swr'
import { fakeApi } from '../test/fakeApi'
import {
  FakeSocket,
  lastSocket as last,
  openFakeSocket,
} from '../test/fakeSocket'
import type { Schemas } from './apiClient'
import { createPwCodeApi, type PwCodeApiOptions } from './createPwCodeApi'
import {
  changesSubagents,
  HIDDEN_STREAM_MS,
  reachedByFeed,
  sessionEvents,
  sessionEventsPath,
} from './sessionEvents'

type Machine = Schemas['AgentMachine']

const frame = (seq: number, type = 'chunk') =>
  JSON.stringify({ seq, type, content: 'x' })

function feed(options: PwCodeApiOptions = { openSocket: openFakeSocket }) {
  const api = createPwCodeApi(fakeApi().client, options)
  const seen: number[] = []
  const connectedTo = new Set<string>()
  let renders = 0
  const hook = renderHook(
    ({ id }: { id: string }) => {
      renders += 1
      const [, setApplied] = useState(0)
      const events = api.useSessionEvents(
        'm1',
        id,
        () => seen.at(-1) ?? 0,
        ev => {
          seen.push(ev.seq)
          setApplied(n => n + 1)
        }
      )
      if (events.connected) {
        connectedTo.add(id)
      }
      return events
    },
    { initialProps: { id: 's1' } }
  )
  return { hook, seen, connectedTo, renders: () => renders }
}

describe('sessionEventsPath', () => {
  it('resumes after the frame given, with each name escaped', () => {
    expect(sessionEventsPath('m 1', 's/1', 7)).toBe(
      '/ws/code/machines/m%201/sessions/s%2F1/events?after=7&heartbeat=10'
    )
  })

  // A preview is tens of kilobytes, and what the session says next waits behind it.
  it("asks for a tool's images without their previews for a host that loads them by URL", () => {
    expect(sessionEventsPath('m1', 's1', 7, true)).toBe(
      '/ws/code/machines/m1/sessions/s1/events?after=7&previews=refs&heartbeat=10'
    )
  })
})

describe('useSessionEvents', () => {
  beforeEach(() => {
    FakeSocket.all = []
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('opens the feed where the host opens sockets, from the start', () => {
    feed()
    expect(last().url).toBe(
      '/ws/code/machines/m1/sessions/s1/events?after=0&heartbeat=10'
    )
  })

  it('opens the feed of a host that loads previews by URL without them', () => {
    feed({ openSocket: openFakeSocket, previewsByRef: true })
    expect(last().url).toBe(
      '/ws/code/machines/m1/sessions/s1/events?after=0&previews=refs&heartbeat=10'
    )
  })

  it('reports the feed as connected only while it is open', () => {
    const { hook } = feed()
    expect(hook.result.current.connected).toBe(false)

    act(() => last().open())
    expect(hook.result.current.connected).toBe(true)

    act(() => last().close())
    expect(hook.result.current.connected).toBe(false)

    act(() => vi.advanceTimersByTime(1000))
    expect(hook.result.current.connected).toBe(false)
    act(() => last().open())
    expect(hook.result.current.connected).toBe(true)
  })

  it('backs off between attempts that fail, and starts over once one opens', () => {
    feed()
    act(() => last().close())
    act(() => vi.advanceTimersByTime(1000))
    expect(FakeSocket.all).toHaveLength(2)
    act(() => last().close())
    act(() => vi.advanceTimersByTime(1999))
    expect(FakeSocket.all).toHaveLength(2)
    act(() => vi.advanceTimersByTime(1))
    expect(FakeSocket.all).toHaveLength(3)

    act(() => last().open())
    act(() => last().close())
    act(() => vi.advanceTimersByTime(1000))
    expect(FakeSocket.all).toHaveLength(4)
  })

  it('does not carry an open feed over to the next session, even for a render', () => {
    const { hook, connectedTo } = feed()
    act(() => last().open())
    hook.rerender({ id: 's2' })
    expect([...connectedTo]).toEqual(['s1'])

    act(() => last().open())
    expect([...connectedTo]).toEqual(['s1', 's2'])
  })

  it('reports a disconnect only once an open feed has closed', () => {
    const { hook } = feed()
    expect(hook.result.current.disconnected).toBe(false)

    act(() => last().open())
    act(() => last().close())
    expect(hook.result.current.disconnected).toBe(true)

    act(() => vi.advanceTimersByTime(1000))
    expect(hook.result.current.disconnected).toBe(true)
    act(() => last().open())
    expect(hook.result.current.disconnected).toBe(false)
  })

  it('does not carry a disconnect over to the next session', () => {
    const { hook } = feed()
    act(() => last().close())
    expect(hook.result.current.disconnected).toBe(true)
    hook.rerender({ id: 's2' })
    expect(hook.result.current.disconnected).toBe(false)
  })

  it('applies a burst of frames in order, in one render on the next animation frame', () => {
    const { seen, renders } = feed()
    act(() => last().open())
    act(() => {
      for (const seq of [1, 2, 3]) {
        last().message(frame(seq))
      }
    })
    expect(seen).toEqual([])

    const before = renders()
    act(() => vi.advanceTimersToNextFrame())
    expect(seen).toEqual([1, 2, 3])
    expect(renders() - before).toBe(1)
  })

  it('applies the frames it held before a dropped feed resumes', () => {
    const { seen } = feed()
    act(() => {
      last().open()
      last().message(frame(4))
      last().message(frame(5))
    })
    act(() => last().close())
    expect(seen).toEqual([4, 5])

    act(() => vi.advanceTimersByTime(1000))
    expect(last().url).toContain('after=5')
  })

  it('applies a frame that is not a streaming reply at once while the host is hidden, where no animation frames run', () => {
    const { seen } = feed({ openSocket: openFakeSocket, hidden: () => true })
    act(() => {
      last().open()
      last().message(frame(1, 'tool_start'))
    })
    expect(seen).toEqual([1])
  })

  it('applies a reply streaming while the host is hidden about once a second, in one render', () => {
    const { seen, renders } = feed({
      openSocket: openFakeSocket,
      hidden: () => true,
    })
    act(() => {
      last().open()
      last().message(frame(1))
      last().message(frame(2, 'reasoning'))
    })
    act(() => vi.advanceTimersByTime(HIDDEN_STREAM_MS / 2))
    act(() => last().message(frame(3, 'tool_update')))
    act(() => vi.advanceTimersByTime(HIDDEN_STREAM_MS / 2 - 1))
    expect(seen).toEqual([])

    const before = renders()
    act(() => vi.advanceTimersByTime(1))
    expect(seen).toEqual([1, 2, 3])
    expect(renders() - before).toBe(1)

    act(() => last().message(frame(4)))
    act(() => vi.advanceTimersByTime(HIDDEN_STREAM_MS - 1))
    expect(seen).toEqual([1, 2, 3])
    act(() => vi.advanceTimersByTime(1))
    expect(seen).toEqual([1, 2, 3, 4])
  })

  it.each(['done', 'error', 'approval_request', 'state', 'notice'])(
    'applies the %s frame at once while the host is hidden, after the streamed frames it held',
    type => {
      const { seen } = feed({ openSocket: openFakeSocket, hidden: () => true })
      act(() => {
        last().open()
        last().message(frame(1))
        last().message(frame(2))
        last().message(frame(3, type))
      })
      expect(seen).toEqual([1, 2, 3])

      act(() => vi.advanceTimersByTime(HIDDEN_STREAM_MS))
      expect(seen).toEqual([1, 2, 3])
    }
  )

  it('applies what streamed while the host was hidden as soon as it is shown', () => {
    let hidden = true
    const shown = new Set<() => void>()
    const { hook, seen } = feed({
      openSocket: openFakeSocket,
      hidden: () => hidden,
      whenShown: show => {
        shown.add(show)
        return () => shown.delete(show)
      },
    })
    act(() => {
      last().open()
      last().message(frame(1))
      last().message(frame(2))
    })
    hidden = false
    act(() => {
      for (const show of shown) {
        show()
      }
    })
    expect(seen).toEqual([1, 2])

    hook.unmount()
    expect(shown.size).toBe(0)
  })

  it('applies a reply held while the host is hidden before a dropped feed resumes', () => {
    const { seen } = feed({ openSocket: openFakeSocket, hidden: () => true })
    act(() => {
      last().open()
      last().message(frame(4))
      last().message(frame(5))
    })
    act(() => last().close())
    expect(seen).toEqual([4, 5])

    act(() => vi.advanceTimersByTime(1000))
    expect(last().url).toContain('after=5')
  })

  it('drops frames held for a session the reader has left', () => {
    const { hook, seen } = feed()
    act(() => {
      last().open()
      last().message(frame(1))
    })
    hook.rerender({ id: 's2' })
    act(() => vi.advanceTimersToNextFrame())
    expect(seen).toEqual([])
  })

  it('skips a frame that is not JSON', () => {
    const { seen } = feed({ openSocket: openFakeSocket, hidden: () => true })
    act(() => {
      last().open()
      last().message('not json')
      last().message(frame(2, 'done'))
    })
    expect(seen).toEqual([2])
  })

  it('waits for a socket the host opens asynchronously, and closes one that arrives after the reader left', async () => {
    const opened: (() => void)[] = []
    const { hook } = feed({
      openSocket: path =>
        new Promise(resolve =>
          opened.push(() => resolve(openFakeSocket(path)))
        ),
    })
    expect(FakeSocket.all).toHaveLength(0)
    await act(async () => opened[0]?.())
    act(() => last().open())
    expect(hook.result.current.connected).toBe(true)

    hook.rerender({ id: 's2' })
    expect(last().closed).toBe(true)
    hook.unmount()
    await act(async () => opened[1]?.())
    expect(last().url).toContain('/sessions/s2/')
    expect(last().closed).toBe(true)
  })

  it('tries again when the host fails to open a socket, reporting the disconnect', async () => {
    let attempts = 0
    const { hook } = feed({
      openSocket: async path => {
        attempts += 1
        if (attempts === 1) {
          throw new Error('no token')
        }
        return openFakeSocket(path)
      },
    })
    await act(async () => {})
    expect(FakeSocket.all).toHaveLength(0)
    expect(hook.result.current.disconnected).toBe(true)
    await act(async () => vi.advanceTimersByTime(1000))
    expect(FakeSocket.all).toHaveLength(1)
  })

  it('reports a disconnect when the host cannot open a socket at all', () => {
    const { hook } = feed({
      openSocket: () => {
        throw new Error('bad address')
      },
    })
    expect(hook.result.current.disconnected).toBe(true)
  })

  it('takes a socket the host hands over already open', async () => {
    const { hook, seen } = feed({
      openSocket: async path => {
        const socket = new FakeSocket(path)
        socket.open()
        return socket as unknown as WebSocket
      },
      hidden: () => true,
    })
    await act(async () => {})
    expect(hook.result.current.connected).toBe(true)
    act(() => last().message(frame(1, 'done')))
    expect(seen).toEqual([1])
  })

  it('tries again when the host hands over a socket already closed', async () => {
    const { hook } = feed({
      openSocket: async path => {
        const socket = new FakeSocket(path)
        socket.close()
        return socket as unknown as WebSocket
      },
    })
    await act(async () => {})
    expect(hook.result.current.disconnected).toBe(true)
    await act(async () => vi.advanceTimersByTime(1000))
    expect(FakeSocket.all).toHaveLength(2)
  })

  it('stays closed without a way to open sockets', () => {
    const { hook } = feed({})
    expect(FakeSocket.all).toHaveLength(0)
    expect(hook.result.current).toEqual({
      connected: false,
      disconnected: false,
    })
  })
})

describe('useMachines', () => {
  const lostMachine = {
    kind: 'local',
    owner: 'carol',
    status: 'unreachable',
    error: 'Machine is not connected',
    claudeCodeAllowed: false,
  } satisfies Partial<Machine>

  beforeEach(() => {
    FakeSocket.all = []
  })

  function listing() {
    const { client } = fakeApi(() => ({
      body: {
        machines: [
          { ...lostMachine, id: 'm1', name: 'mbp' },
          { ...lostMachine, id: 'm2', name: 'gpu' },
        ],
        sessions: [],
      },
    }))
    const api = createPwCodeApi(client, { openSocket: openFakeSocket })
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache }}>{children}</SWRConfig>
    )
    const feed = renderHook(() =>
      api.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    const machines = renderHook(() => api.useMachines(), { wrapper })
    const statuses = () => machines.result.current.map(m => m.status)
    return { feed, machines, statuses }
  }

  it('counts a machine the listing lost as connected while a session feed to it is open', async () => {
    const { machines, statuses } = listing()
    await waitFor(() =>
      expect(statuses()).toEqual(['unreachable', 'unreachable'])
    )

    act(() => last().open())
    expect(statuses()).toEqual(['connected', 'unreachable'])
    expect(machines.result.current[0]).not.toHaveProperty('error')

    act(() => last().close())
    expect(statuses()).toEqual(['unreachable', 'unreachable'])
  })

  it('goes by the listing again once the reader leaves the session', async () => {
    const { feed, statuses } = listing()
    await waitFor(() => expect(statuses()).toHaveLength(2))
    act(() => last().open())
    expect(statuses()).toEqual(['connected', 'unreachable'])

    feed.unmount()
    expect(statuses()).toEqual(['unreachable', 'unreachable'])
  })

  // As the reader switches between two sessions on one machine.
  it('draws nothing again as feeds to a machine the listing shows connected open and close', async () => {
    const { client } = fakeApi(() => ({
      body: {
        machines: [
          { ...lostMachine, id: 'm1', name: 'mbp', status: 'connected' },
        ],
        sessions: [],
      },
    }))
    const api = createPwCodeApi(client, { openSocket: openFakeSocket })
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache }}>{children}</SWRConfig>
    )
    let renders = 0
    const machines = renderHook(
      () => {
        renders++
        return api.useMachines()
      },
      { wrapper }
    )
    await waitFor(() => expect(machines.result.current).toHaveLength(1))
    const drawn = renders
    const shown = machines.result.current

    const feed = renderHook(() =>
      api.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    act(() => last().open())
    feed.unmount()

    expect(renders).toBe(drawn)
    expect(machines.result.current).toBe(shown)
  })

  it('counts a machine as connected when the listing loses it after its feed opened', async () => {
    let status = 'connected'
    const { client } = fakeApi(() => ({
      body: {
        machines: [{ ...lostMachine, id: 'm1', name: 'mbp', status }],
        sessions: [],
      },
    }))
    const api = createPwCodeApi(client, { openSocket: openFakeSocket })
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache }}>{children}</SWRConfig>
    )
    const page = renderHook(
      () => ({
        machines: api.useMachines(),
        listing: api.useSessions(),
      }),
      { wrapper }
    )
    const statuses = () => page.result.current.machines.map(m => m.status)
    await waitFor(() => expect(statuses()).toEqual(['connected']))
    const feed = renderHook(() =>
      api.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    act(() => last().open())

    status = 'unreachable'
    await act(() => page.result.current.listing.mutate())
    expect(statuses()).toEqual(['connected'])

    feed.unmount()
    expect(statuses()).toEqual(['unreachable'])
  })
})

describe('reachedByFeed', () => {
  const machines = [
    { id: 'm1', status: 'connected' },
    { id: 'm2', status: 'no_daemon', error: 'nothing is listening' },
  ] as Machine[]

  it('keeps the list as it is when the listing lost no machine a feed is open to', () => {
    expect(reachedByFeed(machines, new Set(['m1']))).toBe(machines)
    expect(reachedByFeed(machines, new Set())).toBe(machines)
  })

  it('counts only the machines a feed is open to as connected', () => {
    expect(reachedByFeed(machines, new Set(['m2']))).toEqual([
      { id: 'm1', status: 'connected' },
      { id: 'm2', status: 'connected' },
    ])
  })
})

describe('changesSubagents', () => {
  it.each([
    ['subagent_start', true],
    ['subagent_dismissed', true],
    ['approval_resolved', true],
    ['done', true],
    ['chunk', false],
    ['tool_call', false],
  ])('%s: %s', (type, changes) => {
    expect(
      changesSubagents({ seq: 1, type } as Schemas['AgentStreamEvent'])
    ).toBe(changes)
  })
})

// A link that goes silent closes nothing: the browser reports the socket open
// for minutes, and a page is shown no ping. The platform's heartbeat is what a
// feed can miss.
describe('a feed on a link that went silent', () => {
  beforeEach(() => {
    FakeSocket.all = []
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  const heartbeat = JSON.stringify({ type: 'heartbeat', seq: 0 })

  it('takes a heartbeat as no event', () => {
    const { hook, seen, renders } = feed()
    act(() => last().open())
    const rendered = renders()
    act(() => last().message(heartbeat))
    act(() => vi.advanceTimersByTime(100))
    expect(seen).toEqual([])
    expect(renders()).toBe(rendered)
    expect(hook.result.current.connected).toBe(true)
  })

  /** A feed that opened, heard frame 3 and a heartbeat, and then nothing. */
  function silentFeed() {
    const fed = feed()
    const silent = last()
    act(() => silent.open())
    act(() => silent.message(frame(3)))
    act(() => vi.advanceTimersByTime(10_000))
    act(() => silent.message(heartbeat))
    act(() => vi.advanceTimersByTime(24_999))
    expect(fed.hook.result.current.connected).toBe(true)
    act(() => vi.advanceTimersByTime(1))
    return { ...fed, silent }
  }

  it('reads a feed that says nothing after a heartbeat as disconnected, and resumes on another', () => {
    const { hook, silent } = silentFeed()
    expect(hook.result.current).toEqual({
      connected: false,
      disconnected: true,
    })
    expect(FakeSocket.all).toHaveLength(2)
    expect(last().url).toBe(
      '/ws/code/machines/m1/sessions/s1/events?after=3&heartbeat=10'
    )

    act(() => last().open())
    expect(hook.result.current).toEqual({
      connected: true,
      disconnected: false,
    })
    expect(silent.closed).toBe(true)
    act(() => silent.message(frame(4)))
    expect(FakeSocket.all).toHaveLength(2)
  })

  // A browser opens one socket to a host at a time. Behind another's attempt
  // that hangs, the new socket can wait for longer than the old one's link
  // takes to return.
  it('takes the silent feed back when it speaks before another opens', () => {
    const { hook, seen, silent } = silentFeed()
    const tried = last()
    expect(silent.closed).toBe(false)

    act(() => silent.message(frame(4)))
    act(() => vi.advanceTimersByTime(100))
    expect(hook.result.current).toEqual({
      connected: true,
      disconnected: false,
    })
    expect(seen).toEqual([3, 4])
    expect(tried.closed).toBe(true)
    act(() => tried.open())
    act(() => vi.advanceTimersByTime(20_000))
    expect(FakeSocket.all).toHaveLength(2)

    act(() => vi.advanceTimersByTime(5000))
    expect(hook.result.current.connected).toBe(false)
    expect(FakeSocket.all).toHaveLength(3)
  })

  it('counts any frame as a sign of life', () => {
    const { hook } = feed()
    act(() => last().open())
    act(() => last().message(heartbeat))
    for (const seq of [1, 2, 3]) {
      act(() => vi.advanceTimersByTime(20_000))
      act(() => last().message(frame(seq)))
    }
    expect(hook.result.current.connected).toBe(true)
    act(() => vi.advanceTimersByTime(25_000))
    expect(hook.result.current.connected).toBe(false)
  })

  // A platform that predates the heartbeat sends none, and a quiet session's feed says nothing for hours.
  it('never times a feed that has sent no heartbeat', () => {
    const { hook } = feed()
    act(() => last().open())
    act(() => last().message(frame(1)))
    act(() => vi.advanceTimersByTime(3_600_000))
    expect(hook.result.current.connected).toBe(true)
    expect(FakeSocket.all).toHaveLength(1)
  })

  // What a feed catches up on comes ahead of its first heartbeat. Timed from
  // its opening, a frame a slow link takes long to carry would be cut off, and
  // the socket opened in its place sent the same frame again.
  it('does not time a feed before its own first heartbeat', () => {
    const { hook } = feed()
    act(() => last().open())
    act(() => last().message(heartbeat))
    act(() => vi.advanceTimersByTime(25_000))
    act(() => vi.advanceTimersByTime(1000))
    act(() => last().open())
    act(() => last().message(frame(1)))
    act(() => vi.advanceTimersByTime(600_000))
    expect(hook.result.current.connected).toBe(true)
    expect(FakeSocket.all).toHaveLength(2)
  })

  it('stops timing a feed that closed', () => {
    const { hook } = feed()
    act(() => last().open())
    act(() => last().message(heartbeat))
    act(() => last().close())
    act(() => vi.advanceTimersByTime(1000))
    act(() => last().open())
    act(() => vi.advanceTimersByTime(25_000))
    expect(hook.result.current.connected).toBe(true)
    expect(FakeSocket.all).toHaveLength(2)
  })

  // On a silent link an attempt hangs for minutes too, and holds up the one
  // that would open once the link is back.
  it('gives up on an attempt that has not opened in twenty seconds, and tries again at once', () => {
    const { hook } = feed()
    const hung = last()
    act(() => vi.advanceTimersByTime(19_999))
    expect(FakeSocket.all).toHaveLength(1)
    act(() => vi.advanceTimersByTime(1))
    expect(hung.closed).toBe(true)
    expect(FakeSocket.all).toHaveLength(2)
    expect(hook.result.current).toEqual({
      connected: false,
      disconnected: true,
    })

    act(() => vi.advanceTimersByTime(20_000))
    expect(FakeSocket.all).toHaveLength(3)
    act(() => last().open())
    act(() => vi.advanceTimersByTime(600_000))
    expect(hook.result.current.connected).toBe(true)
    expect(FakeSocket.all).toHaveLength(3)
  })

  it('closes a socket its host hands over after the attempt was given up', async () => {
    const handed: ((ws: WebSocket) => void)[] = []
    const { hook } = feed({
      openSocket: () => new Promise<WebSocket>(resolve => handed.push(resolve)),
    })
    await act(() => vi.advanceTimersByTimeAsync(20_000))
    expect(handed).toHaveLength(2)

    const late = new FakeSocket('late')
    await act(async () => handed[0]?.(late as unknown as WebSocket))
    expect(late.closed).toBe(true)
    act(() => late.open())
    expect(hook.result.current.connected).toBe(false)

    const current = new FakeSocket('current')
    await act(async () => handed[1]?.(current as unknown as WebSocket))
    act(() => current.open())
    expect(hook.result.current.connected).toBe(true)
  })
})

// The wait between tries reaches half a minute, which a reader whose
// connection is back would otherwise sit through.
describe('a feed waiting to try again', () => {
  beforeEach(() => {
    FakeSocket.all = []
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  const listing = (id: string, status: string) => ({ id, status }) as Machine

  /** A feed that opened, dropped, and has failed until its wait is the longest. */
  function waitingFeed() {
    const feeds = sessionEvents({ openSocket: openFakeSocket })
    const hook = renderHook(() =>
      feeds.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    act(() => last().open())
    for (const wait of [1000, 2000, 4000, 8000, 16_000]) {
      act(() => last().close())
      act(() => vi.advanceTimersByTime(wait))
    }
    act(() => last().close())
    return { feeds, hook, tried: FakeSocket.all.length }
  }

  it('tries at once when the listing shows its machine connected, and backs off from the start again', () => {
    const { feeds, tried } = waitingFeed()
    act(() => vi.advanceTimersByTime(5000))
    expect(FakeSocket.all).toHaveLength(tried)

    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(tried + 1)
    // The wait it was in does not try a second time.
    act(() => last().open())
    act(() => vi.advanceTimersByTime(30_000))
    expect(FakeSocket.all).toHaveLength(tried + 1)

    act(() => last().close())
    act(() => vi.advanceTimersByTime(1000))
    expect(FakeSocket.all).toHaveLength(tried + 2)
  })

  // The listing answers every five seconds: a feed that cannot open while it
  // does, behind a proxy that blocks sockets say, would be tried as often.
  it('tries at once only once for each time it drops', () => {
    const { feeds, tried } = waitingFeed()
    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(tried + 1)

    let wait = 1000
    for (let again = 2; again <= 6; again++) {
      act(() => last().close())
      act(() => feeds.listed([listing('m1', 'connected')]))
      act(() => vi.advanceTimersByTime(wait - 1))
      expect(FakeSocket.all).toHaveLength(tried + again - 1)
      act(() => vi.advanceTimersByTime(1))
      expect(FakeSocket.all).toHaveLength(tried + again)
      wait *= 2
    }

    act(() => last().open())
    act(() => last().close())
    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(tried + 7)
  })

  it('keeps waiting while the listing shows its machine down, or lists only others', () => {
    const { feeds, tried } = waitingFeed()
    act(() =>
      feeds.listed([listing('m1', 'unreachable'), listing('m2', 'connected')])
    )
    act(() => feeds.listed([]))
    expect(FakeSocket.all).toHaveLength(tried)
    act(() => vi.advanceTimersByTime(30_000))
    expect(FakeSocket.all).toHaveLength(tried + 1)
  })

  it('leaves alone a feed that is open or on its way', () => {
    const feeds = sessionEvents({ openSocket: openFakeSocket })
    renderHook(() =>
      feeds.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(1)
    act(() => last().open())
    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(1)
    expect(last().closed).toBe(false)
  })

  it('is forgotten once its session is left', () => {
    const { feeds, hook, tried } = waitingFeed()
    hook.unmount()
    act(() => feeds.listed([listing('m1', 'connected')]))
    expect(FakeSocket.all).toHaveLength(tried)
  })
})
