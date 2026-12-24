// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeSessionSettingsOptions } from './settingsApi'

type Props = Partial<PwCodeSessionSettingsOptions> &
  Pick<PwCodeSessionSettingsOptions, 'model' | 'allocation' | 'live'>

const ORG = 'org:acme/claude'

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig
      value={{
        provider: () => new Map(),
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      {children}
    </SWRConfig>
  )
}

function setup(answer: (call: Call) => Reply | Promise<Reply> = () => ({})) {
  const fake = fakeApi(answer)
  const api = createPwCodeApi(fake.client)
  const onError = vi.fn()
  const onModePicked = vi.fn()
  const onEffortPicked = vi.fn()
  const onAccountSaved = vi.fn()
  const render = (initial: Props) =>
    renderHook(
      (p: Props) =>
        api.useSessionSettings({
          machine: 'm1',
          sessionId: 's1',
          locked: false,
          onPatched: () => {},
          onError,
          onModePicked,
          onEffortPicked,
          onAccountSaved,
          ...p,
        }),
      { initialProps: initial, wrapper }
    )
  const bodies = () =>
    fake.calls.filter(call => call.method === 'PATCH').map(call => call.body)
  return {
    ...fake,
    api,
    render,
    bodies,
    onError,
    onModePicked,
    onEffortPicked,
    onAccountSaved,
  }
}

describe('updateSessionSettings', () => {
  it("patches the session's settings and answers with its state", async () => {
    const state = { model: ORG, allocation: 'misc' }
    const { api, calls } = setup(() => ({ body: state }))
    const { data } = await api.updateSessionSettings('m1', 's1', {
      effort: 'high',
    })
    expect(data).toEqual(state)
    expect(calls).toMatchObject([
      {
        method: 'PATCH',
        path: '/api/code/machines/m1/sessions/s1/settings',
        body: { effort: 'high' },
      },
    ])
  })
})

describe('useSessionSettings', () => {
  it("shows the session's own model and allocation", () => {
    const { render } = setup()
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    expect(result.current.model.value).toBe(ORG)
    expect(result.current.allocation.value).toBe('misc')
    expect(result.current.model.disabled).toBe(false)
  })

  it('keeps each setting the same from one render to the next until it changes', () => {
    const { render } = setup()
    const props = { model: ORG, allocation: 'misc', effort: 'high', live: true }
    const { result, rerender } = render(props)
    const first = result.current
    rerender({ ...props })
    expect(result.current.model).toBe(first.model)
    expect(result.current.effort).toBe(first.effort)
    expect(result.current.allocation).toBe(first.allocation)
    expect(result.current.account).toBe(first.account)
    expect(result.current.setMode).toBe(first.setMode)

    rerender({ ...props, allocation: 'research' })
    expect(result.current.allocation).not.toBe(first.allocation)
    expect(result.current.allocation.value).toBe('research')
    expect(result.current.model).toBe(first.model)
  })

  it('acts on what the session has now when a pick comes from a setting read before it changed', async () => {
    const { render, bodies } = setup()
    const props = { model: ORG, allocation: 'misc', live: true }
    const { result, rerender } = render(props)
    const { model } = result.current
    rerender({ ...props, allocation: 'research' })
    act(() => model.onChange('org:acme/gpt'))
    await waitFor(() =>
      expect(bodies()).toEqual([
        { model: 'org:acme/gpt', allocation: 'research' },
      ])
    )
  })

  it('patches a model pick, keeping the allocation', async () => {
    const { render, bodies } = setup()
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    act(() => result.current.model.onChange('org:acme/gpt'))
    expect(result.current.model.value).toBe('org:acme/gpt')
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: 'org:acme/gpt', allocation: 'misc' }])
    )
  })

  it('patches an allocation pick with the model', async () => {
    const { render, bodies } = setup()
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    act(() => result.current.allocation.onChange('research'))
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: ORG, allocation: 'research' }])
    )
  })

  it('clears the allocation for Claude and restores it on the way back', async () => {
    const { render, bodies } = setup()
    const { result, rerender } = render({
      model: ORG,
      allocation: 'research',
      live: true,
    })
    act(() => result.current.model.onChange('claude-code/sonnet'))
    await waitFor(() => expect(bodies()).toHaveLength(1))
    rerender({ model: 'claude-code/sonnet', allocation: '', live: true })
    act(() => result.current.model.onChange(ORG))
    await waitFor(() =>
      expect(bodies()).toEqual([
        { model: 'claude-code/sonnet', allocation: '' },
        { model: ORG, allocation: 'research' },
      ])
    )
  })

  it("bills no allocation to the reader's own provider, and restores it on the way back", async () => {
    const { render, bodies } = setup()
    const { result, rerender } = render({
      model: ORG,
      allocation: 'research',
      live: true,
    })
    act(() => result.current.model.onChange('acme/gpt'))
    await waitFor(() => expect(bodies()).toHaveLength(1))
    rerender({ model: 'acme/gpt', allocation: '', live: true })
    act(() => result.current.model.onChange(ORG))
    await waitFor(() =>
      expect(bodies()).toEqual([
        { model: 'acme/gpt', allocation: '' },
        { model: ORG, allocation: 'research' },
      ])
    )
  })

  it("bills no fallback allocation to the reader's own provider", async () => {
    const { render, bodies } = setup()
    const { result } = render({
      model: 'claude-code/sonnet',
      allocation: '',
      nativeAllocation: 'misc',
      live: true,
    })
    act(() => result.current.model.onChange('acme/gpt'))
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: 'acme/gpt', allocation: '' }])
    )
  })

  it.each(['ana:lab/llama', 'claude-code/sonnet'])(
    "restores the allocation a session on the reader's own provider loaded with, after %s clears it",
    async through => {
      const { render, bodies } = setup()
      const { result, rerender } = render({
        model: undefined,
        allocation: undefined,
        live: true,
      })
      rerender({ model: 'josh:local/qwen', allocation: 'research', live: true })
      act(() => result.current.model.onChange(through))
      await waitFor(() => expect(bodies()).toHaveLength(1))
      rerender({ model: through, allocation: '', live: true })
      act(() => result.current.model.onChange(ORG))
      await waitFor(() =>
        expect(bodies()).toEqual([
          { model: through, allocation: '' },
          { model: ORG, allocation: 'research' },
        ])
      )
    }
  )

  it('bills a platform model to the fallback allocation when the session has none', async () => {
    const { render, bodies } = setup()
    const { result } = render({
      model: 'claude-code/sonnet',
      allocation: '',
      nativeAllocation: 'misc',
      live: true,
    })
    act(() => result.current.model.onChange(ORG))
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: ORG, allocation: 'misc' }])
    )
  })

  it.each(['josh:local/qwen', 'claude-code/sonnet'])(
    'bills a switch from %s to the first allocation AI usage can, when neither the session nor the host names one',
    async from => {
      const { api, bodies, calls } = setup(call =>
        call.path === '/api/allocations'
          ? {
              body: [
                { name: 'folder', total: 0, nonChargeable: true },
                {
                  name: 'spent',
                  total: 10,
                  usable: false,
                  unusableReason: 'budget-spent',
                },
                { name: 'research', total: 100 },
              ],
            }
          : {}
      )
      const { result } = renderHook(
        () => ({
          settings: api.useSessionSettings({
            machine: 'm1',
            sessionId: 's1',
            model: from,
            allocation: '',
            locked: false,
            live: true,
            onPatched: () => {},
            onError: () => {},
          }),
          // The page's allocation picker reads the same list once it shows.
          listed: api.useAllocations().data,
        }),
        { wrapper }
      )
      await waitFor(() => expect(result.current.listed).toHaveLength(3))
      act(() => result.current.settings.model.onChange(ORG))
      await waitFor(() =>
        expect(bodies()).toEqual([{ model: ORG, allocation: 'research' }])
      )
      expect(calls.some(c => c.path === '/api/allocations')).toBe(true)
    }
  )

  it('reads no allocations when the host names one', async () => {
    const { render, bodies, calls } = setup()
    const { result } = render({
      model: 'josh:local/qwen',
      allocation: '',
      nativeAllocation: 'misc',
      live: true,
    })
    act(() => result.current.model.onChange(ORG))
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: ORG, allocation: 'misc' }])
    )
    expect(calls.map(c => c.path)).not.toContain('/api/allocations')
  })

  it('bills the fallback allocation the host learns after the session opens', async () => {
    const { render, bodies } = setup()
    const { result, rerender } = render({
      model: 'claude-code/sonnet',
      allocation: '',
      live: true,
    })
    rerender({
      model: 'claude-code/sonnet',
      allocation: '',
      nativeAllocation: 'misc',
      live: true,
    })
    act(() => result.current.model.onChange(ORG))
    await waitFor(() =>
      expect(bodies()).toEqual([{ model: ORG, allocation: 'misc' }])
    )
  })

  it('switches model and account in one patch and remembers the account only once accepted', async () => {
    const turns = heldAnswers()
    const { render, bodies, onAccountSaved } = setup(turns.answer)
    const { result } = render({
      model: ORG,
      allocation: 'research',
      claudeAccount: 'default',
      live: true,
    })
    const { switchAccount } = result.current
    act(() => switchAccount('claude-code/opus', 'work'))
    expect(result.current.model.value).toBe('claude-code/opus')
    expect(result.current.account.value).toBe('work')
    expect(result.current.allocation.value).toBe('')
    act(() => switchAccount('claude-code/sonnet', 'other'))
    await waitFor(() => expect(turns.held).toHaveLength(1))
    expect(onAccountSaved).not.toHaveBeenCalled()
    await act(async () => turns.release({}))
    expect(onAccountSaved).toHaveBeenCalledExactlyOnceWith('work')
    expect(bodies()).toEqual([
      { model: 'claude-code/opus', claudeAccount: 'work', allocation: '' },
    ])
  })

  it('names the account of the CLI that runs the model, and remembers it as that CLI’s', async () => {
    const onAntigravityAccountSaved = vi.fn()
    const { render, bodies, onAccountSaved } = setup()
    const { result } = render({
      model: 'claude-code/opus',
      allocation: undefined,
      claudeAccount: 'work',
      antigravityAccount: 'default',
      live: true,
      onAntigravityAccountSaved,
    })
    const model = 'acp/antigravity/gemini-4-neon'
    act(() => result.current.switchAccount(model, 'home'))
    expect(result.current.antigravityAccount.value).toBe('home')
    expect(result.current.account.value).toBe('work')
    await waitFor(() =>
      expect(onAntigravityAccountSaved).toHaveBeenCalledExactlyOnceWith('home')
    )
    act(() => result.current.antigravityAccount.onChange('spare'))
    await waitFor(() =>
      expect(onAntigravityAccountSaved).toHaveBeenLastCalledWith('spare')
    )
    expect(onAccountSaved).not.toHaveBeenCalled()
    expect(bodies()).toEqual([
      { model, antigravityAccount: 'home', allocation: '' },
      { antigravityAccount: 'spare' },
    ])
  })

  it('takes back the whole switch if the account is refused', async () => {
    const { render, onError, onAccountSaved } = setup(() => ({
      status: 409,
      body: { code: 'claude_sign_in_required' },
    }))
    const { result } = render({
      model: ORG,
      allocation: 'research',
      claudeAccount: 'default',
      live: true,
    })
    act(() => result.current.switchAccount('claude-code/opus', 'work'))
    await waitFor(() => expect(onError).toHaveBeenCalledOnce())
    expect(onAccountSaved).not.toHaveBeenCalled()
    expect(result.current.model.value).toBe(ORG)
    expect(result.current.account.value).toBe('default')
    expect(result.current.allocation.value).toBe('research')
  })

  it('clears the org allocation for a personal provider without changing accounts', async () => {
    const { render, bodies, onAccountSaved } = setup()
    const { result } = render({
      model: ORG,
      allocation: 'research',
      claudeAccount: 'work',
      live: true,
    })
    act(() => result.current.switchAccount('carol:openai/gpt'))
    await waitFor(() => expect(result.current.saving).toBe(false))
    expect(result.current.account.value).toBe('work')
    expect(result.current.allocation.value).toBe('')
    expect(onAccountSaved).not.toHaveBeenCalled()
    expect(bodies()).toEqual([{ model: 'carol:openai/gpt', allocation: '' }])
  })

  it('patches only the account, and reports it once the machine takes it', async () => {
    const { render, bodies, onAccountSaved } = setup()
    const { result } = render({
      model: 'claude-code/sonnet',
      allocation: '',
      claudeAccount: 'default',
      live: true,
    })
    act(() => result.current.account.onChange('work@pw'))
    expect(result.current.account.value).toBe('work@pw')
    expect(onAccountSaved).not.toHaveBeenCalled()
    await waitFor(() =>
      expect(onAccountSaved).toHaveBeenCalledExactlyOnceWith('work@pw')
    )
    expect(bodies()).toEqual([{ claudeAccount: 'work@pw' }])
  })

  it('does not report an account the machine refuses', async () => {
    const refused = {
      message: 'sign in first',
      code: 'claude_sign_in_required',
    }
    const { render, onError, onAccountSaved } = setup(() => ({
      status: 409,
      body: refused,
    }))
    const { result } = render({
      model: 'claude-code/sonnet',
      allocation: '',
      claudeAccount: 'default',
      live: true,
    })
    act(() => result.current.account.onChange('work@pw'))
    await waitFor(() => expect(onError).toHaveBeenCalledWith(refused))
    await act(async () => {})
    expect(onAccountSaved).not.toHaveBeenCalled()
    expect(result.current.account.value).toBe('default')
  })

  it('patches only an effort pick, reporting it as it is sent', async () => {
    const { render, bodies, onEffortPicked } = setup()
    const { result, rerender } = render({
      model: ORG,
      allocation: 'misc',
      effort: '',
      live: true,
    })
    expect(result.current.effort.value).toBe('')
    act(() => result.current.effort.onChange('high'))
    expect(result.current.effort.value).toBe('high')
    expect(onEffortPicked).toHaveBeenCalledExactlyOnceWith('high')
    await waitFor(() => expect(bodies()).toEqual([{ effort: 'high' }]))

    rerender({ model: ORG, allocation: 'misc', effort: 'high', live: true })
    act(() => result.current.effort.onChange('low'))
    await waitFor(() =>
      expect(bodies()).toEqual([{ effort: 'high' }, { effort: 'low' }])
    )
    expect(onEffortPicked).toHaveBeenLastCalledWith('low')
  })

  it('keeps effort open while it saves, sending picks made meanwhile in order, newest last', async () => {
    const turns = heldAnswers()
    const { render, bodies } = setup(turns.answer)
    const { result, rerender } = render({
      model: ORG,
      allocation: 'misc',
      effort: 'high',
      live: true,
    })
    act(() => result.current.effort.onChange('xhigh'))
    expect(result.current.effort.disabled).toBe(false)
    expect(result.current.model.disabled).toBe(true)
    act(() => result.current.effort.onChange('max'))
    act(() => result.current.effort.onChange('low'))
    expect(result.current.effort.value).toBe('low')
    await waitFor(() => expect(bodies()).toHaveLength(1))

    await act(async () => turns.held[0]?.({}))
    await waitFor(() =>
      expect(bodies()).toEqual([{ effort: 'xhigh' }, { effort: 'low' }])
    )
    // The session reports the first save while the newest is still on its way.
    rerender({ model: ORG, allocation: 'misc', effort: 'xhigh', live: true })
    expect(result.current.effort.value).toBe('low')

    await act(async () => turns.held[1]?.({}))
    rerender({ model: ORG, allocation: 'misc', effort: 'low', live: true })
    expect(result.current.effort.value).toBe('low')
  })

  it('keeps the other pickers shut until every save in flight ends', async () => {
    const turns = heldAnswers()
    const { render, bodies } = setup(turns.answer)
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    act(() => result.current.model.onChange('org:acme/gpt'))
    act(() => result.current.effort.onChange('high'))
    await waitFor(() => expect(bodies()).toHaveLength(2))
    await act(async () => turns.held[1]?.({}))
    expect(result.current.saving).toBe(true)
    expect(result.current.model.disabled).toBe(true)

    await act(async () => turns.held[0]?.({}))
    await waitFor(() => expect(result.current.saving).toBe(false))
    expect(result.current.model.disabled).toBe(false)
  })

  it('disables the pickers while the session cannot take a change', async () => {
    const { render, bodies } = setup()
    const { result, rerender } = render({
      model: ORG,
      allocation: undefined,
      live: false,
    })
    expect(result.current.model.disabled).toBe(true)
    expect(result.current.effort.disabled).toBe(true)
    await act(() => result.current.switchAccount('claude-code/opus', 'work'))
    rerender({ model: ORG, allocation: undefined, live: true, locked: true })
    expect(result.current.allocation.disabled).toBe(true)
    expect(result.current.account.disabled).toBe(true)
    await act(() => result.current.switchAccount('claude-code/opus', 'work'))
    expect(bodies()).toEqual([])
  })

  it('takes a refused pick back to what the session has and says why', async () => {
    const refused = { message: 'nope', code: 'bad_request' }
    const { render, onError } = setup(() => ({ status: 400, body: refused }))
    const { result } = render({ model: ORG, allocation: undefined, live: true })
    act(() => result.current.model.onChange('org:acme/gpt'))
    expect(result.current.model.value).toBe('org:acme/gpt')
    await waitFor(() => {
      expect(onError).toHaveBeenCalledExactlyOnceWith(refused)
      expect(result.current.model.value).toBe(ORG)
    })
  })

  it('takes a pick back and frees the pickers when its save gets no answer', async () => {
    const offline = new TypeError('Failed to fetch')
    const { render, onError } = setup(() => Promise.reject(offline))
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    act(() => result.current.model.onChange('org:acme/gpt'))
    await waitFor(() => {
      expect(onError).toHaveBeenCalledExactlyOnceWith(offline)
      expect(result.current.model.value).toBe(ORG)
      expect(result.current.saving).toBe(false)
    })
    expect(result.current.model.disabled).toBe(false)
  })

  it('patches a mode, reporting every one as it is sent', async () => {
    const { render, bodies, onModePicked } = setup()
    const { result } = render({ model: ORG, allocation: 'misc', live: true })
    act(() => result.current.setMode('read-only'))
    act(() => result.current.setMode('plan'))
    act(() => result.current.setMode('bypass-permissions'))
    expect(onModePicked.mock.calls).toEqual([
      ['read-only'],
      ['bypass-permissions'],
    ])
    await waitFor(() =>
      expect(bodies()).toEqual([
        { permissionMode: 'read-only' },
        { permissionMode: 'bypass-permissions' },
      ])
    )
  })

  it('reports each save the machine takes', async () => {
    const onPatched = vi.fn()
    const { render, bodies } = setup()
    const { result } = render({
      model: ORG,
      allocation: 'misc',
      live: true,
      onPatched,
    })
    act(() => result.current.allocation.onChange('research'))
    await waitFor(() => expect(onPatched).toHaveBeenCalledOnce())
    expect(bodies()).toHaveLength(1)
  })
})
