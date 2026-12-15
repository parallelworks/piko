import { isOrgModel } from '@parallelworks/ui/ai/headless'
import { useMemo } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'

type Allocation = Schemas['Allocation']
type ResourceType = NonNullable<Allocation['allowed']>[number]

/** Allocations that may fund `allows`; an empty allowed list means
 *  unrestricted. Non-chargeable allocations fund nothing directly. */
export function allocationsForType<
  A extends Pick<Allocation, 'nonChargeable' | 'allowed'>,
>(allocations: readonly A[], allows?: string): A[] {
  return allocations.filter(
    a =>
      !a.nonChargeable &&
      (!allows ||
        !a.allowed?.length ||
        a.allowed.includes(allows as ResourceType))
  )
}

/** The allocations AI usage can bill: the gateway refuses a folder or one
 *  restricted to other resource types. */
export function aiAllocations<
  A extends Pick<Allocation, 'nonChargeable' | 'allowed'>,
>(allocations: readonly A[]): A[] {
  return allocationsForType(allocations, 'ai')
}

/** `allocations` as `defaultAllocation` chooses among them: those AI usage
 *  can bill, each disabled while new usage cannot. */
export function chatAllocations(
  allocations: readonly Allocation[]
): { name: string; total: number; disabled: boolean }[] {
  return aiAllocations(allocations).map(a => ({
    name: a.name,
    total: a.total,
    disabled: allocationProblem(a, false) !== null,
  }))
}

/** An organization model, which the platform bills to an allocation; the
 *  gateway refuses one without it. */
export function billsAllocation(model: string | null | undefined): boolean {
  return isOrgModel(model)
}

/** Why new usage cannot bill an allocation. */
export type PwCodeAllocationProblem =
  | 'notRatedInUsd'
  | 'noBudget'
  | 'noActivePeriod'
  | 'budgetSpent'
  | 'noAccess'
  | 'budgetExceeded'

/** Why new usage cannot bill `a`, or null when it can. Where `requireUsd`,
 *  one not rated in USD cannot. */
export function allocationProblem(
  a: Pick<Allocation, 'usable' | 'ratedInUsd' | 'unusableReason'>,
  requireUsd: boolean
): PwCodeAllocationProblem | null {
  if (requireUsd && a.ratedInUsd === false) {
    return 'notRatedInUsd'
  }
  if (a.usable !== false) {
    return null
  }
  switch (a.unusableReason) {
    case 'no-budget':
      return 'noBudget'
    case 'no-active-period':
      return 'noActivePeriod'
    case 'budget-spent':
      return 'budgetSpent'
    case 'no-access':
      return 'noAccess'
    default:
      return 'budgetExceeded'
  }
}

/** What `a` has spent of its budget, `used / total unit`, each amount as
 *  `amount` writes it. */
export function allocationUsage(
  a: Pick<Allocation, 'used' | 'estimatedUsed' | 'total' | 'unit'>,
  amount: (value: number) => string
): string {
  const used = Math.max(a.used ?? 0, a.estimatedUsed ?? 0)
  return `${amount(used)} / ${amount(a.total)} ${a.unit || 'USD'}`
}

/** An allocation as a picker offers it. */
export interface PwCodeAllocationChoice {
  value: string
  label: string
  /** Its spend, after why it cannot be billed when it cannot. */
  description: string
  disabled: boolean
}

/** `a` as a picker offers it: one usage cannot bill stays listed, disabled,
 *  saying why. */
export function allocationChoice(
  a: Pick<
    Allocation,
    | 'name'
    | 'usable'
    | 'ratedInUsd'
    | 'unusableReason'
    | 'used'
    | 'estimatedUsed'
    | 'total'
    | 'unit'
  >,
  {
    requireUsd,
    describe,
    amount,
  }: {
    requireUsd: boolean
    /** Says why in the reader's language. */
    describe: (problem: PwCodeAllocationProblem) => string
    amount: (value: number) => string
  }
): PwCodeAllocationChoice {
  const problem = allocationProblem(a, requireUsd)
  const usage = allocationUsage(a, amount)
  return {
    value: a.name,
    label: a.name,
    description: problem ? `${describe(problem)} · ${usage}` : usage,
    disabled: problem !== null,
  }
}

/** The allocations the model may bill, as a picker offers them in the
 *  reader's language: none for a model that bills none, and undefined while
 *  they load. Which one is chosen first is the host's. */
export function useModelAllocations(
  api: Pick<PwCodeApi, 'useAllocations'>,
  model: string | null | undefined
): PwCodeAllocationChoice[] | undefined {
  const bills = billsAllocation(model)
  const { data } = api.useAllocations(bills)
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  return useMemo(() => {
    if (!bills) {
      return []
    }
    if (!data) {
      return undefined
    }
    const describe = (problem: PwCodeAllocationProblem) =>
      t(`allocation.${problem}`)
    const amount = (value: number) =>
      format.number(value, { maximumFractionDigits: 2 })
    return aiAllocations(data).map(a =>
      allocationChoice(a, { requireUsd: false, describe, amount })
    )
  }, [bills, data, t, format])
}
