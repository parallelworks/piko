import { defaultAllocation, defaultModel } from '@parallelworks/ui/ai/headless'
import { useMemo } from 'react'
import type { PwCodePlatformModels } from './accountApi'
import {
  aiAllocations,
  allocationProblem,
  billsAllocation,
} from './allocations'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'

/** The platform model and allocation the AI chat selects, for a host with no
 *  chat to take them from. They fit `useStartModel`'s `platform`, and the
 *  allocation `useSessionSettings`'s `nativeAllocation`. */
export interface PwCodePlatformDefaults {
  /** The platform's models, as `useModelPicker`'s `platform` takes them. */
  list: PwCodePlatformModels
  /** The models once they load; undefined while they load or when they failed to. */
  models: Schemas['ModelEntry'][] | undefined
  /** The chat model last chosen while the list still offers it, else the
   *  first whose provider has no issue, else the first; null until the list loads. */
  model: string | null
  /** The allocation `model` bills: the first it can charge, once the
   *  allocations load; none for a model that bills none. */
  allocation: string | null
}

export function usePlatformDefaults(
  api: Pick<PwCodeApi, 'usePlatformModels' | 'useAllocations'>,
  {
    stored,
  }: {
    /** The chat model last chosen, saved under `chatModelPreference`. */
    stored: string | null | undefined
  }
): PwCodePlatformDefaults {
  const list = api.usePlatformModels()
  const model = defaultModel({
    models: list.models,
    providerIssues: list.providerIssues,
    current: null,
    stored: stored ?? null,
  })
  const { data } = api.useAllocations(billsAllocation(model))
  const allocations = useMemo(
    () =>
      data
        ? aiAllocations(data).map(a => ({
            name: a.name,
            total: a.total,
            disabled: allocationProblem(a, false) !== null,
          }))
        : undefined,
    [data]
  )
  return {
    list,
    models: list.loaded && !list.error ? list.models : undefined,
    model,
    allocation: defaultAllocation({ model, allocations, current: null }),
  }
}
