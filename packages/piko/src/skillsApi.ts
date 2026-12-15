// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeApi } from './createPwCodeApi'
import { createQuery } from './query'

/** The skills panel's calls, built apart from `createPwCodeApi` so a host loads them with the panel. */
export function createPwCodeSkillsApi({
  client,
  runSlashAction,
}: Pick<PwCodeApi, 'client' | 'runSlashAction'>) {
  const useQuery = createQuery(client)

  /** What /skills shows in the session, read when `enabled`. */
  function useSessionSkills(machine: string, id: string, enabled: boolean) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/skills',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false }
    )
  }

  return { useSessionSkills, runSlashAction }
}

export type PwCodeSkillsApi = ReturnType<typeof createPwCodeSkillsApi>
