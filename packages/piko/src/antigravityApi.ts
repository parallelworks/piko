// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeClient, PwCodeQuery, Schemas } from './apiClient'
import { createQuery } from './query'

type AntigravityModels = Schemas['AgentAntigravityModel'][] | null

const cache = { dedupingInterval: 60_000, revalidateOnFocus: false }

const modelsPath = '/api/code/machines/{machine}/antigravity/models'

export function antigravityApi(client: PwCodeClient) {
  const useQuery = createQuery(client)

  /** The models the Google AI plan signed in to the machine's Antigravity CLI
   *  offers: none on a machine without it, or whose pw predates it. */
  function useAntigravityModels(
    machine: string,
    enabled: boolean,
    refresh = false
  ): PwCodeQuery<AntigravityModels> {
    return useQuery(
      modelsPath,
      enabled && machine
        ? { params: { path: { machine }, query: { refresh } } }
        : null,
      cache
    )
  }

  return { useAntigravityModels }
}
