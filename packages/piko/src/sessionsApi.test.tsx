// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import { type ReactNode, useLayoutEffect } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import {
  FakeSocket,
  feedSockets,
  lastSocket,
  openFakeSocket,
} from '../test/fakeSocket'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import {
  patchPullRequestStates,
  patchSandbox,
  patchSessionNames,
  pullRequestsRefreshMs,
  useLastReadAt,
} from './sessionsApi'

type Session = Schemas['AgentSession']
type SessionsResponse = Schemas['AgentSessionsResponse']

const session = (over: Partial<Session> = {}): Session => ({
  machineId: 'm1',
  id: 'a',
  name: 'n',
  preview: 'p',
  createdAt: '2026-11-12T10:00:00Z',
  updatedAt: '2026-11-12T10:05:00Z',
  workspace: '/home/carol/core',
  model: 'sonnet',
  status: 'idle',
  messages: 1,
  ...over,
})

function wrapper() {
  const cache = new Map()
  return ({ children }: { children: ReactNode }) => (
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
}

describe('patchSessionNames', () => {
  const current = {
    machines: [],
    sessions: [
      session({ id: 's1', name: 'Old title', autoName: 'Generated title' }),
      session({ id: 's2' }),
      session({ id: 's1', machineId: 'm2' }),
    ],
  }

  it('patches only the matching machine and session without changing activity', () => {
    const updated = patchSessionNames(current, 'm1', 's1', {
      name: 'New title',
    })
    expect(updated?.sessions?.[0]).toEqual({
      ...current.sessions[0],
      name: 'New title',
    })
    expect(updated?.sessions?.[1]).toBe(current.sessions[1])
    expect(updated?.sessions?.[2]).toBe(current.sessions[2])
    expect(current.sessions[0]?.name).toBe('Old title')
  })

  it('replaces both labels from a full state snapshot', () => {
    const updated = patchSessionNames(current, 'm1', 's1', {
      name: '',
      autoName: 'New generated title',
    })
    expect(updated?.sessions?.[0]).toEqual({
      ...current.sessions[0],
      name: '',
      autoName: 'New generated title',
    })
  })

  it('keeps the cache unchanged when names match or the session is absent', () => {
    expect(patchSessionNames(current, 'm1', 's1', { name: 'Old title' })).toBe(
      current
    )
    expect(patchSessionNames(current, 'm1', 's2', { autoName: '' })).toBe(
      current
    )
    expect(patchSessionNames(current, 'm1', 'missing', { name: 'New' })).toBe(
      current
    )
    expect(
      patchSessionNames(undefined, 'm1', 's1', { name: 'New' })
    ).toBeUndefined()
  })
})

describe('pullRequestsRefreshMs', () => {
  const pr = (n: number, state?: 'open' | 'draft' | 'merged' | 'closed') => ({
    url: `https://github.com/example/repo/pull/${n}`,
    ...(state ? { state } : {}),
  })
  const urls = (...prs: { url: string }[]) => prs.map(({ url }) => url)

  it('asks every minute while any pull request may still change', () => {
    expect(pullRequestsRefreshMs(undefined, urls(pr(1)))).toBe(60_000)
    for (const prs of [
      [pr(1, 'merged'), pr(2, 'open')],
      [pr(1, 'merged'), pr(2, 'draft')],
      [pr(1, 'merged'), pr(2)],
    ]) {
      expect(pullRequestsRefreshMs({ pullRequests: prs }, urls(...prs))).toBe(
        60_000
      )
    }
  })

  it('asks every minute for a pull request it has no state for yet, even when the rest merged', () => {
    expect(
      pullRequestsRefreshMs(
        { pullRequests: [pr(1, 'merged')] },
        urls(pr(1), pr(2))
      )
    ).toBe(60_000)
  })

  it('asks hourly once every one is merged or closed', () => {
    const prs = [pr(1, 'merged'), pr(2, 'closed')]
    expect(pullRequestsRefreshMs({ pullRequests: prs }, urls(...prs))).toBe(
      60 * 60_000
    )
  })

  it('stops asking once every one is merged', () => {
    const prs = [pr(1, 'merged'), pr(2, 'merged')]
    expect(pullRequestsRefreshMs({ pullRequests: prs }, urls(...prs))).toBe(0)
  })
})

describe('patchPullRequestStates', () => {
  const pr = 'https://github.com/example/repo/pull/1'
  const list: SessionsResponse = {
    machines: [],
    sessions: [
      session({
        id: 's1',
        pullRequests: [pr],
        pullRequestStates: { [pr]: 'merged' },
      }),
    ],
  }

  it('keeps the list as it is when nothing in it changes', () => {
    expect(
      patchPullRequestStates(list, 'm1', [{ url: pr, state: 'merged' }])
    ).toBe(list)
  })

  it('keeps a state when the read has none', () => {
    expect(patchPullRequestStates(list, 'm1', [{ url: pr }])).toBe(list)
  })
})

describe('patchSandbox', () => {
  const sandbox = (folders: string[]) => ({
    cluster: 'kind-dev',
    namespace: 'team',
    size: 'small',
    state: 'running' as const,
    sources: folders.map(folder => ({
      id: folder,
      kind: 'repository' as const,
      folder,
      writable: false,
    })),
  })
  const listed: Schemas['AgentMachine'] = {
    id: 'm1',
    name: 'team',
    kind: 'pod',
    owner: 'carol',
    status: 'connected',
    claudeCodeAllowed: false,
    sandbox: sandbox([]),
  }
  const list: SessionsResponse = { machines: [listed], sessions: [] }

  it('lists the sandbox as a change answered, keeping its reachability', () => {
    const changed = {
      ...listed,
      status: 'unreachable' as const,
      sandbox: sandbox(['app']),
    }
    expect(patchSandbox(list, changed)?.machines).toEqual([
      { ...listed, sandbox: sandbox(['app']) },
    ])
  })

  it('keeps a listing without the machine as it is', () => {
    expect(patchSandbox(list, { ...listed, id: 'm2' })).toBe(list)
    expect(patchSandbox(undefined, listed)).toBeUndefined()
  })
})

describe('calls', () => {
  it.each([
    [
      'answerApproval',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.answerApproval('m1', 's1', 'a1', {
          kind: 'confirm',
          allowed: true,
        }),
      'POST',
      '/api/code/machines/m1/sessions/s1/approvals/a1',
      { allowed: true },
    ],
    [
      'createSession',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.createSession('m1', { workspace: '/w', prompt: 'hi' }),
      'POST',
      '/api/code/machines/m1/sessions',
      { workspace: '/w', prompt: 'hi' },
    ],
    [
      'sendMessage',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.sendMessage('m1', 's1', { text: 'hi' }),
      'POST',
      '/api/code/machines/m1/sessions/s1/messages',
      { text: 'hi' },
    ],
    [
      'steer',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.steer('m1', 's1', { text: 'also this' }),
      'POST',
      '/api/code/machines/m1/sessions/s1/direction',
      { text: 'also this' },
    ],
    [
      'withdrawDirection',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.withdrawDirection('m1', 's1', ['note-1']),
      'POST',
      '/api/code/machines/m1/sessions/s1/direction/withdraw',
      { ids: ['note-1'] },
    ],
    [
      'sendDirectionNow',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.sendDirectionNow('m1', 's1'),
      'POST',
      '/api/code/machines/m1/sessions/s1/direction/now',
      undefined,
    ],
    [
      'withdrawQueued',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.withdrawQueued('m1', 's1', 't1'),
      'DELETE',
      '/api/code/machines/m1/sessions/s1/queued/t1',
      undefined,
    ],
    [
      'messageSubagent',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.messageSubagent('m1', 's1', 'sub1', { text: 'hi' }),
      'POST',
      '/api/code/machines/m1/sessions/s1/subagents/sub1/messages',
      { text: 'hi' },
    ],
    [
      'steerSubagent',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.steerSubagent('m1', 's1', 'sub1', { text: 'hi' }),
      'POST',
      '/api/code/machines/m1/sessions/s1/subagents/sub1/direction',
      { text: 'hi' },
    ],
    [
      'withdrawSubagentDirection',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.withdrawSubagentDirection('m1', 's1', 'sub1', ['note-1']),
      'POST',
      '/api/code/machines/m1/sessions/s1/subagents/sub1/direction/withdraw',
      { ids: ['note-1'] },
    ],
    [
      'sendSubagentDirectionNow',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.sendSubagentDirectionNow('m1', 's1', 'sub1'),
      'POST',
      '/api/code/machines/m1/sessions/s1/subagents/sub1/direction/now',
      undefined,
    ],
    [
      'saveImage',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.saveImage('m1', 's1', { seq: 2, mime: 'image/png', data: 'AA==' }),
      'POST',
      '/api/code/machines/m1/sessions/s1/images',
      { seq: 2, mime: 'image/png', data: 'AA==' },
    ],
    [
      'removeSessionDirectory',
      (api: ReturnType<typeof createPwCodeApi>) =>
        api.removeSessionDirectory('m1', 's1', '/srv/data'),
      'POST',
      '/api/code/machines/m1/sessions/s1/commands',
      { name: 'permissions', args: 'remove dir "/srv/data"' },
    ],
  ])('%s asks the session route', async (_, call, method, path, body) => {
    const { client, calls } = fakeApi(() => ({ body: {} }))
    await call(createPwCodeApi(client))
    expect(calls).toMatchObject([{ method, path, body }])
  })

  it('answerApproval resolves to the refusal itself so the host can show it localized', async () => {
    const refusal = { message: 'approval expired', code: 'conflict' }
    const { client } = fakeApi(() => ({ status: 409, body: refusal }))
    const api = createPwCodeApi(client)
    await expect(
      api.answerApproval('m1', 's1', 'a1', { kind: 'confirm', allowed: true })
    ).resolves.toEqual(refusal)
  })

  it('answerApproval resolves to what was thrown when the machine never answers', async () => {
    const lost = new TypeError('Failed to fetch')
    const { client } = fakeApi(() => {
      throw lost
    })
    const api = createPwCodeApi(client)
    await expect(
      api.answerApproval('m1', 's1', 'a1', { kind: 'confirm', allowed: true })
    ).resolves.toBe(lost)
  })

  it('upgradePw resolves to what was thrown when the machine never answers', async () => {
    const lost = new TypeError('Failed to fetch')
    const { client } = fakeApi(() => {
      throw lost
    })
    await expect(
      createPwCodeApi(client).upgradePw('m1', 's1')
    ).resolves.toEqual({ error: lost })
  })

  it('answerApproval resolves to null once the answer is accepted', async () => {
    const { client } = fakeApi(() => ({ status: 204 }))
    const api = createPwCodeApi(client)
    await expect(
      api.answerApproval('m1', 's1', 'a1', { kind: 'confirm', allowed: true })
    ).resolves.toBeNull()
  })

  it('uploads a paste as base64 of its UTF-8, and keeps it text where the machine predates uploads', async () => {
    const saved = { placeholder: '[Pasted #1]', id: 1, lines: 1, bytes: 4 }
    const { client, calls, answer } = fakeApi(() => ({ body: saved }))
    const api = createPwCodeApi(client)
    const describe = (error: unknown) => `refused: ${JSON.stringify(error)}`
    await expect(api.uploadPaste('m1', 's1', 'héé', describe)).resolves.toEqual(
      { paste: saved }
    )
    expect(calls[0]?.body).toEqual({ data: 'aMOpw6k=' })

    answer(() => ({ status: 404, body: { code: 'not_found' } }))
    await expect(api.uploadPaste('m1', 's1', 'x', describe)).resolves.toEqual({
      unsupported: true,
    })

    answer(() => ({ status: 409, body: { code: 'conflict' } }))
    await expect(api.uploadPaste('m1', 's1', 'x', describe)).resolves.toEqual({
      error: 'refused: {"code":"conflict"}',
    })
  })
})

describe('useSessionDetail', () => {
  const detail = { ...session({ id: 's1' }), history: [] }
  async function read(options?: {
    previewsByRef: boolean
    transcriptEndFirst?: boolean
  }) {
    const { client, calls } = fakeApi(() => ({ body: detail }))
    const api = createPwCodeApi(client, options)
    const hook = renderHook(() => api.useSessionDetail('m1', 's1', undefined), {
      wrapper: wrapper(),
    })
    await waitFor(() => expect(hook.result.current.data).toBeDefined())
    return calls.map(c => [c.path, c.query])
  }

  // Previews are most of what a transcript with pictures weighs.
  it('reads the transcript with its previews left to their refs for a host that loads them by URL', async () => {
    expect(await read({ previewsByRef: true })).toEqual([
      ['/api/code/machines/m1/sessions/s1', { previews: 'refs' }],
    ])
  })

  it('reads the transcript with its previews for any other host', async () => {
    expect(await read()).toEqual([['/api/code/machines/m1/sessions/s1', {}]])
  })

  // A session just started opens on the message it was started with, not on nothing.
  it('shows the end a session was seeded with until its first read answers', async () => {
    const reading = heldAnswers()
    const { client } = fakeApi(reading.answer)
    const api = createPwCodeApi(client)
    const seed = {
      ...detail,
      history: [{ kind: 'user' as const, text: 'fix the build' }],
    }
    api.seedSessionDetail('m1', 's1', seed)
    const hook = renderHook(() => api.useSessionDetail('m1', 's1', undefined), {
      wrapper: wrapper(),
    })
    expect(hook.result.current.data).toBeUndefined()
    expect(hook.result.current.preview).toEqual(seed)
    await waitFor(() => expect(reading.held).toHaveLength(1))
    reading.release({ body: detail })
    await waitFor(() => expect(hook.result.current.data).toEqual(detail))
    expect(hook.result.current.preview).toBeUndefined()
  })

  // Over a slow connection the transcript is most of the wait, and a host whose
  // fetch hands over a body as it arrives can draw its end first.
  it('reads the transcript end first for a host whose fetch streams', async () => {
    expect(
      await read({ previewsByRef: true, transcriptEndFirst: true })
    ).toEqual([
      [
        '/api/code/machines/m1/sessions/s1/transcript',
        { previews: 'refs', tail: '200', older: 'omit' },
      ],
    ])
  })
})

describe('useSessionMutations', () => {
  it('only requires idle for the /branch command, not ordinary forks', async () => {
    const { client, calls } = fakeApi(call =>
      call.method === 'GET'
        ? { body: { machines: [], sessions: [] } }
        : { body: { machineId: 'm1', id: 'copy' } }
    )
    const api = createPwCodeApi(client)
    const hook = renderHook(() => api.useSessionMutations(), {
      wrapper: wrapper(),
    })
    const point = {
      historyIndex: 0,
      expectedTotal: 10,
      historyRevision: 'original',
      kind: 'user',
    } as const
    await act(async () => {
      await hook.result.current.forkSession(session())
      await hook.result.current.forkSession(session(), 'latest')
      await hook.result.current.forkSession(session(), point)
    })
    const fork = '/api/code/machines/m1/sessions/a/fork'
    expect(calls.filter(c => c.method === 'POST')).toMatchObject([
      { path: fork, query: {} },
      { path: fork, query: { requireIdle: 'true' } },
      {
        path: '/api/code/machines/m1/sessions/a/branch',
        query: {},
        body: point,
      },
    ])
    expect(calls.find(c => c.path === fork)?.query).toEqual({})
  })

  it('patches the listed row at once and reads the list again', async () => {
    const listing = { machines: [], sessions: [session({ id: 's1' })] }
    const { client, calls } = fakeApi(call =>
      call.path === '/api/code/sessions' ? { body: listing } : { status: 204 }
    )
    const api = createPwCodeApi(client)
    const hook = renderHook(
      () => ({ list: api.useSessions(), act: api.useSessionMutations() }),
      { wrapper: wrapper() }
    )
    await waitFor(() => expect(hook.result.current.list.data).toBeDefined())

    let refusal: unknown
    await act(async () => {
      refusal = await hook.result.current.act.renameSession(
        session({ id: 's1' }),
        'Renamed'
      )
    })
    expect(refusal).toBeNull()
    expect(calls.map(c => `${c.method} ${c.path}`)).toEqual([
      'GET /api/code/sessions',
      'POST /api/code/machines/m1/sessions/s1/rename',
      'GET /api/code/sessions',
    ])
    expect(calls[1]?.body).toEqual({ name: 'Renamed' })
  })

  it('resolves to the refusal and leaves the list alone', async () => {
    const listing = { machines: [], sessions: [session({ id: 's1' })] }
    const refused = { code: 'conflict', message: 'busy' }
    const { client, calls } = fakeApi(call =>
      call.path === '/api/code/sessions'
        ? { body: listing }
        : { status: 409, body: refused }
    )
    const api = createPwCodeApi(client)
    const hook = renderHook(() => api.useSessionMutations(), {
      wrapper: wrapper(),
    })
    let refusal: unknown
    await act(async () => {
      refusal = await hook.result.current.archiveSession(session({ id: 's1' }))
    })
    expect(refusal).toEqual(refused)
    expect(calls.filter(c => c.method !== 'GET')).toHaveLength(1)
  })

  describe('a pin, a group and a restore', () => {
    const listed = (over: Partial<Session> = {}) => ({
      machines: [],
      sessions: [session({ id: 's1', ...over }), session({ id: 's2' })],
    })
    function open(answer: (call: Call) => Reply | Promise<Reply>) {
      const state = { listing: listed() }
      const { client, calls } = fakeApi(call =>
        call.path === '/api/code/sessions'
          ? { body: state.listing }
          : answer(call)
      )
      const api = createPwCodeApi(client)
      const hook = renderHook(
        () => ({ list: api.useSessions(), act: api.useSessionMutations() }),
        { wrapper: wrapper() }
      )
      const row = (id: string) =>
        hook.result.current.list.data?.sessions?.find(s => s.id === id)
      const reads = () => calls.filter(c => c.method === 'GET').length
      return { state, calls, hook, row, reads }
    }

    it('show in the list before the machine answers, which is then read again', async () => {
      const machine = heldAnswers()
      const { state, hook, row, reads } = open(machine.answer)
      await waitFor(() => expect(row('s1')).toBeDefined())

      let pinned: Promise<unknown> | undefined
      act(() => {
        pinned = hook.result.current.act.pinSession(session({ id: 's1' }), true)
      })
      await waitFor(() => expect(row('s1')?.pinnedAt).toBeDefined())
      expect(machine.held).toHaveLength(1)
      expect(reads()).toBe(1)

      state.listing = listed({ pinnedAt: '2026-11-12T10:06:00Z' })
      await act(async () => {
        machine.release({ status: 204 })
        await pinned
      })
      await expect(pinned).resolves.toBeNull()
      await waitFor(() =>
        expect(row('s1')?.pinnedAt).toBe('2026-11-12T10:06:00Z')
      )
      expect(reads()).toBe(2)
    })

    it('are taken back when the machine refuses', async () => {
      const refused = { code: 'conflict', message: 'busy' }
      const machine = heldAnswers()
      const { hook, row } = open(machine.answer)
      await waitFor(() => expect(row('s1')).toBeDefined())

      let grouped: Promise<unknown> | undefined
      act(() => {
        grouped = hook.result.current.act.groupSession(
          session({ id: 's1' }),
          'g1'
        )
      })
      await waitFor(() => expect(row('s1')?.group).toBe('g1'))

      await act(async () => {
        machine.release({ status: 409, body: refused })
        await grouped
      })
      await expect(grouped).resolves.toEqual(refused)
      expect(row('s1')?.group).toBeUndefined()
    })

    it('are taken back when the machine does not answer', async () => {
      let lose: (() => void) | undefined
      const { hook, row } = open(
        () =>
          new Promise<Reply>((_, reject) => {
            lose = () => reject(new TypeError('Failed to fetch'))
          })
      )
      await waitFor(() => expect(row('s1')).toBeDefined())

      let pinned: Promise<unknown> | undefined
      act(() => {
        pinned = hook.result.current.act.pinSession(session({ id: 's1' }), true)
        pinned.catch(() => {})
      })
      await waitFor(() => expect(row('s1')?.pinnedAt).toBeDefined())

      await act(async () => {
        lose?.()
        await pinned?.catch(() => {})
      })
      await expect(pinned).rejects.toThrow('Failed to fetch')
      expect(row('s1')?.pinnedAt).toBeUndefined()
    })

    it('each stay while another waits on its own answer', async () => {
      const machine = heldAnswers()
      const { state, hook, row } = open(machine.answer)
      await waitFor(() => expect(row('s1')).toBeDefined())

      let both: Promise<unknown[]> | undefined
      act(() => {
        const { pinSession, groupSession } = hook.result.current.act
        both = Promise.all([
          pinSession(session({ id: 's1' }), true),
          groupSession(session({ id: 's2' }), 'g1'),
        ])
      })
      await waitFor(() => expect(row('s2')?.group).toBe('g1'))
      expect(row('s1')?.pinnedAt).toBeDefined()
      expect(machine.held).toHaveLength(2)

      state.listing = {
        machines: [],
        sessions: [
          session({ id: 's1', pinnedAt: '2026-11-12T10:06:00Z' }),
          session({ id: 's2', group: 'g1' }),
        ],
      }
      const answered: (string | undefined)[] = []
      const seen = () =>
        answered.push(`${!!row('s1')?.pinnedAt} ${row('s2')?.group}`)
      await act(async () => {
        machine.held.shift()?.({ status: 204 })
        await Promise.resolve()
        seen()
        machine.release({ status: 204 })
        await both
        seen()
      })
      await expect(both).resolves.toEqual([null, null])
      expect(answered).toEqual(['true g1', 'true g1'])
    })
  })
})

describe('useLastReadAt', () => {
  beforeEach(() => {
    vi.useFakeTimers({ now: Date.parse('2026-11-12T18:00:00Z') })
  })
  afterEach(() => vi.useRealTimers())

  const fetched = { id: 's1' } as Schemas['AgentSessionDetail']

  it('has read nothing before the session is fetched', () => {
    const hook = renderHook(() => useLastReadAt(undefined, false))
    expect(hook.result.current).toBeNull()
  })

  it('dates the last read from when an open feed closed, not from the fetch', () => {
    const hook = renderHook(({ open }) => useLastReadAt(fetched, open), {
      initialProps: { open: false },
    })
    const fetchedAt = Date.now()
    expect(hook.result.current?.toMillis()).toBe(fetchedAt)

    hook.rerender({ open: true })
    act(() => vi.advanceTimersByTime(180_000))
    expect(hook.result.current?.toMillis()).toBe(fetchedAt)

    hook.rerender({ open: false })
    expect(hook.result.current?.toMillis()).toBe(fetchedAt + 180_000)
  })
})

describe('useSessionDetail', () => {
  const detail = (lastSeq: number, messages = 4) => ({
    id: 's1',
    machineId: 'm1',
    status: 'idle',
    messages,
    updatedAt: `2026-11-12T10:0${messages}:00Z`,
    lastSeq,
    history: [],
  })
  const row = (messages: number, status = 'idle') =>
    ({ ...detail(0, messages), status }) as unknown as Session

  // An earlier visit leaves detail(5) in the cache; the next fetch answers when released.
  async function revisit(listed: Session | undefined) {
    const { client, calls, answer } = fakeApi(() => ({ body: detail(5) }))
    const api = createPwCodeApi(client)
    const wrap = wrapper()
    const first = renderHook(
      () => api.useSessionDetail('m1', 's1', undefined),
      {
        wrapper: wrap,
      }
    )
    expect(first.result.current.fresh).toBe(false)
    await waitFor(() => expect(first.result.current.fresh).toBe(true))
    first.unmount()

    const later = heldAnswers()
    answer(later.answer)
    const rendered: unknown[] = []
    const second = renderHook(
      () => {
        const result = api.useSessionDetail('m1', 's1', listed)
        rendered.push(result.data)
        return result
      },
      { wrapper: wrap }
    )
    return { second, rendered, calls, later }
  }

  it('shows a cached copy the listed row still matches at once, and waits for its own fetch to call it fresh', async () => {
    const { second, calls, later } = await revisit(row(4))
    expect(second.result.current).toMatchObject({
      data: detail(5),
      isLoading: false,
      fresh: false,
    })

    await waitFor(() => expect(later.held).toHaveLength(1))
    await act(async () => later.release({ body: detail(9) }))
    await waitFor(() => expect(second.result.current.fresh).toBe(true))
    expect(second.result.current.data).toEqual(detail(9))
    expect(calls).toHaveLength(2)
  })

  // Shown, the copy would take the newer turns under the reader once the fetch answers.
  it.each([
    ['moved on since the copy was cached', row(6)],
    ['running a turn', row(4, 'running')],
    ['not listed', undefined],
  ])(
    'loads instead of showing a cached copy of a session %s',
    async (_, listed) => {
      const { second, rendered, later } = await revisit(listed)
      expect(second.result.current).toMatchObject({
        data: undefined,
        isLoading: true,
        fresh: false,
      })

      await waitFor(() => expect(later.held).toHaveLength(1))
      await act(async () => later.release({ body: detail(9, 6) }))
      await waitFor(() => expect(second.result.current.fresh).toBe(true))
      expect(second.result.current).toMatchObject({
        data: detail(9, 6),
        isLoading: false,
      })
      // SWR renders the copy it cached for a moment after its fetch answers.
      expect(rendered).not.toContainEqual(detail(5))
    }
  )

  // SWR answers a refetch another one overtakes with the copy it still holds.
  it('keeps a moved-on copy hidden while another refetch overtakes its own', async () => {
    const { second, rendered, later } = await revisit(row(6))
    await waitFor(() => expect(later.held).toHaveLength(1))
    act(() => {
      void second.result.current.mutate()
    })
    await waitFor(() => expect(later.held).toHaveLength(2))

    await act(async () => later.held[0]?.({ body: detail(9, 6) }))
    expect(second.result.current).toMatchObject({
      data: undefined,
      isLoading: true,
    })

    await act(async () => later.held[1]?.({ body: detail(9, 6) }))
    await waitFor(() => expect(second.result.current.fresh).toBe(true))
    expect(second.result.current.data).toEqual(detail(9, 6))
    expect(rendered).not.toContainEqual(detail(5))
  })

  it('falls back to the cached copy when its own fetch fails', async () => {
    const { second, later } = await revisit(row(6))
    await waitFor(() => expect(later.held).toHaveLength(1))
    await act(async () =>
      later.release({ status: 502, body: { message: 'unreachable' } })
    )
    await waitFor(() => expect(second.result.current.isLoading).toBe(false))
    expect(second.result.current.data).toEqual(detail(5))
  })
})

describe('usePullRequests', () => {
  const merged = 'https://github.com/example/repo/pull/1'
  const later = 'https://github.com/example/repo/pull/2'

  it('asks again for a pull request the session opens after every other one merged', async () => {
    const { client, calls, answer } = fakeApi(() => ({
      body: { pullRequests: [{ url: merged, state: 'merged' }] },
    }))
    const api = createPwCodeApi(client)
    const hook = renderHook(
      ({ urls }) => api.usePullRequests('m1', 's1', urls),
      { initialProps: { urls: [] as string[] }, wrapper: wrapper() }
    )
    expect(calls).toHaveLength(0)
    hook.rerender({ urls: [merged] })
    await waitFor(() =>
      expect(hook.result.current.data?.pullRequests).toHaveLength(1)
    )
    hook.rerender({ urls: [merged] })
    expect(calls).toHaveLength(1)

    answer(() => ({
      body: {
        pullRequests: [
          { url: merged, state: 'merged' },
          { url: later, state: 'open' },
        ],
      },
    }))
    hook.rerender({ urls: [merged, later] })
    await waitFor(() =>
      expect(hook.result.current.data?.pullRequests).toContainEqual({
        url: later,
        state: 'open',
      })
    )
    expect(calls).toHaveLength(2)
  })
})

describe('useSessionPullRequestStates', () => {
  const pr = 'https://github.com/example/repo/pull/23679'
  const other = 'https://github.com/example/repo/pull/23681'
  const listedSession = (
    machineId: string,
    id: string,
    states: Record<string, string>
  ) =>
    session({
      machineId,
      id,
      pullRequests: Object.keys(states),
      pullRequestStates: states,
    })

  function mount(
    sessions: Session[],
    { links }: { links: string[] | null | undefined } = { links: [pr] }
  ) {
    let listing = sessions
    const reads = heldAnswers()
    const { client, calls } = fakeApi((call: Call) =>
      call.path === '/api/code/sessions'
        ? { body: { machines: [], sessions: listing } }
        : reads.answer()
    )
    const api = createPwCodeApi(client)
    const hook = renderHook(
      () => {
        const { data: list, mutate: refetch } = api.useSessions()
        return {
          states: api.useSessionPullRequestStates('m1', 's1', links),
          list,
          refetch,
        }
      },
      { wrapper: wrapper() }
    )
    const listed = () =>
      hook.result.current.list?.sessions?.map(s => s.pullRequestStates)
    const relist = async (next: Session[]) => {
      listing = next
      await act(async () => {
        await hook.result.current.refetch()
      })
    }
    const answer = async (pullRequests: { url: string; state: string }[]) => {
      await waitFor(() => expect(reads.held.length).toBeGreaterThan(0))
      await act(async () => reads.release({ body: { pullRequests } }))
    }
    const asked = () =>
      calls.filter(c => c.path.endsWith('/pull-requests')).length
    return { hook, listed, relist, answer, asked }
  }

  it('returns the states of the links that are pull or merge requests, and only those', async () => {
    const issue = 'https://github.com/example/repo/issues/1'
    const { hook, answer } = mount([], { links: [issue, pr] })
    await answer([{ url: pr, state: 'draft' }])
    await waitFor(() =>
      expect(hook.result.current.states).toEqual([{ url: pr, state: 'draft' }])
    )
  })

  it.each([
    { links: undefined },
    { links: null },
    { links: ['https://example.com/notes'] },
  ])(
    'does not ask the machine for a session with no pull requests in $links',
    async ({ links }) => {
      const { hook, listed, asked } = mount(
        [session({ machineId: 'm1', id: 's1' })],
        { links }
      )
      await waitFor(() => expect(listed()).toHaveLength(1))
      expect(asked()).toBe(0)
      expect(hook.result.current.states).toBeUndefined()
    }
  )

  it('shows the listed state until its own read arrives', async () => {
    const { hook, listed } = mount([
      listedSession('m1', 's1', { [pr]: 'open' }),
    ])
    await waitFor(() => expect(listed()).toHaveLength(1))
    expect(hook.result.current.states).toEqual([{ url: pr, state: 'open' }])
  })

  it('follows the list once it moves past its own read', async () => {
    const { hook, listed, answer, relist } = mount([
      listedSession('m1', 's1', { [pr]: 'open' }),
    ])
    await waitFor(() => expect(listed()).toHaveLength(1))
    await answer([{ url: pr, state: 'open' }])

    await relist([listedSession('m1', 's1', { [pr]: 'merged' })])
    expect(hook.result.current.states).toEqual([{ url: pr, state: 'merged' }])
  })

  it('puts what it reads into every listed session on the machine that links the pull request', async () => {
    const { hook, listed, answer } = mount([
      listedSession('m1', 's1', { [pr]: 'open' }),
      listedSession('m1', 's2', { [pr]: 'open', [other]: 'open' }),
      listedSession('m1', 's3', { [other]: 'open' }),
      listedSession('m2', 's4', { [pr]: 'open' }),
    ])
    await waitFor(() => expect(listed()).toHaveLength(4))

    await answer([{ url: pr, state: 'merged' }])
    await waitFor(() =>
      expect(hook.result.current.states).toEqual([{ url: pr, state: 'merged' }])
    )
    expect(listed()).toEqual([
      { [pr]: 'merged' },
      { [pr]: 'merged', [other]: 'open' },
      { [other]: 'open' },
      { [pr]: 'open' },
    ])
  })
})

// A transcript is the largest thing the page reads, and a reader who clicks
// through sessions is waiting for the last one.
describe('a session left before its transcript arrived', () => {
  it('gives the transcript up, and reads it again for a reader who comes back', async () => {
    const { client, calls, answer } = fakeApi(
      call =>
        new Promise<Reply>((_, reject) => {
          call.signal.addEventListener('abort', () =>
            reject(call.signal.reason)
          )
        })
    )
    const api = createPwCodeApi(client)
    const wrap = wrapper()
    const read = () => api.useSessionDetail('m1', 's1', undefined)
    const first = renderHook(read, { wrapper: wrap })
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]?.signal.aborted).toBe(false)

    first.unmount()
    await waitFor(() => expect(calls[0]?.signal.aborted).toBe(true))

    answer(() => ({
      body: { id: 's1', machineId: 'm1', status: 'idle', history: [] },
    }))
    const again = renderHook(read, { wrapper: wrap })
    await waitFor(() => expect(again.result.current.fresh).toBe(true))
    expect(again.result.current.error).toBeUndefined()
    expect(calls).toHaveLength(2)
  })
})

// Opened by link, the transcript would otherwise wait for the page's code to load.
describe('preloadSessionDetail', () => {
  const detail = (id: string) => ({
    id,
    machineId: 'm1',
    status: 'idle',
    history: [],
  })
  const answered = (call: Call): Reply => ({
    body: detail(call.path.split('/').at(-1) ?? ''),
  })
  const hanging = (call: Call) =>
    new Promise<Reply>((_, reject) => {
      call.signal.addEventListener('abort', () => reject(call.signal.reason))
    })

  function preloaded(
    answer: (call: Call) => Reply | Promise<Reply>,
    options?: Parameters<typeof createPwCodeApi>[1]
  ) {
    const { client, calls } = fakeApi(answer)
    const api = createPwCodeApi(client, options)
    const wrap = wrapper()
    const show = (id: string) =>
      renderHook(() => api.useSessionDetail('m1', id, undefined), {
        wrapper: wrap,
      })
    return { api, calls, show }
  }

  it.each([
    [
      'end first',
      { transcriptEndFirst: true },
      '/api/code/machines/m1/sessions/s1/transcript',
    ],
    ['whole', {}, '/api/code/machines/m1/sessions/s1'],
  ])(
    'starts the read the session shows, which reads nothing itself, for a host that reads it %s',
    async (_, options, path) => {
      const { api, calls, show } = preloaded(answered, options)
      api.preloadSessionDetail('m1', 's1')
      await waitFor(() => expect(calls).toHaveLength(1))

      const shown = show('s1')
      await waitFor(() => expect(shown.result.current.fresh).toBe(true))
      expect(shown.result.current.data).toEqual(detail('s1'))
      expect(calls.map(c => c.path)).toEqual([path])
    }
  )

  // Such as a subagent opened in the session, which leaves its page in place.
  it('reads nothing for a session already shown', async () => {
    const { api, calls, show } = preloaded(answered)
    const shown = show('s1')
    await waitFor(() => expect(shown.result.current.fresh).toBe(true))

    api.preloadSessionDetail('m1', 's1')
    await act(async () => {})
    expect(calls).toHaveLength(1)
  })

  it('reads nothing for a session whose page started its own read in the same commit', async () => {
    const { api, calls } = preloaded(answered)
    const shown = renderHook(
      () => {
        const read = api.useSessionDetail('m1', 's1', undefined)
        useLayoutEffect(() => api.preloadSessionDetail('m1', 's1'), [])
        return read
      },
      { wrapper: wrapper() }
    )
    await waitFor(() => expect(shown.result.current.fresh).toBe(true))
    expect(calls).toHaveLength(1)
  })

  it('reads a session shown before and left again, once, for the session shown next', async () => {
    const { api, calls, show } = preloaded(answered)
    const first = show('s1')
    await waitFor(() => expect(first.result.current.fresh).toBe(true))
    first.unmount()

    api.preloadSessionDetail('m1', 's1')
    await waitFor(() => expect(calls).toHaveLength(2))
    const again = show('s1')
    await waitFor(() => expect(again.result.current.fresh).toBe(true))
    expect(calls).toHaveLength(2)
  })

  it('reads once for a session opened twice while its read is on its way', async () => {
    const { api, calls } = preloaded(hanging)
    api.preloadSessionDetail('m1', 's1')
    api.preloadSessionDetail('m1', 's1')
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {})
    expect(calls).toHaveLength(1)
    expect(calls[0]?.signal.aborted).toBe(false)
  })

  // A read that ended with nothing taking it may be long out of date.
  it('reads a session again once a read nothing took has ended', async () => {
    const { api, calls, show } = preloaded(answered)
    api.preloadSessionDetail('m1', 's1')
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {})

    api.preloadSessionDetail('m1', 's1')
    await waitFor(() => expect(calls).toHaveLength(2))
    const shown = show('s1')
    await waitFor(() => expect(shown.result.current.fresh).toBe(true))
    expect(calls).toHaveLength(2)
  })

  it('gives up the read of a session opened and left before it was shown', async () => {
    const { api, calls } = preloaded(hanging)
    api.preloadSessionDetail('m1', 's1')
    api.preloadSessionDetail('m1', 's2')
    await waitFor(() => expect(calls).toHaveLength(2))
    await waitFor(() => expect(calls[0]?.signal.aborted).toBe(true))
    expect(calls[1]?.signal.aborted).toBe(false)
  })

  it('gives up the read it took over once the session is left', async () => {
    const { api, calls, show } = preloaded(hanging)
    api.preloadSessionDetail('m1', 's1')
    const shown = show('s1')
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0]?.signal.aborted).toBe(false)

    shown.unmount()
    await waitFor(() => expect(calls[0]?.signal.aborted).toBe(true))
    expect(calls).toHaveLength(1)
  })

  it('shows the refusal of the read it took over', async () => {
    const { api, calls, show } = preloaded(() => ({
      status: 502,
      body: { message: 'unreachable' },
    }))
    api.preloadSessionDetail('m1', 's1')
    const shown = show('s1')
    await waitFor(() => expect(shown.result.current.error).toBeDefined())
    expect(shown.result.current.error).toMatchObject({ message: 'unreachable' })
    expect(shown.result.current.data).toBeUndefined()
    expect(calls).toHaveLength(1)
  })
})

// Opened by link on a subagent, its transcript would otherwise wait for its view's code to load.
describe('preloadSubagentDetail', () => {
  const sub = (subId: string, lastSeq = 3) => ({
    id: subId,
    status: 'done',
    history: [{ kind: 'user', text: 'Map the routes' }],
    approvals: [],
    lastSeq,
  })
  const sessionPath = '/api/code/machines/m1/sessions/s1'
  const subagentPath = (subId: string) => `${sessionPath}/subagents/${subId}`
  const isSubagent = (call: Call) => /\/subagents\//.test(call.path)
  const answered = (call: Call): Reply =>
    isSubagent(call)
      ? { body: sub(call.path.split('/').at(-1) ?? '') }
      : {
          body: {
            id: 's1',
            machineId: 'm1',
            status: 'idle',
            history: [],
            lastSeq: 3,
          },
        }
  const hanging = (call: Call) =>
    new Promise<Reply>((_, reject) => {
      call.signal.addEventListener('abort', () => reject(call.signal.reason))
    })

  function preloaded(answer: (call: Call) => Reply | Promise<Reply>) {
    const { client, calls } = fakeApi(answer)
    const api = createPwCodeApi(client)
    const wrap = wrapper()
    const show = (subId: string) =>
      renderHook(() => api.useSubagentDetail('m1', 's1', subId), {
        wrapper: wrap,
      })
    const showSession = async () => {
      const session = renderHook(
        () => api.useSessionDetail('m1', 's1', undefined),
        { wrapper: wrap }
      )
      await waitFor(() => expect(session.result.current.fresh).toBe(true))
    }
    const subagentCalls = () => calls.filter(isSubagent)
    return { api, calls, subagentCalls, show, showSession }
  }

  it('starts the reads the session and the subagent show, which read nothing themselves', async () => {
    const { api, calls, show, showSession } = preloaded(answered)
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(calls).toHaveLength(2))

    await showSession()
    const shown = show('task-1')
    await waitFor(() =>
      expect(shown.result.current.data).toEqual(sub('task-1'))
    )
    expect(calls.map(c => c.path).sort()).toEqual([
      sessionPath,
      subagentPath('task-1'),
    ])
  })

  it('reads the session once when it was preloaded as well', async () => {
    const { api, calls } = preloaded(answered)
    api.preloadSessionDetail('m1', 's1')
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(calls.filter(c => c.path === sessionPath)).toHaveLength(1)
  })

  // The session's feed resumes after the session's read, so its view never gets what a subagent read from before that lacks.
  it('reads the subagent again when its read is older than the session’s', async () => {
    const sessionRead = heldAnswers()
    const { api, subagentCalls, show } = preloaded(call =>
      isSubagent(call)
        ? { body: sub('task-1', subagentCalls().length === 1 ? 5 : 8) }
        : sessionRead.answer()
    )
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    const shown = show('task-1')
    await waitFor(() => expect(subagentCalls()).toHaveLength(1))
    expect(shown.result.current.data).toBeUndefined()
    sessionRead.release({
      body: { id: 's1', machineId: 'm1', status: 'running', lastSeq: 8 },
    })
    await waitFor(() =>
      expect(shown.result.current.data).toEqual(sub('task-1', 8))
    )
    expect(subagentCalls()).toHaveLength(2)
  })

  // Its view follows the session's feed before it reads, and a read started earlier would miss what the feed brought meanwhile.
  it('reads nothing in a session already shown', async () => {
    const { api, calls, showSession } = preloaded(answered)
    await showSession()

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await act(async () => {})
    expect(calls.map(c => c.path)).toEqual([sessionPath])
  })

  it('reads a subagent anew in a session shown since, rather than take a read from an open that never showed it', async () => {
    const { api, subagentCalls, show, showSession } = preloaded(call =>
      isSubagent(call) && subagentCalls().length === 1
        ? { status: 502, body: { message: 'unreachable' } }
        : answered(call)
    )
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(subagentCalls()).toHaveLength(1))
    await showSession()

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    const shown = show('task-1')
    await waitFor(() =>
      expect(shown.result.current.data).toEqual(sub('task-1'))
    )
    expect(shown.result.current.error).toBeUndefined()
    expect(subagentCalls()).toHaveLength(2)
  })

  it('gives up the read of a subagent opened and left before it was shown', async () => {
    const { api, subagentCalls } = preloaded(hanging)
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    api.preloadSubagentDetail('m1', 's1', 'task-2')
    await waitFor(() => expect(subagentCalls()).toHaveLength(2))
    await waitFor(() => expect(subagentCalls()[0]?.signal.aborted).toBe(true))
    expect(subagentCalls()[1]?.signal.aborted).toBe(false)
  })

  it('reads a subagent again once a read nothing took has ended', async () => {
    const { api, subagentCalls, show } = preloaded(answered)
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(subagentCalls()).toHaveLength(1))
    await act(async () => {})

    api.preloadSubagentDetail('m1', 's1', 'task-1')
    await waitFor(() => expect(subagentCalls()).toHaveLength(2))
    const shown = show('task-1')
    await waitFor(() =>
      expect(shown.result.current.data).toEqual(sub('task-1'))
    )
    expect(subagentCalls()).toHaveLength(2)
  })

  it('shows the refusal of the read it took over', async () => {
    const { api, subagentCalls, show } = preloaded(() => ({
      status: 502,
      body: { message: 'unreachable' },
    }))
    api.preloadSubagentDetail('m1', 's1', 'task-1')
    const shown = show('task-1')
    await waitFor(() => expect(shown.result.current.error).toBeDefined())
    expect(shown.result.current.error).toMatchObject({ message: 'unreachable' })
    expect(shown.result.current.data).toBeUndefined()
    expect(subagentCalls()).toHaveLength(1)
  })
})

// A reader whose connection returns is looking at the list as it stood before.
describe('a listing that got no answer', () => {
  beforeEach(() => {
    FakeSocket.all = []
    vi.useFakeTimers()
  })
  afterEach(() => vi.useRealTimers())

  const retrying = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      {children}
    </SWRConfig>
  )
  const listing = { machines: [], sessions: [] }
  const asks = (calls: Call[]) =>
    calls.filter(c => c.path === '/api/code/sessions').length

  it('is asked for again every five seconds, and shows as soon as one answers', async () => {
    let reachable = false
    const { client, calls } = fakeApi(() => {
      if (!reachable) {
        // How fetch reports a request that never completed.
        throw new TypeError('Failed to fetch')
      }
      return { body: listing }
    })
    const api = createPwCodeApi(client)
    // Read while rendering: SWR re-renders only for what a render reads.
    const { result } = renderHook(
      () => {
        const { data, error } = api.useSessions()
        return { data, error }
      },
      { wrapper: retrying }
    )
    await act(() => vi.advanceTimersByTimeAsync(100))
    expect(asks(calls)).toBe(1)
    expect(result.current.error).toBeDefined()

    // SWR's own retries would have asked two or three times in a minute.
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asks(calls)).toBeGreaterThanOrEqual(12)
    expect(asks(calls)).toBeLessThanOrEqual(13)

    reachable = true
    await act(() => vi.advanceTimersByTimeAsync(5000))
    expect(result.current.data).toEqual(listing)
    expect(result.current.error).toBeUndefined()
  })

  it('keeps to the backoff when the platform answered that it failed', async () => {
    const { client, calls } = fakeApi(() => ({
      status: 500,
      body: { code: 'internal', status: 500 },
    }))
    const api = createPwCodeApi(client)
    renderHook(() => api.useSessions(), { wrapper: retrying })
    await act(() => vi.advanceTimersByTimeAsync(60_000))
    expect(asks(calls)).toBeLessThanOrEqual(5)
  })
})

describe('useHeldSessions', () => {
  it('never asks the machines, and shows the listing once another reader has it', async () => {
    const listing = { machines: [], sessions: [session()] }
    const { client, calls } = fakeApi(() => ({ body: listing }))
    const api = createPwCodeApi(client)
    const wrap = wrapper()
    const held = renderHook(() => api.useHeldSessions(), { wrapper: wrap })
    await act(async () => {})
    expect(held.result.current).toBeUndefined()
    expect(calls).toHaveLength(0)

    renderHook(() => api.useWaitingSessionCount(true), { wrapper: wrap })
    await waitFor(() => expect(held.result.current).toEqual(listing))
    expect(calls).toHaveLength(1)
  })
})

describe('a listing that answers', () => {
  beforeEach(() => {
    FakeSocket.all = []
  })

  // The feed backs off for up to half a minute, and the listing is asked every five seconds.
  it('has a feed that waits to try a machine it shows connected try at once', async () => {
    const { client } = fakeApi(() => ({
      body: {
        machines: [{ id: 'm1', status: 'connected' }],
        sessions: [],
      },
    }))
    const api = createPwCodeApi(client, { openSocket: openFakeSocket })
    const { result } = renderHook(
      () => ({
        list: api.useSessions(),
        feed: api.useSessionEvents(
          'm1',
          's1',
          () => 0,
          () => {}
        ),
      }),
      { wrapper: wrapper() }
    )
    await waitFor(() => expect(result.current.list.data).toBeDefined())
    act(() => lastSocket().open())
    act(() => lastSocket().close())
    expect(feedSockets()).toHaveLength(1)

    await act(async () => {
      await result.current.list.mutate()
    })
    expect(feedSockets()).toHaveLength(2)
  })
})

describe('a session its machine no longer has loaded', () => {
  const running: Schemas['Subagent'] = {
    id: 'task-380',
    description: '/code-review',
    status: 'running',
    startedAt: '2026-11-23T19:44:44Z',
  }
  const notLoaded: Reply = {
    status: 404,
    body: {
      type: 'about:blank',
      title: 'Not Found',
      status: 404,
      detail: 'session is not live; attach it first',
    },
  }

  // An earlier visit, while the subagent ran, cached what the machine said then.
  async function revisit<T>(
    earlier: Reply,
    read: (api: ReturnType<typeof createPwCodeApi>) => T,
    cached: (result: T) => boolean
  ) {
    const { client, answer } = fakeApi(() => earlier)
    const api = createPwCodeApi(client)
    const wrap = wrapper()
    const first = renderHook(() => read(api), { wrapper: wrap })
    await waitFor(() => expect(cached(first.result.current)).toBe(true))
    first.unmount()

    answer(() => notLoaded)
    const rendered: T[] = []
    const second = renderHook(
      () => {
        const result = read(api)
        rendered.push(result)
        return result
      },
      { wrapper: wrap }
    )
    return { second, rendered, answer }
  }

  it('lists none of the subagents an earlier visit cached as running', async () => {
    const { second } = await revisit(
      { body: { subagents: [running] } },
      api => api.useSubagents('m1', 's1', true),
      result => result.subagents.length === 1
    )
    await waitFor(() => expect(second.result.current.subagents).toEqual([]))
  })

  it('draws nothing again for the refusal when there was no list to empty', async () => {
    const read = heldAnswers()
    const { client, calls } = fakeApi(read.answer)
    const api = createPwCodeApi(client)
    let drawn = 0
    const { result } = renderHook(
      () => {
        drawn++
        return api.useSubagents('m1', 's1', true)
      },
      { wrapper: wrapper() }
    )
    await waitFor(() => expect(calls).toHaveLength(1))
    const before = { drawn, subagents: result.current.subagents }
    await act(async () => {
      read.release(notLoaded)
      await new Promise(resolve => setTimeout(resolve, 50))
    })
    expect(drawn).toBe(before.drawn)
    expect(result.current.subagents).toBe(before.subagents)
    expect(result.current.subagents).toEqual([])
  })

  it('lists them again once the machine has the session loaded', async () => {
    const { second, answer } = await revisit(
      { body: { subagents: [running] } },
      api => api.useSubagents('m1', 's1', true),
      result => result.subagents.length === 1
    )
    await waitFor(() => expect(second.result.current.subagents).toEqual([]))

    const done = { ...running, status: 'done', endedAt: '2026-11-23T19:55:25Z' }
    answer(() => ({ body: { subagents: [done] } }))
    act(() => second.result.current.refresh())
    await waitFor(() => expect(second.result.current.subagents).toEqual([done]))
  })

  it('never shows the transcript an earlier visit cached, only why it could not be read', async () => {
    const { second, rendered } = await revisit(
      { body: { ...running, history: [], approvals: [], lastSeq: 3 } },
      api => api.useSubagentDetail('m1', 's1', 'task-380'),
      result => result.data !== undefined
    )
    await waitFor(() => expect(second.result.current.error).toBeDefined())
    expect(second.result.current.data).toBeUndefined()
    expect(rendered.map(r => r.data)).not.toContainEqual(
      expect.objectContaining({ status: 'running' })
    )
  })

  it('keeps the transcript read on this visit when a later read is refused', async () => {
    const done = { ...running, status: 'done', history: [], approvals: [] }
    const { client, answer } = fakeApi(() => ({ body: done }))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => api.useSubagentDetail('m1', 's1', 'task-380'),
      { wrapper: wrapper() }
    )
    await waitFor(() => expect(result.current.data).toEqual(done))

    answer(() => notLoaded)
    act(() => result.current.refresh())
    await waitFor(() => expect(result.current.error).toBeDefined())
    expect(result.current.data).toEqual(done)
  })
})
