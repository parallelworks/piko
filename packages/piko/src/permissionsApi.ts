// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeResult } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { createQuery } from './query'

/** The permissions panel's calls, built apart from `createPwCodeApi` so a host loads them with the panel. */
export function createPwCodePermissionsApi({
  client,
}: Pick<PwCodeApi, 'client'>) {
  const useQuery = createQuery(client)

  /** What /permissions lists in the session, read when `enabled`. */
  function useSessionPermissionRules(
    machine: string,
    id: string,
    enabled: boolean
  ) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/permission-rules',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false }
    )
  }

  /** The reviewer's denials the session can still approve, read when `enabled`. */
  function useSessionReviewDenials(
    machine: string,
    id: string,
    enabled: boolean
  ) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/review-denials',
      enabled ? { params: { path: { machine, id } } } : null,
      // The panel explicitly refreshes cached denials before it chooses a tab.
      { revalidateOnFocus: false, revalidateIfStale: false }
    )
  }

  /** Approves one retry of a denied action, as /approve does; the reviewer still checks the retry. */
  function approveReviewDenial(
    machine: string,
    id: string,
    denialId: string
  ): Promise<PwCodeResult<unknown>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/review-denials/{denialId}/approve',
      { params: { path: { machine, id, denialId } } }
    )
  }

  return {
    useSessionPermissionRules,
    useSessionReviewDenials,
    approveReviewDenial,
  }
}

export type PwCodePermissionsApi = ReturnType<typeof createPwCodePermissionsApi>
