// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { DateTime } from 'luxon'
import type { ReactNode } from 'react'
import useSWR, { SWRConfig, unstable_serialize } from 'swr'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { PW_CODE_PREVIEW, pwCodeEnabled } from './accountApi'
import { createPwCodeApi, type PwCodeApiOptions } from './createPwCodeApi'
import { startModePreference, useStartModePreference } from './preferences'

function setup(
  answer: (call: Call) => Reply | Promise<Reply>,
  options: PwCodeApiOptions = {}
) {
  const fake = fakeApi(answer)
  const api = createPwCodeApi(fake.client, options)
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
  return { ...fake, api, cache, wrapper }
}

const gpt = {
  id: 'org:openai/gpt-5',
  object: 'model',
  created: 0,
  owned_by: 'org',
  tool_calling_mode: 'native',
  provider_name: 'openai',
}
const issue = {
  provider: 'OpenAI',
  provider_name: 'openai',
  status: 'unauthorized',
}

describe('usePlatformModels', () => {
  it('lists the models and the connections that cannot serve theirs, under the shared key', async () => {
    const { api, wrapper, cache, calls } = setup(() => ({
      body: { object: 'list', data: [gpt], provider_issues: [issue] },
    }))
    const { result } = renderHook(() => api.usePlatformModels(), { wrapper })
    expect(result.current).toMatchObject({ models: [], loaded: false })
    await waitFor(() => expect(result.current.loaded).toBe(true))
    expect(result.current).toMatchObject({
      models: [gpt],
      providerIssues: [issue],
      error: undefined,
    })
    expect(calls).toMatchObject([{ path: '/api/openai/v1/models' }])
    expect(
      cache.has(unstable_serialize(['api', '/api/openai/v1/models', undefined]))
    ).toBe(true)
  })

  it('counts a failed list as answered, with no models', async () => {
    const { api, wrapper } = setup(() => ({
      status: 502,
      body: { code: 'bad_gateway' },
    }))
    const { result } = renderHook(() => api.usePlatformModels(), { wrapper })
    await waitFor(() => expect(result.current.loaded).toBe(true))
    expect(result.current).toMatchObject({
      models: [],
      providerIssues: [],
      error: { code: 'bad_gateway' },
    })
  })

  it('asks for the list again on refresh', async () => {
    let listed = [gpt]
    const { api, wrapper, calls } = setup(() => ({
      body: { object: 'list', data: listed },
    }))
    const { result } = renderHook(() => api.usePlatformModels(), { wrapper })
    await waitFor(() => expect(result.current.models).toHaveLength(1))
    listed = []
    act(() => result.current.refresh())
    await waitFor(() => expect(result.current.models).toEqual([]))
    expect(calls).toHaveLength(2)
  })
})

describe('useAiConnectionUsage', () => {
  const usage = {
    plan: 'plus',
    limits: [{ id: 'primary', kind: 'rate_limit', usedPercent: 42 }],
  }

  it('requires a complete provider path and polls only while enabled', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    try {
      const { api, wrapper, calls } = setup(() => ({ body: usage }))
      const account = {
        owner: 'alice',
        name: 'home',
        org: 'lab',
        enabled: true,
      }
      const { result, rerender } = renderHook(
        ({ owner, name, enabled, org }) =>
          api.useAiConnectionUsage(owner, name, enabled, org),
        { wrapper, initialProps: { ...account, enabled: false } }
      )
      rerender({ ...account, owner: '' })
      rerender({ ...account, name: '' })
      rerender({ ...account, org: '' })
      await act(() => vi.advanceTimersByTimeAsync(60_000))
      expect(calls).toEqual([])
      rerender(account)
      expect(result.current.isLoading).toBe(true)
      await act(() => vi.advanceTimersByTimeAsync(0))
      expect(result.current.data).toEqual(usage)
      expect(calls).toMatchObject([
        {
          method: 'GET',
          path: '/api/organizations/lab/users/alice/ai-providers/home/usage',
        },
      ])
      await act(() => vi.advanceTimersByTimeAsync(60_000))
      expect(calls).toHaveLength(2)
      rerender({ ...account, enabled: false })
      await act(() => vi.advanceTimersByTimeAsync(60_000))
      expect(calls).toHaveLength(2)
    } finally {
      vi.useRealTimers()
    }
  })

  // The platform spends one of the connection's requests to answer once its own record is five minutes old.
  it('asks again only every fifteen minutes for usage a provider reports on its responses, once nothing uses the connection', async () => {
    vi.useFakeTimers()
    try {
      const observedAt = DateTime.now().toISO()
      const { api, wrapper, calls } = setup(() => ({
        body: { ...usage, observedAt },
      }))
      renderHook(() => api.useAiConnectionUsage('alice', 'mil', true, 'lab'), {
        wrapper,
      })
      await act(() => vi.advanceTimersByTimeAsync(0))
      expect(calls).toHaveLength(1)
      await act(() => vi.advanceTimersByTimeAsync(5 * 60_000))
      const recorded = calls.length
      expect(recorded).toBeGreaterThan(3)
      await act(() => vi.advanceTimersByTimeAsync(14 * 60_000))
      expect(calls).toHaveLength(recorded)
      await act(() => vi.advanceTimersByTimeAsync(2 * 60_000))
      expect(calls).toHaveLength(recorded + 1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps each account separate and refreshes cached usage on reopening', async () => {
    const { api, wrapper, answer } = setup(() => ({ body: usage }))
    const { result, rerender } = renderHook(
      owner => ({ ...api.useAiConnectionUsage(owner, 'home', true, 'lab') }),
      { wrapper, initialProps: 'alice' }
    )
    await waitFor(() => expect(result.current.data).toEqual(usage))
    answer(() => ({ body: { plan: 'pro', limits: [] } }))
    rerender('bob')
    expect(result.current.data).toBeUndefined()
    await waitFor(() => expect(result.current.data?.plan).toBe('pro'))
    const held = heldAnswers()
    answer(held.answer)
    rerender('alice')
    expect(result.current.data).toEqual(usage)
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(result.current.isValidating).toBe(true)
    await act(async () => held.release({ body: { limits: null } }))
    await waitFor(() => expect(result.current.data).toEqual({ limits: null }))
  })

  it('reports failures and allows a manual refresh', async () => {
    const { api, wrapper, answer } = setup(() => ({
      status: 502,
      body: { code: 'bad_gateway' },
    }))
    const { result } = renderHook(
      () => api.useAiConnectionUsage('alice', 'home', true, 'lab'),
      { wrapper }
    )
    await waitFor(() => expect(result.current.error?.code).toBe('bad_gateway'))
    answer(() => ({ body: usage }))
    await act(async () => {
      await result.current.mutate()
    })
    expect(result.current.data).toEqual(usage)
    expect(result.current.error).toBeUndefined()
  })
})

describe('useAllocations', () => {
  it('reads nothing until asked to', async () => {
    const { api, wrapper, calls } = setup(() => ({ body: [] }))
    renderHook(() => api.useAllocations(false), { wrapper })
    await act(async () => {})
    expect(calls).toEqual([])
  })
})

describe('pwCodeEnabled', () => {
  it('recognizes the legacy preview', () => {
    expect(PW_CODE_PREVIEW).toBe('agents')
    expect(pwCodeEnabled([{ preview: 'agents' }])).toBe(true)
    expect(pwCodeEnabled([{ preview: 'notebooks' }])).toBe(false)
    expect(pwCodeEnabled(null)).toBe(false)
  })
})

describe('usePwCodeEnabled', () => {
  it('is unknown until the previews load, then on with a platform-wide preview', async () => {
    const { api, wrapper } = setup(() => ({
      body: [
        { preview: 'notebooks', platform: false },
        { preview: 'agents', platform: true },
      ],
    }))
    const { result } = renderHook(() => api.usePwCodeEnabled(), { wrapper })
    expect(result.current).toBeUndefined()
    await waitFor(() => expect(result.current).toBe(true))
  })

  it('reports false when the legacy preview is absent', async () => {
    const { api, wrapper } = setup(() => ({ body: null }))
    const { result } = renderHook(() => api.usePwCodeEnabled(), { wrapper })
    await waitFor(() => expect(result.current).toBe(false))
  })

  it('shares the list a host keys by its path, so turning the preview on there shows here', async () => {
    let previews = [{ preview: 'notebooks', platform: false }]
    const { api, wrapper, cache, client } = setup(() => ({ body: previews }))
    const { result } = renderHook(
      () => ({
        enabled: api.usePwCodeEnabled(),
        host: useSWR(
          '/api/previews',
          async () => (await client.GET('/api/previews')).data
        ),
      }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.enabled).toBe(false))
    expect(cache.has('/api/previews')).toBe(true)
    previews = [...previews, { preview: 'agents', platform: false }]
    await act(async () => {
      await result.current.host.mutate()
    })
    expect(result.current.enabled).toBe(true)
  })
})

describe('usePreference', () => {
  function account(preferences: Record<string, unknown>) {
    const saved = { ...preferences }
    return (call: Call): Reply => {
      if (call.method === 'PATCH') {
        Object.assign(
          saved,
          (call.body as { preferences: Record<string, unknown> }).preferences
        )
      }
      return { body: { preferences: saved } }
    }
  }

  it('reads the value saved in the account, under the key a host reads it with', async () => {
    const { api, wrapper, cache } = setup(
      account({ 'agents:startMode': 'read-only' })
    )
    const { result } = renderHook(
      () => api.usePreference('agents:startMode', 'auto'),
      { wrapper }
    )
    expect(result.current[0]).toBe('auto')
    await waitFor(() => expect(result.current[0]).toBe('read-only'))
    expect(
      cache.has(unstable_serialize(['api', '/api/user/preferences', {}]))
    ).toBe(true)
  })

  it('reads and saves a dotted key with a colon, as the account requires', async () => {
    const { api, wrapper, calls } = setup(
      account({ 'aiChat:model': 'org:acme/a' })
    )
    const { result } = renderHook(
      () => api.usePreference<string | null>('aiChat.model', null),
      { wrapper }
    )
    await waitFor(() => expect(result.current[0]).toBe('org:acme/a'))
    act(() => result.current[1]('org:acme/b'))
    await waitFor(() =>
      expect(calls.filter(c => c.method === 'PATCH')).toMatchObject([
        { body: { preferences: { 'aiChat:model': 'org:acme/b' } } },
      ])
    )
  })

  it('shows a change at once and saves changes made together in one request', async () => {
    const { api, wrapper, calls } = setup(
      account({ 'agents:startAccount': { m0: 'old' } })
    )
    const { result } = renderHook(
      () => ({
        mode: api.usePreference('agents:startMode', 'auto'),
        accounts: api.usePreference<Record<string, string>>(
          'agents:startAccount',
          {}
        ),
      }),
      { wrapper }
    )
    await waitFor(() =>
      expect(result.current.accounts[0]).toEqual({ m0: 'old' })
    )
    act(() => {
      result.current.mode[1]('read-only')
      result.current.accounts[1](previous => ({ ...previous, m1: 'work' }))
      result.current.accounts[1](previous => ({ ...previous, m2: 'home' }))
    })
    const accounts = { m0: 'old', m1: 'work', m2: 'home' }
    expect(result.current.mode[0]).toBe('read-only')
    expect(result.current.accounts[0]).toEqual(accounts)
    await waitFor(() =>
      expect(calls.filter(c => c.method === 'PATCH')).toHaveLength(1)
    )
    expect(calls.filter(c => c.method === 'PATCH')).toMatchObject([
      {
        path: '/api/user/preferences',
        body: {
          preferences: {
            'agents:startMode': 'read-only',
            'agents:startAccount': accounts,
          },
        },
      },
    ])
  })

  it('keeps a change made while an earlier one is saving, and saves it next', async () => {
    const held = heldAnswers()
    const respond = account({})
    const { api, wrapper, calls } = setup(call =>
      call.method === 'PATCH'
        ? held.answer().then(() => respond(call))
        : respond(call)
    )
    const { result } = renderHook(
      () => api.usePreference('agents:startEffort', ''),
      { wrapper }
    )
    await waitFor(() => expect(calls).toHaveLength(1))
    act(() => result.current[1]('high'))
    await waitFor(() => expect(held.held).toHaveLength(1))
    act(() => result.current[1]('low'))
    await act(async () => held.release({}))
    await waitFor(() => expect(held.held).toHaveLength(1))
    expect(result.current[0]).toBe('low')
    await act(async () => held.release({}))
    await waitFor(() =>
      expect(calls.filter(c => c.method === 'PATCH').map(c => c.body)).toEqual([
        { preferences: { 'agents:startEffort': 'high' } },
        { preferences: { 'agents:startEffort': 'low' } },
      ])
    )
    expect(result.current[0]).toBe('low')
  })

  it('reports a refused save and shows the saved value again', async () => {
    const onPreferenceError = vi.fn()
    const { api, wrapper, calls } = setup(
      call =>
        call.method === 'PATCH'
          ? { status: 400, body: { code: 'invalid' } }
          : { body: { preferences: { 'agents:startMode': 'read-only' } } },
      { onPreferenceError }
    )
    const { result } = renderHook(
      () => api.usePreference('agents:startMode', 'auto'),
      { wrapper }
    )
    await waitFor(() => expect(result.current[0]).toBe('read-only'))
    act(() => result.current[1]('default'))
    expect(result.current[0]).toBe('default')
    await waitFor(() =>
      expect(onPreferenceError).toHaveBeenCalledExactlyOnceWith({
        code: 'invalid',
      })
    )
    expect(result.current[0]).toBe('read-only')
    expect(calls.map(c => c.method)).toEqual(['GET', 'PATCH'])
  })

  const patches = (calls: Call[]) =>
    calls.filter(c => c.method === 'PATCH').map(c => c.body)
  const settle = (ms: number) =>
    act(() => new Promise<void>(resolve => setTimeout(resolve, ms)))

  it("applies an update made before the account's copy loads to that copy, keeping every other choice", async () => {
    const read = heldAnswers()
    const respond = account({
      'agents:startAccount': { m2: 'home', m3: 'lab' },
      'agents:startMode': 'read-only',
    })
    const { api, wrapper, calls } = setup(call =>
      call.method === 'GET'
        ? read.answer().then(() => respond(call))
        : respond(call)
    )
    const { result } = renderHook(
      () => ({
        mode: api.usePreference('agents:startMode', 'auto'),
        accounts: api.usePreference<Record<string, string>>(
          'agents:startAccount',
          {}
        ),
      }),
      { wrapper }
    )
    await waitFor(() => expect(read.held).toHaveLength(1))
    act(() =>
      result.current.accounts[1](previous => ({ ...previous, m1: 'work' }))
    )
    expect(result.current.accounts[0]).toEqual({})
    await settle(600)
    expect(patches(calls)).toEqual([])
    await act(async () => read.release({}))
    const accounts = { m2: 'home', m3: 'lab', m1: 'work' }
    await waitFor(() => expect(result.current.accounts[0]).toEqual(accounts))
    expect(result.current.mode[0]).toBe('read-only')
    await waitFor(() => expect(patches(calls)).toHaveLength(1))
    expect(patches(calls)).toEqual([
      { preferences: { 'agents:startAccount': accounts } },
    ])
  })

  it('applies the updates made before the copy loads in the order they were made', async () => {
    const read = heldAnswers()
    const respond = account({
      aiChatSidebarCollapsedGroups: ['group:a', 'group:x'],
    })
    const { api, wrapper, calls } = setup(call =>
      call.method === 'GET'
        ? read.answer().then(() => respond(call))
        : respond(call)
    )
    const { result } = renderHook(
      () => api.usePreference<string[]>('aiChatSidebarCollapsedGroups', []),
      { wrapper }
    )
    await waitFor(() => expect(read.held).toHaveLength(1))
    act(() => {
      result.current[1](previous => [...previous, 'group:b'])
      result.current[1](previous => previous.filter(k => k !== 'group:a'))
      result.current[1](previous => [...previous, 'group:c'])
    })
    await act(async () => read.release({}))
    await waitFor(() =>
      expect(result.current[0]).toEqual(['group:x', 'group:b', 'group:c'])
    )
    await waitFor(() => expect(patches(calls)).toHaveLength(1))
    expect(patches(calls)).toEqual([
      {
        preferences: {
          aiChatSidebarCollapsedGroups: ['group:x', 'group:b', 'group:c'],
        },
      },
    ])
  })

  it('shows and saves a value set outright before the copy loads, and builds later updates on it', async () => {
    const read = heldAnswers()
    const respond = account({
      'agents:lastModel': { model: 'org:openai/gpt-5', allocation: 'misc' },
    })
    const { api, wrapper, calls } = setup(call => {
      if (call.method !== 'GET') {
        return respond(call)
      }
      // The copy as it was when asked, before the save changes it.
      const asked: Reply = JSON.parse(JSON.stringify(respond(call)))
      return read.answer().then(() => asked)
    })
    const { result } = renderHook(
      () =>
        api.usePreference<{ model?: string; allocation?: string }>(
          'agents:lastModel',
          {}
        ),
      { wrapper }
    )
    await waitFor(() => expect(read.held).toHaveLength(1))
    act(() => {
      result.current[1]({ model: 'org:openai/gpt-5', allocation: 'research' })
      result.current[1](previous => ({
        ...previous,
        model: 'claude-code/sonnet',
      }))
    })
    const picked = { model: 'claude-code/sonnet', allocation: 'research' }
    expect(result.current[0]).toEqual(picked)
    await waitFor(() =>
      expect(patches(calls)).toEqual([
        { preferences: { 'agents:lastModel': picked } },
      ])
    )
    await act(async () => read.release({}))
    await settle(50)
    expect(result.current[0]).toEqual(picked)
  })

  it('never saves an update computed from the fallback when the read fails, and reads again until it answers', async () => {
    vi.useFakeTimers({
      shouldAdvanceTime: true,
      toFake: ['setTimeout', 'clearTimeout'],
    })
    try {
      let reads = 0
      const respond = account({ 'agents:startAccount': { m2: 'home' } })
      const onPreferenceError = vi.fn()
      const { api, wrapper, calls } = setup(
        call =>
          call.method === 'GET' && ++reads <= 2
            ? { status: 503, body: { code: 'unavailable' } }
            : respond(call),
        { onPreferenceError }
      )
      const { result } = renderHook(
        () =>
          api.usePreference<Record<string, string>>('agents:startAccount', {}),
        { wrapper }
      )
      await waitFor(() => expect(reads).toBe(1))
      await act(() => vi.advanceTimersByTimeAsync(50))
      act(() => result.current[1](previous => ({ ...previous, m1: 'work' })))
      await act(() => vi.advanceTimersByTimeAsync(1000))
      expect(patches(calls)).toEqual([])
      expect(result.current[0]).toEqual({})
      await act(() => vi.advanceTimersByTimeAsync(5000))
      expect(reads).toBe(2)
      expect(patches(calls)).toEqual([])
      await act(() => vi.advanceTimersByTimeAsync(5000))
      expect(reads).toBe(3)
      await waitFor(() =>
        expect(result.current[0]).toEqual({ m2: 'home', m1: 'work' })
      )
      await act(() => vi.advanceTimersByTimeAsync(600))
      await waitFor(() =>
        expect(patches(calls)).toEqual([
          {
            preferences: {
              'agents:startAccount': { m2: 'home', m1: 'work' },
            },
          },
        ])
      )
      expect(onPreferenceError).not.toHaveBeenCalled()
      await act(() => vi.advanceTimersByTimeAsync(10000))
      expect(reads).toBe(3)
    } finally {
      vi.useRealTimers()
    }
  })

  it('waits for a read still on its way rather than asking again', async () => {
    vi.useFakeTimers({
      shouldAdvanceTime: true,
      toFake: ['setTimeout', 'clearTimeout'],
    })
    try {
      const read = heldAnswers()
      const respond = account({ 'agents:startAccount': { m2: 'home' } })
      const { api, wrapper } = setup(call =>
        call.method === 'GET'
          ? read.answer().then(() => respond(call))
          : respond(call)
      )
      const { result } = renderHook(
        () =>
          api.usePreference<Record<string, string>>('agents:startAccount', {}),
        { wrapper }
      )
      await waitFor(() => expect(read.held).toHaveLength(1))
      act(() => result.current[1](previous => ({ ...previous, m1: 'work' })))
      await act(() => vi.advanceTimersByTimeAsync(12000))
      expect(read.held).toHaveLength(1)
      await act(async () => read.release({}))
      await waitFor(() =>
        expect(result.current[0]).toEqual({ m2: 'home', m1: 'work' })
      )
    } finally {
      vi.useRealTimers()
    }
  })

  it('stops reading again once nothing shows a preference', async () => {
    vi.useFakeTimers({
      shouldAdvanceTime: true,
      toFake: ['setTimeout', 'clearTimeout'],
    })
    try {
      let reads = 0
      const { api, wrapper } = setup(call => {
        if (call.method === 'GET') {
          reads += 1
        }
        return { status: 503, body: { code: 'unavailable' } }
      })
      const { result, unmount } = renderHook(
        () => api.usePreference<string[]>('aiChatSidebarCollapsedGroups', []),
        { wrapper }
      )
      await waitFor(() => expect(reads).toBe(1))
      await act(() => vi.advanceTimersByTimeAsync(50))
      act(() => result.current[1](previous => [...previous, 'group:a']))
      unmount()
      await act(() => vi.advanceTimersByTimeAsync(20000))
      expect(reads).toBe(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('backs the rules a host without its own store applies', async () => {
    const { api, wrapper, calls } = setup(account({}))
    const { result } = renderHook(
      () =>
        useStartModePreference(
          api.usePreference(
            startModePreference.key,
            startModePreference.fallback
          )
        ),
      { wrapper }
    )
    await waitFor(() => expect(calls).toHaveLength(1))
    act(() => result.current.remember('bypass-permissions'))
    act(() => result.current.remember('read-only'))
    expect(result.current.saved).toBe('read-only')
    await waitFor(() =>
      expect(calls.filter(c => c.method === 'PATCH')).toMatchObject([
        { body: { preferences: { 'agents:startMode': 'read-only' } } },
      ])
    )
  })
})
