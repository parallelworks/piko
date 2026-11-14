// @vitest-environment jsdom
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { usePlatformDefaults } from './platformDefaults'
import { useStartModel } from './startSession'

const listed = '/api/openai/v1/models'
const allocationsPath = '/api/allocations'

const model = (id: string, provider_name: string) => ({
  id,
  object: 'model',
  created: 0,
  owned_by: 'x',
  tool_calling_mode: 'native' as const,
  provider_name,
})
const gpt = model('org:openai/gpt-5', 'org-openai')
const glm = model('zai/glm-5', 'zai')
const sonnet = model('admin:anthropic/sonnet', 'my-anthropic')
const brokenKey = {
  provider: 'Org OpenAI',
  provider_name: 'org-openai',
  status: 'unauthorized' as const,
}

const allocation = (
  name: string,
  over: Partial<Schemas['Allocation']> = {}
): Schemas['Allocation'] => ({
  name,
  total: 100,
  unit: 'USD',
  allowed: [],
  ...over,
})
const allocations = [
  allocation('folder', { nonChargeable: true }),
  allocation('cloud-only', { allowed: ['aws'] }),
  allocation('spent', { usable: false, unusableReason: 'budget-spent' }),
  allocation('research'),
  allocation('second'),
]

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

function render(
  answer: (call: Call) => Reply | Promise<Reply>,
  stored: string | null = null
) {
  const fake = fakeApi(answer)
  const api = createPwCodeApi(fake.client)
  const hook = renderHook(
    ({ saved }: { saved: string | null }) =>
      usePlatformDefaults(api, { stored: saved }),
    { wrapper, initialProps: { saved: stored } }
  )
  return { ...fake, ...hook, api }
}

const platform =
  (models: unknown[], provider_issues: unknown[] = []) =>
  (call: Call): Reply => {
    if (call.path === listed) {
      return { body: { object: 'list', data: models, provider_issues } }
    }
    if (call.path === allocationsPath) {
      return { body: allocations }
    }
    return { status: 404 }
  }

describe('usePlatformDefaults', () => {
  it('selects nothing until the models load, then the first, billed to the first allocation it can charge', async () => {
    const { result } = render(platform([gpt, glm]))
    expect(result.current).toMatchObject({
      models: undefined,
      model: null,
      allocation: null,
    })
    await waitFor(() => expect(result.current.allocation).toBe('research'))
    expect(result.current).toMatchObject({
      models: [gpt, glm],
      model: gpt.id,
    })
  })

  it('passes over a model whose connection cannot serve it', async () => {
    const { result, calls } = render(platform([gpt, glm], [brokenKey]))
    await waitFor(() => expect(result.current.model).toBe(glm.id))
    expect(result.current.list.providerIssues).toEqual([brokenKey])
    expect(result.current.allocation).toBeNull()
    expect(calls.map(c => c.path)).not.toContain(allocationsPath)
  })

  it('selects the chat model last chosen while the list still offers it', async () => {
    const { result, rerender } = render(platform([gpt, glm, sonnet]), glm.id)
    await waitFor(() => expect(result.current.model).toBe(glm.id))
    rerender({ saved: 'gone/model' })
    expect(result.current.model).toBe(gpt.id)
    await waitFor(() => expect(result.current.allocation).toBe('research'))
  })

  it('has no models to offer from a list that failed to load', async () => {
    const { result } = render(() => ({
      status: 502,
      body: { code: 'bad_gateway' },
    }))
    await waitFor(() => expect(result.current.list.loaded).toBe(true))
    expect(result.current).toMatchObject({
      models: undefined,
      model: null,
      allocation: null,
    })
  })

  it("starts a session on the chat's model and allocation for a host without a chat", async () => {
    const fake = fakeApi(platform([gpt, glm]))
    const api = createPwCodeApi(fake.client)
    const { result } = renderHook(
      () =>
        useStartModel(api, {
          machine: { id: 'm1' },
          platform: usePlatformDefaults(api, { stored: null }),
          last: {},
          account: { saved: undefined, remember: () => {} },
          handedOff: false,
        }),
      { wrapper }
    )
    await waitFor(() =>
      expect(result.current).toMatchObject({
        model: gpt.id,
        allocation: 'research',
      })
    )
  })
})
