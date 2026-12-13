// @vitest-environment jsdom
import {
  act,
  cleanup,
  render,
  renderHook,
  waitFor,
} from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig, unstable_serialize, useSWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { type ClaudeLoginEvent, claudeLoginFinished } from './claudeApi'
import { createPwCodeApi } from './createPwCodeApi'

type Account = Schemas['AgentClaudeAccount']

const machine = '0123456789abcdef01234567'
const initialAccounts: Account[] = [
  { name: 'default', fiveHourUsedPercent: 12, weeklyUsedPercent: 32 },
]
const updatedAccounts: Account[] = [
  { name: 'default', fiveHourUsedPercent: 24, weeklyUsedPercent: 36 },
  { name: 'work', fiveHourUsedPercent: 5, weeklyUsedPercent: 10 },
]

const accountsReply = (accounts: Account[]) => (call: Call) => ({
  body:
    call.query['namesOnly'] === 'true'
      ? accounts.map(({ name }) => ({ name }))
      : accounts,
})

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      {children}
    </SWRConfig>
  )
}

function Accounts({
  api,
  sessionId,
  fresh,
}: {
  api: ReturnType<typeof createPwCodeApi>
  sessionId: string | undefined
  fresh?: boolean
}) {
  api.useClaudeAccounts(machine, sessionId, true, fresh)
  return null
}

afterEach(cleanup)

describe.each([
  {
    target: 'host',
    sessionId: undefined,
    route: '/api/code/machines/{machine}/claude-code/accounts',
    path: `/api/code/machines/${machine}/claude-code/accounts`,
    pathParams: { machine },
  },
  {
    target: 'session',
    sessionId: '20261030-120000-abcdef',
    route: '/api/code/machines/{machine}/sessions/{id}/claude-code/accounts',
    path: `/api/code/machines/${machine}/sessions/20261030-120000-abcdef/claude-code/accounts`,
    pathParams: { machine, id: '20261030-120000-abcdef' },
  },
])('$target account catalog', ({ sessionId, route, path, pathParams }) => {
  // The key a host's own query hooks give the same read, so either refreshes the other.
  const usageKey = [
    'api',
    route,
    { params: { path: pathParams, query: { namesOnly: false, cached: true } } },
  ]

  function renderAccounts(answer: (call: Call) => Reply | Promise<Reply>) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      () => ({
        catalog: api.useClaudeAccounts(machine, sessionId, true),
        ...useSWRConfig(),
      }),
      { wrapper }
    )
    return { ...fake, ...hook }
  }

  it('asks for cached usage alongside names and lets names arrive first', async () => {
    const names = Promise.withResolvers<Reply>()
    const usage = Promise.withResolvers<Reply>()
    const { result, calls } = renderAccounts(call =>
      call.query['namesOnly'] === 'true' ? names.promise : usage.promise
    )

    expect(result.current.catalog.loading).toBe(true)
    expect(result.current.catalog.loadedUsage).toBe(false)
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(calls.map(c => c.query)).toEqual([
      { namesOnly: 'true' },
      { namesOnly: 'false', cached: 'true' },
    ])

    await act(async () => names.resolve({ body: [{ name: 'default' }] }))
    expect(result.current.catalog.loading).toBe(false)
    expect(result.current.catalog.loadedUsage).toBe(false)
    expect(result.current.catalog.refreshing).toBe(true)
    expect(result.current.catalog.accounts).toEqual([{ name: 'default' }])

    await act(async () => usage.resolve({ body: initialAccounts }))
    expect(result.current.catalog.accounts).toEqual(initialAccounts)
    expect(result.current.catalog.loadedUsage).toBe(true)
    expect(result.current.catalog.refreshing).toBe(false)
  })

  describe('while the daemon refreshes usage', () => {
    beforeEach(() => {
      vi.useFakeTimers()
    })
    afterEach(() => vi.useRealTimers())
    const advance = (ms: number) =>
      act(async () => {
        await vi.advanceTimersByTimeAsync(ms)
      })
    const pending = { name: 'work', refreshing: true }

    it('shows each ready row, polls only usage, and stops when all rows settle', async () => {
      const { result, calls, answer } = renderAccounts(
        accountsReply([{ name: 'default', refreshing: true }, pending])
      )
      await advance(0)
      expect(result.current.catalog.loading).toBe(false)
      expect(result.current.catalog.refreshing).toBe(true)
      expect(calls).toHaveLength(2)

      const partial = [...initialAccounts, pending]
      answer(accountsReply(partial))
      await advance(200)
      expect(result.current.catalog.accounts).toEqual(partial)
      expect(result.current.catalog.refreshing).toBe(true)
      await advance(200)
      expect(result.current.catalog.accounts).toEqual(partial)

      answer(accountsReply(updatedAccounts))
      await advance(200)
      expect(result.current.catalog.accounts).toEqual(updatedAccounts)
      expect(result.current.catalog.refreshing).toBe(false)
      await advance(1000)
      expect(calls.slice(2).map(c => c.query)).toEqual(
        Array(3).fill({ namesOnly: 'false', cached: 'true' })
      )
    })

    it('restarts polling after Refresh without forcing a second lookup', async () => {
      const { result, calls, answer } = renderAccounts(
        accountsReply(initialAccounts)
      )
      await advance(0)
      await advance(500)
      expect(calls).toHaveLength(2)
      answer(accountsReply([...initialAccounts, pending]))
      await act(async () => result.current.catalog.refresh())
      expect(result.current.catalog.refreshing).toBe(true)
      expect(result.current.catalog.accounts).toEqual([
        ...initialAccounts,
        pending,
      ])

      answer(accountsReply(updatedAccounts))
      await advance(200)
      expect(result.current.catalog.accounts).toEqual(updatedAccounts)
      expect(result.current.catalog.refreshing).toBe(false)
      expect(calls.slice(2).map(c => c.query)).toEqual([
        { namesOnly: 'true' },
        { namesOnly: 'false', cached: 'true', refresh: 'true' },
        { namesOnly: 'false', cached: 'true' },
      ])
    })

    it('does not overlap polls or keep polling after closing the panel', async () => {
      const { calls, answer, unmount } = renderAccounts(
        accountsReply([pending])
      )
      await advance(0)
      const slow = Promise.withResolvers<Reply>()
      answer(() => slow.promise)
      await advance(1000)
      expect(calls).toHaveLength(3)
      await act(async () => slow.resolve({ body: [pending] }))
      unmount()
      await advance(1000)
      expect(calls).toHaveLength(3)
    })
  })

  it("takes each account's sessions from the names, which are read more often", async () => {
    const { result } = renderAccounts(call => ({
      body:
        call.query['namesOnly'] === 'true'
          ? [{ name: 'default', sessions: ['now'] }]
          : [{ ...initialAccounts[0], sessions: ['earlier'] }],
    }))
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    expect(result.current.catalog.accounts).toEqual([
      { ...initialAccounts[0], sessions: ['now'] },
    ])
  })

  it('reads the names again when mounted fresh, however recently they were read', async () => {
    const { client, calls } = fakeApi(accountsReply(initialAccounts))
    const api = createPwCodeApi(client)
    const names = () => calls.filter(c => c.query['namesOnly'] === 'true')

    const view = render(<Accounts api={api} sessionId={sessionId} />, {
      wrapper,
    })
    await waitFor(() => expect(calls).toHaveLength(2))
    view.rerender(null)
    view.rerender(<Accounts api={api} sessionId={sessionId} fresh />)
    await waitFor(() => expect(names()).toHaveLength(2))
  })

  it('forces each explicit refresh, reloads names, and updates the ordinary usage cache', async () => {
    const { result, calls, answer } = renderAccounts(
      accountsReply(initialAccounts)
    )
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    calls.length = 0
    answer(accountsReply(updatedAccounts))

    await act(async () => result.current.catalog.refresh())
    expect(calls.map(c => c.query)).toEqual(
      expect.arrayContaining([
        { namesOnly: 'true' },
        { namesOnly: 'false', cached: 'true', refresh: 'true' },
      ])
    )
    expect(calls).toHaveLength(2)
    expect(result.current.catalog.accounts).toEqual(updatedAccounts)
    expect(
      result.current.cache.get(unstable_serialize(usageKey))?.data
    ).toEqual(updatedAccounts)

    calls.length = 0
    await act(async () => result.current.mutate(usageKey))
    expect(calls).toMatchObject([
      { path, query: { namesOnly: 'false', cached: 'true' } },
    ])
  })

  it('keeps refreshing until forced usage finishes, rejects failures, and can retry', async () => {
    const { result, answer } = renderAccounts(accountsReply(initialAccounts))
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    const response = Promise.withResolvers<Reply>()
    answer(call =>
      call.query['namesOnly'] === 'true'
        ? { body: [{ name: 'default' }] }
        : response.promise
    )
    const error = { code: 'service_unavailable' }
    const pending = { refresh: Promise.resolve() }
    await act(async () => {
      pending.refresh = result.current.catalog.refresh()
    })
    expect(result.current.catalog.refreshing).toBe(true)
    expect(result.current.catalog.loading).toBe(false)
    expect(result.current.catalog.accounts).toEqual(initialAccounts)

    await act(async () => {
      response.resolve({ status: 503, body: error })
      await expect(pending.refresh).rejects.toEqual(error)
    })
    expect(result.current.catalog.refreshing).toBe(false)
    expect(result.current.catalog.accounts).toEqual(initialAccounts)
    expect(result.current.catalog.loadedUsage).toBe(true)

    answer(accountsReply(updatedAccounts))
    await act(async () => result.current.catalog.refresh())
    expect(result.current.catalog.refreshing).toBe(false)
    expect(result.current.catalog.accounts).toEqual(updatedAccounts)
  })

  it('keeps initial usage errors visible and clears them on a successful forced refresh', async () => {
    const error = { code: 'service_unavailable' }
    const { result, answer } = renderAccounts(call =>
      call.query['namesOnly'] === 'true'
        ? { body: [{ name: 'default' }] }
        : { status: 503, body: error }
    )
    await waitFor(() => expect(result.current.catalog.error).toEqual(error))
    expect(result.current.catalog.loading).toBe(false)
    expect(result.current.catalog.loadedUsage).toBe(false)

    answer(accountsReply(updatedAccounts))
    await act(async () => result.current.catalog.refresh())
    expect(result.current.catalog.error).toBeUndefined()
    expect(result.current.catalog.loadedUsage).toBe(true)
    expect(result.current.catalog.accounts).toEqual(updatedAccounts)
  })
})

describe('useRemoveClaudeAccount', () => {
  it('drops the account from the cached lists and reloads only the names', async () => {
    const { client, calls, answer } = fakeApi(accountsReply(updatedAccounts))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => ({
        catalog: api.useClaudeAccounts(machine, undefined, true),
        remove: api.useRemoveClaudeAccount(machine, undefined),
      }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    calls.length = 0
    answer(call =>
      call.method === 'DELETE'
        ? { status: 204 }
        : accountsReply(initialAccounts)(call)
    )

    await act(async () => result.current.remove('work'))
    expect(
      calls.map(c => `${c.method} ${c.path} ${c.query['namesOnly']}`)
    ).toEqual([
      `DELETE /api/code/machines/${machine}/claude-code/accounts/work undefined`,
      `GET /api/code/machines/${machine}/claude-code/accounts true`,
    ])
    expect(result.current.catalog.accounts.map(a => a.name)).toEqual([
      'default',
    ])
  })
})

describe('useRefreshClaudeModels', () => {
  it("forces a read and puts it under both the picker's keys", async () => {
    const models = [{ id: 'opus' }]
    const { client, calls } = fakeApi(() => ({ body: models }))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => ({
        refresh: api.useRefreshClaudeModels(machine, 's1'),
        ...useSWRConfig(),
      }),
      { wrapper }
    )
    await act(async () => result.current.refresh('work'))
    expect(calls).toMatchObject([
      {
        path: `/api/code/machines/${machine}/sessions/s1/models`,
        query: { account: 'work', refresh: 'true' },
      },
    ])
    for (const refresh of [false, true]) {
      const key = [
        'api',
        '/api/code/machines/{machine}/sessions/{id}/models',
        {
          params: {
            path: { machine, id: 's1' },
            query: { account: 'work', refresh },
          },
        },
      ]
      expect(result.current.cache.get(unstable_serialize(key))?.data).toEqual(
        models
      )
    }
  })
})

describe('followClaudeLogin', () => {
  const event = (status: string, next: number): ClaudeLoginEvent =>
    ({
      login: { id: 'l1', status },
      next,
    }) as ClaudeLoginEvent

  it('reads from where the last read left off until the sign-in finishes', async () => {
    const replies = [event('running', 3), event('signed_in', 5)]
    const { client, calls } = fakeApi(() => ({ body: replies.shift() }))
    const api = createPwCodeApi(client)
    const received: number[] = []
    await api.followClaudeLogin(
      'm1',
      event('running', 0).login,
      1,
      new AbortController().signal,
      e => received.push(e.next)
    )
    expect(received).toEqual([3, 5])
    expect(calls.map(c => c.query)).toEqual([
      { after: '1', status: 'running', wait: 'false' },
      { after: '3', status: 'running', wait: 'true' },
    ])
  })

  it('reads nothing for a sign-in already finished', () => {
    expect(claudeLoginFinished('running')).toBe(false)
    expect(claudeLoginFinished('checking')).toBe(false)
    expect(claudeLoginFinished('signed_in')).toBe(true)
  })
})

describe('without AbortSignal.timeout or AbortSignal.any, as on React Native', () => {
  const native = { timeout: AbortSignal.timeout, any: AbortSignal.any }
  beforeEach(() => {
    Object.assign(AbortSignal, { timeout: undefined, any: undefined })
    vi.useFakeTimers()
  })
  afterEach(() => {
    Object.assign(AbortSignal, native)
    vi.useRealTimers()
  })

  // A machine that answers only by being given up on.
  const silent = (call: Call) =>
    new Promise<Reply>((_, reject) =>
      call.signal.addEventListener('abort', () => reject(call.signal.reason))
    )

  it('still gives up on a sign-in the machine does not answer', async () => {
    const { client, calls } = fakeApi(silent)
    const api = createPwCodeApi(client)
    const started = api.startClaudeLogin(machine, 'work', undefined, 80, 24)
    const outcome = started.then(
      () => 'answered',
      () => 'gave up'
    )
    await vi.advanceTimersByTimeAsync(29_999)
    expect(calls).toHaveLength(1)
    expect(calls[0]?.signal.aborted).toBe(false)
    await vi.advanceTimersByTimeAsync(1)
    await expect(outcome).resolves.toBe('gave up')
  })

  it('stops a read once the caller aborts it', async () => {
    const { client, calls } = fakeApi(silent)
    const api = createPwCodeApi(client)
    const stop = new AbortController()
    const following = api
      .followClaudeLogin(
        'm1',
        { id: 'l1', status: 'running' } as ClaudeLoginEvent['login'],
        0,
        stop.signal,
        () => {}
      )
      .then(
        () => 'finished',
        () => 'stopped'
      )
    await vi.advanceTimersByTimeAsync(0)
    expect(calls).toHaveLength(1)
    stop.abort()
    await expect(following).resolves.toBe('stopped')
    expect(calls[0]?.signal.aborted).toBe(true)
  })
})
