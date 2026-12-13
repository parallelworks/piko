// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeClient } from './apiClient'
import { createQuery } from './query'

export function skillsApi(client: PwCodeClient) {
  const useQuery = createQuery(client)

  /** What /skills shows in the session, read when `enabled`. */
  function useSessionSkills(machine: string, id: string, enabled: boolean) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/skills',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false }
    )
  }

  return { useSessionSkills }
}
