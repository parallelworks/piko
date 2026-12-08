// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { parseSync } from 'vite'
import { type Call, fakeApi } from '../test/fakeApi'
import {
  FakeSocket,
  feedSockets,
  listingSockets,
  openFakeSocket,
} from '../test/fakeSocket'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { createPwCodeSessions } from './sessionsListing'

type Listing = Schemas['AgentSessionsResponse']

const src = path.dirname(fileURLToPath(import.meta.url))

const machine = {
  id: 'm1',
  name: 'mbp',
  kind: 'local',
  owner: 'carol',
  status: 'connected',
  claudeCodeAllowed: false,
} satisfies Schemas['AgentMachine']
const asked: Listing = { machines: [], sessions: [] }
const sent: Listing = {
  machines: [machine],
  sessions: [
    {
      machineId: 'm1',
      id: 's1',
      status: 'awaiting_approval',
      name: 'n',
      preview: 'p',
      createdAt: '2026-12-07T10:00:00Z',
      updatedAt: '2026-12-07T10:05:00Z',
      workspace: '/home/carol/core',
      model: 'sonnet',
      messages: 1,
    },
  ],
}

const frame = (listing: Listing) =>
  JSON.stringify({ type: 'sessions', listing })
const asks = (calls: Call[]) =>
  calls.filter(c => c.path === '/api/code/sessions').length
const socket = () => listingSockets()[0] as FakeSocket

describe('the listing built apart from the rest of the API', () => {
  beforeEach(() => {
    FakeSocket.all = []
    vi.useFakeTimers()
  })
  afterEach(() => vi.useRealTimers())

  function page() {
    const { client, calls } = fakeApi(() => ({ body: asked }))
    const sessions = createPwCodeSessions(client, {
      openSocket: openFakeSocket,
    })
    const api = createPwCodeApi(client, {
      openSocket: openFakeSocket,
      sessions,
    })
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache, dedupingInterval: 0 }}>
        {children}
      </SWRConfig>
    )
    return { sessions, api, calls, wrapper }
  }

  it('counts the sessions waiting on the reader from what its socket sends', async () => {
    const { sessions, api, wrapper } = page()
    const count = renderHook(() => sessions.useWaitingSessionCount(true), {
      wrapper,
    })
    renderHook(() => api.useSessions().data, { wrapper })
    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(count.result.current).toBe(0)

    act(() => socket().open())
    act(() => socket().message(frame(sent)))
    expect(count.result.current).toBe(1)
  })

  it('shares its socket and its poll with the API it is handed to', async () => {
    const { sessions, api, calls, wrapper } = page()
    renderHook(() => sessions.useSessions().data, { wrapper })
    renderHook(() => api.useMachines(), { wrapper })
    renderHook(() => api.useWaitingSessionCount(true), { wrapper })
    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(listingSockets()).toHaveLength(1)

    act(() => socket().open())
    act(() => socket().message(frame(sent)))
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asks(calls)).toBe(1)
  })

  it('has a session feed that waits to try a machine the listing shows connected try at once', async () => {
    const { sessions, api, wrapper } = page()
    renderHook(() => sessions.useSessions().data, { wrapper })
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
})

/** Every module `file` loads, and the packages it takes, following static imports that are not type-only. */
function loads(file: string, found = new Set<string>()): Set<string> {
  found.add(file)
  const { module } = parseSync(file, readFileSync(path.join(src, file), 'utf8'))
  const specifiers = [
    ...module.staticImports
      .filter(({ entries }) => !entries.length || entries.some(e => !e.isType))
      .map(({ moduleRequest }) => moduleRequest.value),
    ...module.staticExports.flatMap(({ entries }) =>
      entries.flatMap(({ moduleRequest, isType }) =>
        moduleRequest && !isType ? [moduleRequest.value] : []
      )
    ),
  ]
  for (const specifier of specifiers) {
    const imported = specifier.startsWith('.')
      ? `${path.join(path.dirname(file), specifier)}.ts`
      : specifier
    if (!found.has(imported)) {
      if (specifier.startsWith('.')) {
        loads(imported, found)
      } else {
        found.add(imported)
      }
    }
  }
  return found
}

it('loads none of a session’s transcript, composer or start page', () => {
  expect([...loads('sessionsListing.ts')].sort()).toEqual([
    '@parallelworks/problem',
    'apiClient.ts',
    'heldSocket.ts',
    'keepUnchanged.ts',
    'luxon',
    'machine.ts',
    'query.ts',
    'react',
    'session.ts',
    'sessionsFeed.ts',
    'sessionsListing.ts',
    'swr',
  ])
})
