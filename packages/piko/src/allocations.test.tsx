// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig, unstable_serialize } from 'swr'
import { IntlProvider } from 'use-intl'
import agents from '../locales/en/agents.json'
import es from '../locales/es/agents.json'
import { fakeApi } from '../test/fakeApi'
import {
  aiAllocations,
  allocationChoice,
  allocationProblem,
  allocationsForType,
  allocationUsage,
  billsAllocation,
  type PwCodeAllocationProblem,
  useModelAllocations,
} from './allocations'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'

type Allocation = Schemas['Allocation']

const allocation = (over: Partial<Allocation> = {}): Allocation => ({
  name: 'research',
  total: 500,
  used: 120,
  unit: 'USD',
  ...over,
})

describe('allocationsForType', () => {
  const unrestricted = allocation({ name: 'open' })
  const ai = allocation({ name: 'ai', allowed: ['ai'] })
  const cloud = allocation({ name: 'cloud', allowed: ['aws'] })
  const folder = allocation({ name: 'folder', nonChargeable: true })

  it('keeps the allocations that may fund the type, an empty list funding any', () => {
    expect(
      allocationsForType([unrestricted, ai, cloud, folder], 'aws')
    ).toEqual([unrestricted, cloud])
    expect(aiAllocations([unrestricted, ai, cloud, folder])).toEqual([
      unrestricted,
      ai,
    ])
  })

  it('drops only a folder when no type is asked for', () => {
    expect(allocationsForType([unrestricted, ai, cloud, folder])).toEqual([
      unrestricted,
      ai,
      cloud,
    ])
  })
})

describe('billsAllocation', () => {
  it.each([
    ['org:openai/gpt-5', true],
    ['carol:local/qwen', false],
    ['claude-code/sonnet', false],
    [null, false],
    [undefined, false],
  ])('%s: %s', (model, bills) => {
    expect(billsAllocation(model)).toBe(bills)
  })
})

describe('allocationProblem', () => {
  it.each([
    [{ usable: false, unusableReason: 'no-budget' }, 'noBudget'],
    [{ usable: false, unusableReason: 'no-active-period' }, 'noActivePeriod'],
    [{ usable: false, unusableReason: 'budget-spent' }, 'budgetSpent'],
    [{ usable: false, unusableReason: 'no-access' }, 'noAccess'],
    [{ usable: false, unusableReason: 'over-threshold' }, 'budgetExceeded'],
    [{ usable: false }, 'budgetExceeded'],
    [{ usable: true }, null],
    [{}, null],
  ] as const)('%o: %s', (a, problem) => {
    expect(allocationProblem(a, false)).toBe(problem)
  })

  it('refuses one not rated in USD only where USD is required, saying so first', () => {
    const credits = { ratedInUsd: false, usable: false } as const
    expect(allocationProblem(credits, true)).toBe('notRatedInUsd')
    expect(allocationProblem({ ratedInUsd: false }, false)).toBeNull()
  })
})

describe('allocationUsage', () => {
  it('counts the larger of the spend and its estimate, in the unit or USD', () => {
    const amount = (n: number) => n.toFixed(1)
    expect(allocationUsage(allocation({ estimatedUsed: 130 }), amount)).toBe(
      '130.0 / 500.0 USD'
    )
    expect(allocationUsage(allocation({ unit: 'SU', used: 9 }), amount)).toBe(
      '9.0 / 500.0 SU'
    )
    expect(allocationUsage({ total: 1, unit: '' }, amount)).toBe(
      '0.0 / 1.0 USD'
    )
  })
})

describe('allocationChoice', () => {
  const say = (problem: PwCodeAllocationProblem) => `[${problem}]`
  const amount = String

  it('offers a usable allocation with its spend', () => {
    expect(
      allocationChoice(allocation(), {
        requireUsd: false,
        describe: say,
        amount,
      })
    ).toEqual({
      value: 'research',
      label: 'research',
      description: '120 / 500 USD',
      disabled: false,
    })
  })

  it('lists one usage cannot bill, disabled, saying why before its spend', () => {
    expect(
      allocationChoice(
        allocation({ usable: false, unusableReason: 'budget-spent' }),
        { requireUsd: false, describe: say, amount }
      )
    ).toMatchObject({
      description: '[budgetSpent] · 120 / 500 USD',
      disabled: true,
    })
  })
})

describe('useModelAllocations', () => {
  function renderAllocations(
    model: string | undefined,
    { locale = 'en' as 'en' | 'es', listed = [] as Allocation[] } = {}
  ) {
    const fake = fakeApi(() => ({ body: listed }))
    const api = createPwCodeApi(fake.client)
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <IntlProvider
        locale={locale}
        messages={{ agents: locale === 'es' ? es : agents }}
      >
        <SWRConfig value={{ provider: () => cache, dedupingInterval: 0 }}>
          {children}
        </SWRConfig>
      </IntlProvider>
    )
    const hook = renderHook(
      (m: string | undefined) => useModelAllocations(api, m),
      { wrapper, initialProps: model }
    )
    return { ...fake, ...hook, cache }
  }

  it('reads none for a model that bills none', async () => {
    const { result, calls } = renderAllocations('claude-code/sonnet')
    await act(async () => {})
    expect(result.current).toEqual([])
    expect(calls).toEqual([])
  })

  it("offers an organization model's AI allocations, each saying why it can't bill", async () => {
    const { result, calls, cache } = renderAllocations('org:openai/gpt-5', {
      listed: [
        allocation({ name: 'research', used: 1234.567 }),
        allocation({
          name: 'spent',
          usable: false,
          unusableReason: 'budget-spent',
        }),
        allocation({ name: 'credits', ratedInUsd: false, unit: 'SU' }),
        allocation({ name: 'cloud', allowed: ['aws'] }),
        allocation({ name: 'folder', nonChargeable: true }),
      ],
    })
    expect(result.current).toBeUndefined()
    await waitFor(() => expect(result.current).toHaveLength(3))
    expect(result.current).toEqual([
      {
        value: 'research',
        label: 'research',
        description: '1,234.57 / 500 USD',
        disabled: false,
      },
      {
        value: 'spent',
        label: 'spent',
        description: 'Budget used up · 120 / 500 USD',
        disabled: true,
      },
      {
        value: 'credits',
        label: 'credits',
        description: '120 / 500 SU',
        disabled: false,
      },
    ])
    expect(calls).toMatchObject([{ method: 'GET', path: '/api/allocations' }])
    expect(
      cache.has(unstable_serialize(['api', '/api/allocations', undefined]))
    ).toBe(true)
  })

  it("says why in the reader's language", async () => {
    const { result } = renderAllocations('org:openai/gpt-5', {
      locale: 'es',
      listed: [
        allocation({ usable: false, unusableReason: 'no-access', used: 0.5 }),
      ],
    })
    await waitFor(() =>
      expect(result.current?.[0]?.description).toBe(
        'No compartida contigo para facturar · 0,5 / 500 USD'
      )
    )
  })
})
