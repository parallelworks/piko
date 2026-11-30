// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { createTranslator, IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import { fakeApi } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import en from './locales/en'
import {
  sandboxMenuItems,
  tryResumeSandbox,
  useSandboxActions,
  useSandboxProgress,
} from './sandboxActions'
import type { PwCodeSandboxConfirmation } from './sandboxSources'

const english = createTranslator({
  locale: 'en',
  messages: { agents },
  namespace: 'agents',
})

function wrapper({ children }: { children: ReactNode }) {
  return (
    <IntlProvider locale='en' timeZone='UTC' messages={en}>
      <SWRConfig
        value={{
          provider: () => new Map(),
          shouldRetryOnError: false,
          dedupingInterval: 0,
        }}
      >
        {children}
      </SWRConfig>
    </IntlProvider>
  )
}

const pod = (state: string, over: Partial<Schemas['AgentMachine']> = {}) => ({
  id: 'm1',
  name: 'live test',
  kind: 'pod' as const,
  owner: 'carol',
  status: 'connected' as const,
  claudeCodeAllowed: false,
  sandbox: {
    cluster: 'kind-dev',
    namespace: 'team-a',
    size: 'small',
    state,
    sources: [],
  },
  ...over,
})

/** A confirm the test answers, and the request it was asked. */
function asked() {
  const state: {
    request?: PwCodeSandboxConfirmation
    answer: () => Promise<void>
    dismiss: () => void
  } = { answer: async () => {}, dismiss: () => {} }
  const confirm = vi.fn(
    (request: PwCodeSandboxConfirmation) =>
      new Promise<unknown>(resolve => {
        state.request = request
        state.answer = async () => {
          await request.onConfirm()
          resolve(true)
        }
        state.dismiss = () => resolve(false)
      })
  )
  return { confirm, state }
}

describe('sandboxMenuItems', () => {
  const actions = { running: null, stop: vi.fn(), remove: vi.fn() }

  it('downloads, stops and deletes a running sandbox', () => {
    const items = sandboxMenuItems(pod('running'), actions, english)
    expect(items.map(i => i.action)).toEqual(['download', 'stop', 'delete'])
    expect(items[0]).toMatchObject({
      label: english('sandbox.downloadWorkDirectory'),
      href: '/api/code/sandboxes/m1/files?path=',
    })
  })

  it('only deletes a stopped one, holds them while one runs, and offers nothing for another machine', () => {
    expect(
      sandboxMenuItems(pod('stopped'), actions, english).map(i => i.action)
    ).toEqual(['delete'])
    const busy = sandboxMenuItems(
      pod('starting'),
      { ...actions, running: 'stop' },
      english
    )
    expect(busy.map(i => ('disabled' in i ? i.disabled : null))).toEqual([
      true,
      true,
    ])
    expect(
      sandboxMenuItems({ ...pod('running'), kind: 'cloud' }, actions, english)
    ).toEqual([])
    expect(sandboxMenuItems(undefined, actions, english)).toEqual([])
  })
})

describe('tryResumeSandbox', () => {
  it('says why the platform didn’t take it, or nothing answered, and takes it otherwise', async () => {
    const onRefusal = vi.fn()
    const offline = new TypeError('Failed to fetch')
    const api = {
      resumeSandbox: vi.fn().mockRejectedValueOnce(offline),
    }
    expect(await tryResumeSandbox(api, 'm1', onRefusal)).toBe(false)
    expect(onRefusal).toHaveBeenCalledWith(offline)
    api.resumeSandbox.mockResolvedValueOnce({ error: { code: 'forbidden' } })
    expect(await tryResumeSandbox(api, 'm1', onRefusal)).toBe(false)
    expect(onRefusal).toHaveBeenLastCalledWith({ code: 'forbidden' })
    api.resumeSandbox.mockResolvedValueOnce({ data: pod('starting') })
    expect(await tryResumeSandbox(api, 'm1', onRefusal)).toBe(true)
    expect(onRefusal).toHaveBeenCalledTimes(2)
  })
})

describe('useSandboxActions', () => {
  function render() {
    const { confirm, state } = asked()
    const host = {
      api: {
        stopSandbox: vi.fn().mockResolvedValue({ data: pod('stopped') }),
        resumeSandbox: vi.fn().mockResolvedValue({ data: pod('starting') }),
        deleteSandbox: vi.fn().mockResolvedValue({ data: undefined }),
      },
      confirm,
      notify: vi.fn(),
      onRefusal: vi.fn(),
      onChanged: vi.fn(),
      showStart: vi.fn(),
    }
    const hook = renderHook(
      () => useSandboxActions({ ...host, machine: pod('running') }),
      { wrapper }
    )
    return { ...hook, host, asked: state }
  }

  it('stops only once asked, holding the other actions until it is answered', async () => {
    const { result, host, asked } = render()
    act(() => result.current.stop())
    expect(result.current.holding).toBe(true)
    expect(asked.request).toMatchObject({
      title: english('sandbox.stopTitle', { name: 'live test' }),
      confirmLabel: english('sandbox.stop'),
      destructive: false,
    })
    expect(host.api.stopSandbox).not.toHaveBeenCalled()
    await act(() => asked.answer())
    expect(host.api.stopSandbox).toHaveBeenCalledWith('m1')
    expect(host.notify).toHaveBeenCalledWith(
      english('sandbox.stopped', { name: 'live test' })
    )
    expect(host.onChanged).toHaveBeenCalled()
    expect(result.current.holding).toBe(false)
  })

  it('passes a refused stop back to its dialog, rather than saying it stopped', async () => {
    const { result, host, asked } = render()
    host.api.stopSandbox.mockResolvedValueOnce({ error: { code: 'forbidden' } })
    act(() => result.current.stop())
    await expect(asked.request?.onConfirm()).rejects.toEqual({
      code: 'forbidden',
    })
    expect(host.notify).not.toHaveBeenCalled()
    expect(host.onChanged).not.toHaveBeenCalled()
  })

  it('leaves for the start page once deleted, and holds nothing once a dialog is dismissed', async () => {
    const { result, host, asked } = render()
    act(() => result.current.remove())
    expect(asked.request?.destructive).toBe(true)
    await act(async () => asked.dismiss())
    expect(result.current.holding).toBe(false)
    expect(host.api.deleteSandbox).not.toHaveBeenCalled()
    act(() => result.current.remove())
    await act(() => asked.answer())
    expect(host.api.deleteSandbox).toHaveBeenCalledWith('m1')
    expect(host.showStart).toHaveBeenCalled()
  })
})

describe('useSandboxProgress', () => {
  const status = (state: string, sessionId?: string) => ({
    machine: {
      ...pod(state),
      sandbox: { ...pod(state).sandbox, ...(sessionId ? { sessionId } : {}) },
    },
    progress: { phase: state === 'running' ? 'running' : 'starting' },
  })

  it('opens its first session once it runs, but not while a dialog is being answered', async () => {
    let read = status('starting')
    const fake = fakeApi(() => ({ body: read }))
    const api = createPwCodeApi(fake.client)
    const { confirm, state } = asked()
    const openSession = vi.fn()
    const { result } = renderHook(
      () =>
        useSandboxProgress({
          api,
          machine: 'm1',
          confirm,
          notify: vi.fn(),
          onRefusal: vi.fn(),
          showStart: vi.fn(),
          openSession,
        }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.page?.kind).toBe('starting'))
    expect(result.current.where).toBe(
      english('sandbox.where', {
        namespace: 'team-a',
        cluster: 'kind-dev',
        size: 'small',
      })
    )
    act(() => result.current.actions.remove())
    read = status('running', 's-1')
    await waitFor(() => expect(result.current.page?.kind).toBe('opening'), {
      timeout: 5000,
    })
    expect(openSession).not.toHaveBeenCalled()
    await act(async () => state.dismiss())
    await waitFor(() => expect(openSession).toHaveBeenCalledWith('s-1'))
    expect(openSession).toHaveBeenCalledTimes(1)
  })

  it('opens no session of a sandbox deleted while it started', async () => {
    let read = status('starting')
    const fake = fakeApi(() => ({ body: read }))
    const api = createPwCodeApi(fake.client)
    const { confirm, state } = asked()
    const openSession = vi.fn()
    const showStart = vi.fn()
    const { result } = renderHook(
      () =>
        useSandboxProgress({
          api,
          machine: 'm1',
          confirm,
          notify: vi.fn(),
          onRefusal: vi.fn(),
          showStart,
          openSession,
        }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.page?.kind).toBe('starting'))
    act(() => result.current.actions.remove())
    read = status('running', 's-1')
    await waitFor(() => expect(result.current.page?.kind).toBe('opening'), {
      timeout: 5000,
    })
    await act(() => state.answer())
    expect(showStart).toHaveBeenCalled()
    expect(result.current.actions.holding).toBe(false)
    expect(openSession).not.toHaveBeenCalled()
  })

  it('takes a sandbox deleted meanwhile as gone', async () => {
    const fake = fakeApi(() => ({
      status: 404,
      body: { code: 'agents_machine_not_found', message: 'gone' },
    }))
    const api = createPwCodeApi(fake.client)
    const { result } = renderHook(
      () =>
        useSandboxProgress({
          api,
          machine: 'm1',
          confirm: vi.fn(async () => true),
          notify: vi.fn(),
          onRefusal: vi.fn(),
          showStart: vi.fn(),
          openSession: vi.fn(),
        }),
      { wrapper }
    )
    await waitFor(() => expect(result.current.gone).toBe(true))
    expect(result.current.announcement).toBe(english('sandbox.goneTitle'))
  })
})
