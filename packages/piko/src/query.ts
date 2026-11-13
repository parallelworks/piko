// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { MaybeOptionalInit } from 'openapi-fetch'
import { useCallback, useMemo } from 'react'
import useSWR, { type SWRConfiguration, type SWRResponse } from 'swr'
import {
  type PwCodeApiError,
  type PwCodeClient,
  type PwCodePaths,
  QUERY_KEY_PREFIX,
} from './apiClient'

/** The routes this package reads with GET. */
export type ReadPath = {
  [P in keyof PwCodePaths]: PwCodePaths[P] extends { get: object } ? P : never
}[keyof PwCodePaths]

type ReadInit<P extends ReadPath> = MaybeOptionalInit<PwCodePaths[P], 'get'>

/** What a GET of `P` answers with. */
export type ReadData<P extends ReadPath> = PwCodePaths[P] extends {
  get: { responses: { 200: { content: { 'application/json': infer D } } } }
}
  ? D
  : never

type ReadKey = [prefix: string, path: string, init: unknown]

type Reader = {
  GET: (
    path: string,
    init: unknown
  ) => Promise<{ data?: unknown; error?: unknown }>
}

/** A data hook over `client` that keys each read `[prefix, path, init]`, or
 *  `null` to skip it, and fetches it, as swr-openapi's query hook does: a host
 *  reading the same routes through `@parallelworks/client/swr` shares each
 *  cache entry with it. It throws the client's error, so SWR keeps it. */
export function createQuery(client: PwCodeClient) {
  const reader = client as unknown as Reader
  return function useQuery<P extends ReadPath>(
    path: P,
    init: ReadInit<P> | null,
    config?: SWRConfiguration<ReadData<P>, PwCodeApiError>
  ): SWRResponse<ReadData<P>, PwCodeApiError> {
    const key = useMemo<ReadKey | null>(
      () => (init !== null ? [QUERY_KEY_PREFIX, path, init] : null),
      [path, init]
    )
    const fetcher = useCallback(async ([, route, options]: ReadKey) => {
      const { data, error } = await reader.GET(route, options)
      if (error) {
        throw error
      }
      return data as ReadData<P>
    }, [])
    return useSWR<ReadData<P>, PwCodeApiError, ReadKey | null>(
      key,
      fetcher,
      config
    )
  }
}
