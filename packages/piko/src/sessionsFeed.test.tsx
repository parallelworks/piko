// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi } from '../test/fakeApi'
import {
  FakeSocket,
  feedSockets,
  listingSockets,
  openFakeSocket,
} from '../test/fakeSocket'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { SESSIONS_FEED_PATH } from './sessionsFeed'

type Listing = Schemas['AgentSessionsResponse']

const asked: Listing = { machines: [], sessions: [] }
const sent: Listing = {
  machines: [
    {
      id: 'm1',
      name: 'mbp',
      kind: 'local',
      owner: 'carol',
      status: 'connected',
      claudeCodeAllowed: false,
    },
  ],
  sessions: [],
}

const frame = (listing: Listing) =>
  JSON.stringify({ type: 'sessions', listing })
const heartbeat = JSON.stringify({ type: 'heartbeat', seq: 0 })
const asks = (calls: Call[]) =>
  calls.filter(c => c.path === '/api/code/sessions').length
const socket = (n = 0) => listingSockets()[n] as FakeSocket

describe('the sessions listing over a socket', () => {
  let outOfSight = false
  beforeEach(() => {
    FakeSocket.all = []
    outOfSight = false
    vi.useFakeTimers()
  })
  afterEach(() => vi.useRealTimers())

  function page({ sockets = true } = {}) {
    const { client, calls } = fakeApi(() => ({ body: asked }))
    const api = createPwCodeApi(client, {
      openSocket: sockets ? openFakeSocket : undefined,
      hidden: () => outOfSight,
    })
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache, dedupingInterval: 0 }}>
        {children}
      </SWRConfig>
    )
    // Read while rendering: SWR re-renders only for what a render reads.
    const read = () => renderHook(() => api.useSessions().data, { wrapper })
    return { api, calls, read, wrapper }
  }

  it('opens one socket for the listing, and shows what it sends without asking', async () => {
    const { calls, read } = page()
    const { result } = read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(result.current).toEqual(asked)
    expect(listingSockets().map(s => s.url)).toEqual([SESSIONS_FEED_PATH])

    act(() => socket().open())
    act(() => socket().message(frame(sent)))
    expect(result.current).toEqual(sent)
    expect(asks(calls)).toBe(1)
  })

  it('takes a frame of another kind as no listing', async () => {
    const { calls, read } = page()
    const { result } = read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => socket().open())
    act(() =>
      socket().message(JSON.stringify({ type: 'notice', listing: sent }))
    )
    expect(result.current).toEqual(asked)

    await act(() => vi.advanceTimersByTimeAsync(11_000))
    expect(asks(calls)).toBeGreaterThanOrEqual(3)
  })

  it('is not asked for while the socket sends it, and is again once the socket closes', async () => {
    const { calls, read } = page()
    read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => socket().open())
    act(() => socket().message(frame(sent)))

    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asks(calls)).toBe(1)

    act(() => socket().close())
    await act(() => vi.advanceTimersByTimeAsync(16_000))
    expect(asks(calls)).toBeGreaterThanOrEqual(3)
  })

  it('is asked for until a socket that opened has sent it', async () => {
    const { calls, read } = page()
    read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => socket().open())

    await act(() => vi.advanceTimersByTimeAsync(16_000))
    expect(asks(calls)).toBeGreaterThanOrEqual(3)
  })

  it('is asked for while its socket says nothing, and not once that socket carries on', async () => {
    const { calls, read } = page()
    read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => socket().open())
    act(() => socket().message(heartbeat))
    act(() => socket().message(frame(sent)))

    // Nothing for long enough that the socket is taken for silent.
    await act(() => vi.advanceTimersByTimeAsync(41_000))
    const whileSilent = asks(calls)
    expect(whileSilent).toBeGreaterThanOrEqual(3)
    expect(listingSockets().length).toBeGreaterThan(1)

    act(() => socket().message(heartbeat))
    await act(() => vi.advanceTimersByTimeAsync(20_000))
    expect(asks(calls)).toBeLessThanOrEqual(whileSilent + 1)
  })

  it('has every hook that reads the listing share the socket, which closes when the last leaves', async () => {
    const { api, read, wrapper } = page()
    const first = read()
    const second = renderHook(() => api.useMachines(), { wrapper })
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => socket().open())
    act(() => socket().message(frame(sent)))
    expect(listingSockets()).toHaveLength(1)
    expect(second.result.current.map(m => m.id)).toEqual(['m1'])

    first.unmount()
    await act(() => vi.advanceTimersByTimeAsync(0))
    expect(socket().closed).toBe(false)

    second.unmount()
    await act(() => vi.advanceTimersByTimeAsync(0))
    expect(socket().closed).toBe(true)
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(listingSockets()).toHaveLength(1)
  })

  it('has a session feed that waits to try a machine the socket shows connected try at once', async () => {
    const { api, read } = page()
    read()
    renderHook(() =>
      api.useSessionEvents(
        'm1',
        's1',
        () => 0,
        () => {}
      )
    )
    await act(() => vi.advanceTimersByTimeAsync(100))
    act(() => feedSockets()[0]?.open())
    act(() => feedSockets()[0]?.close())
    expect(feedSockets()).toHaveLength(1)

    act(() => socket().open())
    act(() => socket().message(frame(sent)))
    expect(feedSockets()).toHaveLength(2)
  })

  it('tries a socket that waits to open again as soon as the listing answers', async () => {
    const { read } = page()
    read()
    await act(() => vi.advanceTimersByTimeAsync(100))
    // Dropped three times running, so the next try is seconds away.
    for (let n = 0; n < 3; n++) {
      act(() => socket(n).close())
      await act(() => vi.advanceTimersByTimeAsync(2 ** n * 1000))
    }
    act(() => socket(3).close())
    expect(listingSockets()).toHaveLength(4)

    // The next poll answers within five seconds, where the socket alone would wait eight.
    await act(() => vi.advanceTimersByTimeAsync(5100))
    expect(listingSockets()).toHaveLength(5)
  })

  describe('while the page itself writes the listing', () => {
    const local: Listing = {
      machines: (sent.machines ?? []).map(m => ({ ...m, name: 'renamed' })),
      sessions: [],
    }

    /** A page whose socket sent the listing, and what holds a write of its own back. */
    async function writing() {
      const { api, calls, wrapper } = page()
      const { result } = renderHook(
        () => {
          const { data, mutate } = api.useSessions()
          return { data, mutate }
        },
        { wrapper }
      )
      await act(() => vi.advanceTimersByTimeAsync(100))
      act(() => socket().open())
      act(() => socket().message(frame(sent)))
      /** Starts a write that lands when the returned call is made. */
      const write = () => {
        let land: () => void = () => {}
        const held = new Promise<Listing>(resolve => {
          land = () => resolve(local)
        })
        let done: Promise<unknown> = Promise.resolve()
        act(() => {
          done = result.current.mutate(held, { revalidate: false })
        })
        return async () => {
          await act(async () => {
            land()
            await done
          })
        }
      }
      return { calls, result, write }
    }

    it('leaves its socket, which a listing sent before the write would come over, and is asked for', async () => {
      const { calls, result, write } = await writing()
      const before = asks(calls)
      const land = write()
      expect(socket().closed).toBe(true)
      act(() => socket().message(frame(asked)))
      expect(result.current.data).toEqual(sent)

      await act(() => vi.advanceTimersByTimeAsync(11_000))
      expect(asks(calls)).toBeGreaterThanOrEqual(before + 2)
      expect(listingSockets()).toHaveLength(1)

      await land()
      expect(result.current.data).toEqual(local)
    })

    it('opens another socket once the write has landed, and shows what that one sends', async () => {
      const { result, write } = await writing()
      await write()()
      expect(listingSockets()).toHaveLength(2)

      act(() => socket(1).open())
      act(() => socket(1).message(frame(sent)))
      expect(result.current.data).toEqual(sent)
    })

    it('opens another only once all it is writing has landed', async () => {
      const { write } = await writing()
      const first = write()
      const second = write()
      await first()
      expect(listingSockets()).toHaveLength(1)

      await second()
      expect(listingSockets()).toHaveLength(2)
    })
  })

  // Out of sight a page polls for nothing, and the platform asks every machine for a socket's listing.
  describe('out of sight', () => {
    it('leaves its socket at the next frame, and opens another when the listing answers in sight', async () => {
      const { read } = page()
      const { result } = read()
      await act(() => vi.advanceTimersByTimeAsync(100))
      act(() => socket().open())
      act(() => socket().message(frame(sent)))

      outOfSight = true
      await act(async () => socket().message(heartbeat))
      expect(socket().closed).toBe(true)
      await act(() => vi.advanceTimersByTimeAsync(60_000))
      expect(listingSockets()).toHaveLength(1)

      outOfSight = false
      await act(() => vi.advanceTimersByTimeAsync(5100))
      expect(listingSockets()).toHaveLength(2)
      act(() => socket(1).open())
      act(() => socket(1).message(frame(sent)))
      expect(result.current).toEqual(sent)
    })

    it('opens no socket for a page that starts there', async () => {
      outOfSight = true
      const { read } = page()
      read()
      await act(() => vi.advanceTimersByTimeAsync(11_000))
      expect(listingSockets()).toHaveLength(0)

      outOfSight = false
      await act(() => vi.advanceTimersByTimeAsync(5100))
      expect(listingSockets()).toHaveLength(1)
    })

    it('keeps the socket of a page that came back before its next frame', async () => {
      const { read } = page()
      read()
      await act(() => vi.advanceTimersByTimeAsync(100))
      act(() => socket().open())
      act(() => socket().message(frame(sent)))

      outOfSight = true
      await act(async () => {
        socket().message(heartbeat)
        outOfSight = false
      })
      expect(socket().closed).toBe(false)
    })
  })

  it('opens no socket for the count of waiting sessions alone, which is asked for', async () => {
    const { api, calls, wrapper } = page()
    renderHook(() => api.useWaitingSessionCount(true), { wrapper })
    await act(() => vi.advanceTimersByTimeAsync(61_000))
    expect(FakeSocket.all).toHaveLength(0)
    expect(asks(calls)).toBeGreaterThanOrEqual(2)
  })

  it('is asked for every five seconds by a host that opens no sockets', async () => {
    const { calls, read } = page({ sockets: false })
    const { result } = read()
    await act(() => vi.advanceTimersByTimeAsync(16_000))
    expect(result.current).toEqual(asked)
    expect(FakeSocket.all).toHaveLength(0)
    expect(asks(calls)).toBeGreaterThanOrEqual(3)
  })
})
