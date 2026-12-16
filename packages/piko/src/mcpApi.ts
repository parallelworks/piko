// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { PwCodeResult } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { createQuery } from './query'

/** The MCP panel's calls, built apart from `createPwCodeApi` so a host loads them with the panel. */
export function createPwCodeMcpApi({ client }: Pick<PwCodeApi, 'client'>) {
  const useQuery = createQuery(client)

  /** What /mcp shows in the session, read when `enabled`. */
  function useSessionMcpServers(machine: string, id: string, enabled: boolean) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/mcp',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false }
    )
  }

  /** Answers once the machine's attempt to connect ends. */
  function reconnectMcpServer(
    machine: string,
    id: string,
    name: string
  ): Promise<PwCodeResult<unknown>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/mcp/{name}/reconnect',
      { params: { path: { machine, id, name } } }
    )
  }

  function setMcpServerEnabled(
    machine: string,
    id: string,
    name: string,
    enabled: boolean
  ): Promise<PwCodeResult<unknown>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/mcp/{name}/enabled',
      { params: { path: { machine, id, name } }, body: { enabled } }
    )
  }

  return { useSessionMcpServers, reconnectMcpServer, setMcpServerEnabled }
}

export type PwCodeMcpApi = ReturnType<typeof createPwCodeMcpApi>
