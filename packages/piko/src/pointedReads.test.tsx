// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'

type Session = Schemas['AgentSession']

const LISTING = '/api/code/sessions'
const row = (id: string, over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id,
  preview: 'p',
  createdAt: '2026-12-20T10:00:00Z',
  updatedAt: '2026-12-20T10:05:00Z',
  workspace: '/w',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})
const hanging = (call: Call) =>
  new Promise<Reply>((_, reject) => {
    call.signal.addEventListener('abort', () => reject(call.signal.reason))
  })

/** A list whose rows are `rows`, over a machine that answers each session as its row has it. */
function host(
  rows: Session[],
  answer?: (call: Call) => Reply | Promise<Reply>
) {
  const listing = { rows }
  const reply = (call: Call) =>
    call.path === LISTING
      ? { body: { machines: [], sessions: listing.rows } }
      : (answer?.(call) ?? {
          body: {
            ...listing.rows.find(r => call.path.endsWith(`/${r.id}`)),
            history: [],
          },
        })
  const { client, calls } = fakeApi(reply)
  const api = createPwCodeApi(client)
  const cache = new Map()
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig
      value={{
        provider: () => cache,
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      {children}
    </SWRConfig>
  )
  const list = renderHook(
    ({ at }: { at: Session | undefined }) => ({
      ...api.usePointedSession(at),
      sessions: api.useSessions(),
    }),
    { wrapper, initialProps: { at: undefined as Session | undefined } }
  )
  const reads = () => calls.filter(c => c.path !== LISTING)
  return {
    api,
    list,
    reads,
    listed: () =>
      waitFor(() => expect(list.result.current.sessions.data).toBeDefined()),
    /** Points at `session`, whose read the list then shows. */
    point: (session: Session) => {
      list.rerender({ at: session })
      act(() => list.result.current.point(session))
    },
    relist: async (next: Session[]) => {
      listing.rows = next
      await act(() => list.result.current.sessions.mutate())
    },
    open: (id: string) => {
      api.preloadSessionDetail('m1', id)
      return renderHook(
        () =>
          api.useSessionDetail(
            'm1',
            id,
            listing.rows.find(r => r.id === id)
          ),
        { wrapper }
      )
    },
  }
}

describe('a session read while the reader points at it', () => {
  it('shows what was read, and opens without reading it again', async () => {
    const { list, listed, point, reads, open } = host([row('s1')])
    await listed()
    point(row('s1'))
    expect(list.result.current.reading).toBe(true)
    await waitFor(() => expect(list.result.current.detail?.id).toBe('s1'))
    expect(list.result.current.reading).toBe(false)

    const page = open('s1')
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    expect(page.result.current.data?.id).toBe('s1')
    expect(reads()).toHaveLength(1)
  })

  it('opens on the read still on its way, which leaving the row no longer gives up', async () => {
    let answer = (_: Reply) => {}
    const { list, listed, point, reads, open } = host(
      [row('s1')],
      () =>
        new Promise<Reply>(resolve => {
          answer = resolve
        })
    )
    await listed()
    point(row('s1'))
    const page = open('s1')
    act(() => list.result.current.leave())
    await waitFor(() => expect(reads()).toHaveLength(1))
    expect(reads()[0]?.signal.aborted).toBe(false)
    act(() => answer({ body: { ...row('s1'), history: [] } }))
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    expect(reads()).toHaveLength(1)
  })

  it('is read again by its page for anything after the open, such as a rewind', async () => {
    const { listed, point, list, reads, open } = host([row('s1')])
    await listed()
    point(row('s1'))
    await waitFor(() => expect(list.result.current.detail).toBeDefined())
    const page = open('s1')
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    await act(() => page.result.current.mutate())
    expect(reads()).toHaveLength(2)
  })

  it('is given up once the reader leaves it or points at another', async () => {
    const { list, listed, point, reads } = host([row('s1'), row('s2')], hanging)
    await listed()
    point(row('s1'))
    await waitFor(() => expect(reads()).toHaveLength(1))
    point(row('s2'))
    await waitFor(() => expect(reads()).toHaveLength(2))
    expect(reads()[0]?.signal.aborted).toBe(true)
    expect(reads()[1]?.signal.aborted).toBe(false)
    act(() => list.result.current.leave())
    await waitFor(() => expect(reads()[1]?.signal.aborted).toBe(true))
    expect(list.result.current.reading).toBe(false)
  })

  it('is read again once its row has moved on', async () => {
    const { list, listed, point, reads, relist, open } = host([row('s1')])
    await listed()
    point(row('s1'))
    await waitFor(() => expect(list.result.current.detail).toBeDefined())
    point(row('s1'))
    expect(reads()).toHaveLength(1)

    const moved = row('s1', { messages: 2, updatedAt: '2026-12-20T11:00:00Z' })
    await relist([moved])
    const page = open('s1')
    await waitFor(() => expect(page.result.current.data?.messages).toBe(2))
    expect(reads()).toHaveLength(2)
  })

  it('is dropped by an open its row had moved past, however the row reads later', async () => {
    const { list, listed, point, reads, relist, open } = host([row('s1')])
    await listed()
    point(row('s1'))
    await waitFor(() => expect(list.result.current.detail).toBeDefined())
    await relist([row('s1', { messages: 2 })])
    const page = open('s1')
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    expect(reads()).toHaveLength(2)
    await relist([row('s1')])
    await act(() => page.result.current.mutate())
    expect(reads()).toHaveLength(3)
  })

  it('is given up when the reader points at a session that needs no read', async () => {
    const { listed, point, reads, open } = host([row('s1'), row('s2')], call =>
      call.path.endsWith('/s2')
        ? hanging(call)
        : { body: { ...row('s1'), history: [] } }
    )
    await listed()
    const page = open('s1')
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    point(row('s2'))
    await waitFor(() => expect(reads()).toHaveLength(2))
    point(row('s1'))
    await waitFor(() => expect(reads()[1]?.signal.aborted).toBe(true))
  })

  it('is read again a moment later while it runs', async () => {
    const running = row('s1', { status: 'running' })
    const { list, listed, point, reads } = host([running])
    await listed()
    point(running)
    await waitFor(() => expect(list.result.current.detail).toBeDefined())
    point(running)
    expect(reads()).toHaveLength(1)
    const readAt = list.result.current.readAt ?? 0
    vi.spyOn(Date, 'now').mockReturnValue(readAt + 11_000)
    onTestFinished(() => void vi.restoreAllMocks())
    point(running)
    // The words already there stay until the new ones arrive.
    expect(list.result.current).toMatchObject({ reading: true })
    expect(list.result.current.detail).toBeDefined()
    await waitFor(() => expect(reads()).toHaveLength(2))
  })

  it('says why it could not be read, and is read again when pointed at again', async () => {
    const { list, listed, point, reads } = host([row('s1')], () => ({
      status: 502,
      body: { message: 'unreachable' },
    }))
    await listed()
    point(row('s1'))
    await waitFor(() =>
      expect(list.result.current.error).toMatchObject({
        message: 'unreachable',
      })
    )
    point(row('s1'))
    await waitFor(() => expect(reads()).toHaveLength(2))
  })

  it('is not read while its page shows it, nor while a cached copy still holds', async () => {
    const { list, listed, point, reads, open } = host([row('s1')])
    await listed()
    const page = open('s1')
    await waitFor(() => expect(page.result.current.fresh).toBe(true))
    point(row('s1'))
    page.unmount()
    point(row('s1'))
    expect(list.result.current.detail?.id).toBe('s1')
    expect(reads()).toHaveLength(1)
  })

  it('is kept for the three pointed at last', async () => {
    const rows = ['s1', 's2', 's3', 's4'].map(id => row(id))
    const { list, listed, point, reads } = host(rows)
    await listed()
    for (const r of rows) {
      point(r)
      await waitFor(() => expect(list.result.current.detail?.id).toBe(r.id))
    }
    list.rerender({ at: rows[1] })
    expect(list.result.current.detail?.id).toBe('s2')
    list.rerender({ at: rows[0] })
    expect(list.result.current.detail).toBeUndefined()
    expect(reads()).toHaveLength(4)
  })
})
