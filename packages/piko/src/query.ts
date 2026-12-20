// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { MaybeOptionalInit } from 'openapi-fetch'
import { useCallback, useEffect, useMemo, useRef } from 'react'
import useSWR, {
  type SWRConfiguration,
  type SWRResponse,
  unstable_serialize,
  useSWRConfig,
} from 'swr'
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
  ) => Promise<{ data?: unknown; error?: unknown; response?: Response }>
}

/** A GET of `route` as `useQuery` reads it: what the client answered, or what
 *  it refused with, thrown. */
export async function readRoute<T>(
  client: PwCodeClient,
  route: string,
  init: unknown,
  signal?: AbortSignal
): Promise<T> {
  const { data, error, response } = await (client as unknown as Reader).GET(
    route,
    signal ? { ...(init as object), signal } : init
  )
  if (error) {
    throw error
  }
  if (response?.ok === false) {
    throw new Error(`HTTP ${response.status}`)
  }
  return data as T
}

/** What a read given up rejects with. It is no answer, so it is never shown
 *  and never retried. */
const GIVEN_UP = Object.freeze({}) as PwCodeApiError

/** Runs a hook's reads of a key so that each is aborted once the hook no
 *  longer shows that key, and then rejects with GIVEN_UP. */
function useGivingUp(shown: string | undefined) {
  const reads = useRef(new Map<string, Set<AbortController>>())
  const showing = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (shown === undefined) {
      return
    }
    showing.current = shown
    const started = reads.current
    return () => {
      showing.current = undefined
      // StrictMode unmounts a hook and mounts it again at once, so a key is
      // left only if it is still not shown a moment later.
      queueMicrotask(() => {
        if (showing.current !== shown) {
          for (const read of started.get(shown) ?? []) {
            read.abort()
          }
        }
      })
    }
  }, [shown])
  return useCallback(
    async <T>(name: string, run: (signal: AbortSignal) => Promise<T>) => {
      const read = new AbortController()
      const started = reads.current.get(name) ?? new Set<AbortController>()
      reads.current.set(name, started.add(read))
      try {
        return await run(read.signal)
      } catch (error) {
        throw read.signal.aborted ? GIVEN_UP : error
      } finally {
        started.delete(read)
      }
    },
    []
  )
}

/** A data hook over `client` that keys each read `[prefix, path, init]`, or
 *  `null` to skip it, and fetches it, as swr-openapi's query hook does: a host
 *  reading the same routes through `@parallelworks/client/swr` shares each
 *  cache entry with it. It throws the client's error, so SWR keeps it.
 *
 *  With `giveUpWhenLeft` a read still on its way when the hook stops showing
 *  its key is aborted, for a large read only this hook shows: the connection
 *  goes to what the reader moved on to. */
export function createQuery(client: PwCodeClient) {
  return function useQuery<P extends ReadPath>(
    path: P,
    init: ReadInit<P> | null,
    config?: SWRConfiguration<ReadData<P>, PwCodeApiError>,
    giveUpWhenLeft = false,
    /** Reads the key some other way than a GET of `path`; `name` is the key,
     *  serialized. It throws what the client answered with. */
    readWith?: (
      name: string,
      signal: AbortSignal | undefined
    ) => Promise<ReadData<P>>
  ): SWRResponse<ReadData<P>, PwCodeApiError> {
    const key = useMemo<ReadKey | null>(
      () => (init !== null ? [QUERY_KEY_PREFIX, path, init] : null),
      [path, init]
    )
    const leaving = useGivingUp(
      giveUpWhenLeft && key ? unstable_serialize(key) : undefined
    )
    const fetcher = useCallback(
      (read: ReadKey) => {
        const [, route, options] = read
        const name = unstable_serialize(read)
        const get = (signal?: AbortSignal) =>
          readWith
            ? readWith(name, signal)
            : readRoute<ReadData<P>>(client, route, options, signal)
        return giveUpWhenLeft ? leaving(name, get) : get()
      },
      [giveUpWhenLeft, leaving, readWith]
    )
    const shared = useSWRConfig()
    const retry = config?.shouldRetryOnError ?? shared.shouldRetryOnError
    const onError = config?.onError ?? shared.onError
    const answered = useMemo<
      SWRConfiguration<ReadData<P>, PwCodeApiError> | undefined
    >(
      () =>
        giveUpWhenLeft
          ? {
              ...config,
              shouldRetryOnError: error =>
                error !== GIVEN_UP &&
                (typeof retry === 'function' ? retry(error) : retry !== false),
              onError: (error, ...rest) => {
                if (error !== GIVEN_UP) {
                  onError?.(error, ...rest)
                }
              },
            }
          : config,
      [giveUpWhenLeft, config, retry, onError]
    )
    const response = useSWR<ReadData<P>, PwCodeApiError, ReadKey | null>(
      key,
      fetcher,
      answered
    )
    if (!giveUpWhenLeft) {
      return response
    }
    // Getters, as SWR's own: a hook re-renders only for the state it reads.
    return {
      get data() {
        return response.data
      },
      get error() {
        return response.error === GIVEN_UP ? undefined : response.error
      },
      get isValidating() {
        return response.isValidating
      },
      get isLoading() {
        return response.isLoading
      },
      mutate: response.mutate,
    }
  }
}
