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

  it.each([{ displayName: 'Current label' }, {}])(
    "takes each account's label and sessions from the names (%j)",
    async label => {
      const { result } = renderAccounts(({ query: { namesOnly } }) => ({
        body:
          namesOnly === 'true'
            ? [{ name: 'default', sessions: ['now'], ...label }]
            : [
                {
                  ...initialAccounts[0],
                  sessions: ['earlier'],
                  displayName: 'Earlier label',
                },
              ],
      }))
      await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
      expect(result.current.catalog.accounts).toEqual([
        { ...initialAccounts[0], sessions: ['now'], ...label },
      ])
    }
  )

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

describe.each([
  {
    sessionId: undefined,
    path: `/api/code/machines/${machine}/claude-code/accounts`,
  },
  {
    sessionId: 's1',
    path: `/api/code/machines/${machine}/sessions/s1/claude-code/accounts`,
  },
])('useClaudeAccountLabel at $path', ({ sessionId, path }) => {
  it('looks up supported named accounts with a single names request and falls back to the ID', async () => {
    const { client, calls } = fakeApi(() => ({
      body: [{ name: 'work', displayName: 'Work-plan' }],
    }))
    const api = createPwCodeApi(client)
    type Label = string | null | undefined
    type LabelProps = { account: Label; enabled: boolean }
    const { result, rerender } = renderHook<Label, LabelProps>(
      ({ account, enabled }) =>
        api.useClaudeAccountLabel(machine, sessionId, account, enabled),
      { wrapper, initialProps: { account: undefined, enabled: true } }
    )
    expect(result.current).toBeUndefined()
    for (const account of [null, '', 'default']) {
      rerender({ account, enabled: true })
      expect(result.current).toBe(account)
    }
    rerender({ account: 'work', enabled: false })
    expect(result.current).toBe('work')
    expect(calls).toHaveLength(0)

    rerender({ account: 'work', enabled: true })
    expect(result.current).toBe('work')
    await waitFor(() => expect(result.current).toBe('Work-plan'))
    rerender({ account: 'missing', enabled: true })
    expect(result.current).toBe('missing')
    expect(calls).toMatchObject([
      { method: 'GET', path, query: { namesOnly: 'true' } },
    ])
  })

  describe('for a saved name that differs from the profile only in case', () => {
    const catalog: Account[] = [
      { name: 'default' },
      { name: 'work', displayName: 'Office' },
    ]
    const lookup = { namesOnly: 'true', account: 'WORK' }

    function renderLabel(
      opened: Account[],
      { account = 'WORK', names = catalog } = {}
    ) {
      const fake = fakeApi(call => ({
        body: call.query['account'] ? opened : names,
      }))
      const api = createPwCodeApi(fake.client)
      const hook = renderHook(
        () => ({
          label: api.useClaudeAccountLabel(machine, sessionId, account, true),
          rename: api.useRenameClaudeAccount(machine, sessionId),
        }),
        { wrapper }
      )
      return { ...fake, ...hook }
    }

    it('shows the label of the profile the machine says it opens, and follows a rename', async () => {
      const { result, calls, answer } = renderLabel(catalog.slice(1))
      expect(result.current.label).toBe('WORK')
      await waitFor(() => expect(result.current.label).toBe('Office'))
      expect(calls.map(c => c.path)).toEqual([path, path])
      expect(calls.map(c => c.query)).toEqual([{ namesOnly: 'true' }, lookup])

      answer(({ method }) =>
        method === 'POST' ? { status: 204 } : { status: 503 }
      )
      await act(async () => result.current.rename('work', 'Studio'))
      expect(result.current.label).toBe('Studio')
    })

    it.each([
      ['the machine says is no profile', []],
      ['a machine that predates the lookup lists in full', catalog],
      ['the machine answers with another account', [{ name: 'default' }]],
      [
        'opens a profile no longer listed',
        [{ name: 'Work', displayName: 'Earlier' }],
      ],
    ] satisfies [string, Account[]][])(
      'keeps the saved name when it %s',
      async (_reason, opened) => {
        const { result, calls } = renderLabel(opened)
        await waitFor(() => expect(calls).toHaveLength(2))
        await act(async () => {})
        expect(calls[1]?.query).toEqual(lookup)
        expect(result.current.label).toBe('WORK')
      }
    )

    it('asks nothing more when the exact name is listed or no name is close', async () => {
      const names = [...catalog, { name: 'WORK', displayName: 'Other' }]
      const exact = renderLabel([], { names })
      await waitFor(() => expect(exact.result.current.label).toBe('Other'))
      expect(exact.calls).toHaveLength(1)

      const missing = renderLabel([], { account: 'gone' })
      await waitFor(() => expect(missing.calls).toHaveLength(1))
      await act(async () => {})
      expect(missing.result.current.label).toBe('gone')
      expect(missing.calls).toHaveLength(1)
    })
  })
})

describe('useRenameClaudeAccount', () => {
  const accountsPath = `/api/code/machines/${machine}/claude-code/accounts`
  const renamePath = `${accountsPath}/work/rename`
  const sessions = ['s1', 's2']
  const account = { name: 'work', displayName: 'Old-label' }
  const models = [{ id: 'opus' }]

  it('renames on the machine and revalidates only its account catalogs', async () => {
    const renamed = { name: account.name, displayName: 'Work-plan' }
    const { client, calls, answer } = fakeApi(call => ({
      body: call.path.endsWith('/models') ? models : [account],
    }))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => ({
        host: api.useClaudeAccounts(machine, undefined, true),
        session: api.useClaudeAccounts(machine, 's1', true),
        secondSession: api.useClaudeAccounts(machine, 's2', true),
        otherMachine: api.useClaudeAccounts('other', undefined, true),
        models: api.useClaudeModels(machine, 's1', account.name, true),
        rename: api.useRenameClaudeAccount(machine, 's1'),
      }),
      { wrapper }
    )
    await waitFor(() => {
      expect(result.current.host.loadedUsage).toBe(true)
      expect(result.current.session.loadedUsage).toBe(true)
      expect(result.current.secondSession.loadedUsage).toBe(true)
      expect(result.current.otherMachine.loadedUsage).toBe(true)
      expect(result.current.models.data).toEqual(models)
    })
    const cachedModels = result.current.models.data
    calls.length = 0
    answer(({ method, query: { namesOnly } }) => {
      if (method === 'POST') {
        return { status: 204 }
      }
      return {
        body:
          namesOnly === 'true'
            ? [renamed]
            : [{ ...account, fiveHourUsedPercent: 18 }],
      }
    })

    await act(async () =>
      result.current.rename(account.name, renamed.displayName)
    )
    expect(calls[0]).toMatchObject({
      method: 'POST',
      path: renamePath,
      query: {},
      body: { displayName: renamed.displayName },
    })
    const revalidatedPaths = [
      accountsPath,
      ...sessions.map(
        id =>
          `/api/code/machines/${machine}/sessions/${id}/claude-code/accounts`
      ),
    ]
    await waitFor(() =>
      expect(calls).toHaveLength(1 + revalidatedPaths.length * 2)
    )
    const reads = calls.slice(1)
    for (const path of revalidatedPaths) {
      expect(reads).toEqual(
        expect.arrayContaining([
          expect.objectContaining({
            method: 'GET',
            path,
            query: { namesOnly: 'true' },
          }),
          expect.objectContaining({
            method: 'GET',
            path,
            query: { namesOnly: 'false', cached: 'true' },
          }),
        ])
      )
    }
    await waitFor(() => {
      for (const catalog of [
        result.current.host,
        result.current.session,
        result.current.secondSession,
      ]) {
        expect(catalog.accounts).toEqual([
          { ...renamed, fiveHourUsedPercent: 18 },
        ])
      }
    })
    expect(result.current.otherMachine.accounts).toEqual([account])
    expect(result.current.models.data).toBe(cachedModels)
  })

  it('patches inactive names and usage by exact ID and omits a reset label', async () => {
    const other = { name: 'other', displayName: 'work' }
    const named = { ...account, sessions: ['s1'] }
    const usage = { ...account, weeklyUsedPercent: 23 }
    const { client, calls } = fakeApi(({ method, query: { namesOnly } }) =>
      method === 'POST'
        ? { status: 204 }
        : { body: [namesOnly === 'true' ? named : usage, other] }
    )
    const api = createPwCodeApi(client)
    const { result, rerender } = renderHook(
      ({ enabled }) => ({
        host: api.useClaudeAccounts(machine, undefined, enabled),
        session: api.useClaudeAccounts(machine, 's1', enabled),
        rename: api.useRenameClaudeAccount(machine, undefined),
        ...useSWRConfig(),
      }),
      { wrapper, initialProps: { enabled: true } }
    )
    await waitFor(() => {
      expect(result.current.host.loadedUsage).toBe(true)
      expect(result.current.session.loadedUsage).toBe(true)
    })
    rerender({ enabled: false })
    calls.length = 0

    const checkCache = (displayName?: string) => {
      for (const id of [undefined, 's1']) {
        const route = id
          ? '/api/code/machines/{machine}/sessions/{id}/claude-code/accounts'
          : '/api/code/machines/{machine}/claude-code/accounts'
        for (const namesOnly of [true, false]) {
          const key = unstable_serialize([
            'api',
            route,
            {
              params: {
                path: id ? { machine, id } : { machine },
                query: namesOnly ? { namesOnly } : { namesOnly, cached: true },
              },
            },
          ])
          expect(result.current.cache.get(key)?.data).toStrictEqual([
            {
              name: account.name,
              ...(namesOnly ? { sessions: ['s1'] } : { weeklyUsedPercent: 23 }),
              ...(displayName === undefined ? {} : { displayName }),
            },
            other,
          ])
        }
      }
    }

    await act(async () => result.current.rename(account.name, 'WORK'))
    checkCache('WORK')
    await act(async () => result.current.rename(account.name, account.name))
    checkCache()
    expect(calls).toMatchObject([
      { method: 'POST', path: renamePath, body: { displayName: 'WORK' } },
      { method: 'POST', path: renamePath, body: { displayName: account.name } },
    ])
  })

  it('resolves before background queries finish and retains the label when revalidation fails', async () => {
    const usage = { ...account, weeklyUsedPercent: 23 }
    const { client, answer } = fakeApi(({ query: { namesOnly } }) => ({
      body: [namesOnly === 'true' ? account : usage],
    }))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => ({
        catalog: api.useClaudeAccounts(machine, 's1', true),
        label: api.useClaudeAccountLabel(machine, 's1', account.name, true),
        rename: api.useRenameClaudeAccount(machine, 's1'),
      }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    const names = Promise.withResolvers<Reply>()
    const usageReply = Promise.withResolvers<Reply>()
    answer(({ method, query: { namesOnly } }) =>
      method === 'POST'
        ? { status: 204 }
        : namesOnly === 'true'
          ? names.promise
          : usageReply.promise
    )
    const applied = vi.fn()
    await act(async () => {
      void result.current.rename(account.name, 'Work-plan').then(applied)
    })
    await waitFor(() => expect(applied).toHaveBeenCalledOnce())
    expect(result.current.label).toBe('Work-plan')
    expect(result.current.catalog.accounts).toEqual([
      { ...usage, displayName: 'Work-plan' },
    ])
    expect(result.current.catalog.refreshing).toBe(true)
    const failure = { code: 'service_unavailable' }
    await act(async () => {
      names.resolve({ status: 503, body: failure })
      usageReply.resolve({ status: 503, body: failure })
    })
    await waitFor(() => expect(result.current.catalog.refreshing).toBe(false))
    expect(result.current.catalog.error).toEqual(failure)
    expect(result.current.label).toBe('Work-plan')
    expect(result.current.catalog.accounts).toEqual([
      { ...usage, displayName: 'Work-plan' },
    ])
  })

  it.each([
    { body: { code: 'not_found' }, error: { code: 'not_found' } },
    { body: undefined, error: new Error('HTTP 404') },
  ])('leaves accounts unchanged after a refused rename (%j)', async input => {
    const { client, calls } = fakeApi(call =>
      call.method === 'POST'
        ? { status: 404, body: input.body }
        : { body: [account] }
    )
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => ({
        catalog: api.useClaudeAccounts(machine, undefined, true),
        rename: api.useRenameClaudeAccount(machine, undefined),
      }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.catalog.loadedUsage).toBe(true))
    calls.length = 0

    await act(async () => {
      await expect(result.current.rename('work', 'New label')).rejects.toEqual(
        input.error
      )
    })
    expect(calls).toHaveLength(1)
    expect(calls[0]).toMatchObject({ method: 'POST', path: renamePath })
    expect(result.current.catalog.accounts).toEqual([account])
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
