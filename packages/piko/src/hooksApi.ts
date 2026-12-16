// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import { useEffect, useMemo, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'

/** The hooks panel's calls, built apart from `createPwCodeApi` so a host loads them with the panel. */
export function createPwCodeHooksApi({ client }: Pick<PwCodeApi, 'client'>) {
  /** Each GET records a fingerprint for /hooks trust, so never cache or revalidate it in the background. */
  function useSessionHooks(machine: string, id: string, enabled: boolean) {
    const opening = useMemo(
      () => (enabled ? { machine, id } : null),
      [enabled, machine, id]
    )
    const [read, setRead] = useState<{
      opening: typeof opening
      data: Schemas['AgentHooks'] | undefined
      error: unknown
    }>()

    useEffect(() => {
      if (!opening) {
        return
      }
      const controller = new AbortController()
      const { signal } = controller
      // Skip Strict Mode's first setup if it was already cleaned up.
      queueMicrotask(async () => {
        if (signal.aborted) {
          return
        }
        try {
          const result = await client.GET(
            '/api/code/machines/{machine}/sessions/{id}/hooks',
            { params: { path: opening }, cache: 'no-store', signal }
          )
          if ('error' in result) {
            throw result.error || new Error(`HTTP ${result.response.status}`)
          }
          if (!signal.aborted) {
            setRead({ opening, data: result.data, error: undefined })
          }
        } catch (error) {
          if (!signal.aborted) {
            setRead({ opening, data: undefined, error })
          }
        }
      })
      return () => controller.abort()
    }, [opening])

    const current = read?.opening === opening ? read : undefined
    return {
      data: current?.data,
      error: current?.error,
      isLoading: enabled && !current,
    }
  }

  return { useSessionHooks }
}

export type PwCodeHooksApi = ReturnType<typeof createPwCodeHooksApi>
