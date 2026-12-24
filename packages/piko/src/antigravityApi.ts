// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeClient, PwCodeQuery, Schemas } from './apiClient'
import { type ClaudeRoutes, cliAccountsApi } from './claudeApi'
import { createQuery } from './query'

type AntigravityModels = Schemas['AgentAntigravityModel'][] | null

/** One of a machine's Antigravity logins, with its Google AI plan's limits. */
export type AntigravityAccount = Schemas['AgentAntigravityAccount']

const cache = { dedupingInterval: 60_000, revalidateOnFocus: false }

export const antigravityRoutes = {
  hostModels: '/api/code/machines/{machine}/antigravity/models',
  sessionModels:
    '/api/code/machines/{machine}/sessions/{id}/antigravity/models',
  hostAccounts: '/api/code/machines/{machine}/antigravity/accounts',
  sessionAccounts:
    '/api/code/machines/{machine}/sessions/{id}/antigravity/accounts',
  account: '/api/code/machines/{machine}/antigravity/accounts/{name}',
  rename: '/api/code/machines/{machine}/antigravity/accounts/{name}/rename',
  move: '/api/code/machines/{machine}/antigravity/accounts/{name}/move',
  logins: '/api/code/machines/{machine}/antigravity/logins',
  login: '/api/code/machines/{machine}/antigravity/logins/{loginId}',
  loginInput: '/api/code/machines/{machine}/antigravity/logins/{loginId}/input',
} as const

export function antigravityApi(client: PwCodeClient) {
  const useQuery = createQuery(client)

  /** The models `account`'s Google AI plan offers, the machine's preferred
   *  account's without one: none on a machine without the Antigravity CLI, or
   *  whose pw predates it. */
  function useAntigravityModels(
    machine: string,
    enabled: boolean,
    refresh = false,
    account?: string
  ): PwCodeQuery<AntigravityModels> {
    return useQuery(
      antigravityRoutes.hostModels,
      enabled && machine
        ? {
            params: {
              path: { machine },
              query: { ...(account ? { account } : {}), refresh },
            },
          }
        : null,
      cache
    )
  }

  return {
    useAntigravityModels,
    /** The Claude Code account calls, for the machine's Antigravity accounts.
     *  Their routes take and answer the same, which antigravityAccounts.test.tsx holds the types to. */
    antigravityAccounts: cliAccountsApi<AntigravityAccount>(client, {
      routes: antigravityRoutes as unknown as ClaudeRoutes,
      product: 'Antigravity',
      pickerReadsHost: true,
    }),
  }
}
