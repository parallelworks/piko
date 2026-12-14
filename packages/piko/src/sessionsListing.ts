// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import { toApiError } from '@parallelworks/problem'
import type { Client } from 'openapi-fetch'
import { useCallback, useEffect, useMemo } from 'react'
import { type SWRConfiguration, useSWRConfig } from 'swr'
import type {
  CoversPwCodeRoutes,
  PwCodeApiError,
  PwCodeClient,
  PwCodeQuery,
  Schemas,
} from './apiClient'
import { keepUnchanged } from './keepUnchanged'
import { isReachable, isReconnecting, machinesById } from './machine'
import { createQuery } from './query'
import { newestFirst, triageSessions, withoutStoreCopies } from './session'
import type { PwCodeSocketOptions } from './sessionEvents'
import { sessionsFeed } from './sessionsFeed'

type SessionsResponse = Schemas['AgentSessionsResponse']
type Machine = Schemas['AgentMachine']

export const SESSIONS_REFRESH_MS = 5000
const WAITING_REFRESH_MS = 30_000
const HELD_ONLY = {
  revalidateOnMount: false,
  revalidateIfStale: false,
  revalidateOnFocus: false,
  revalidateOnReconnect: false,
  refreshInterval: 0,
}

const listeners = new WeakMap<
  PwCodeSessions,
  Set<(machines: Machine[]) => void>
>()

/** `next` over `previous`; a computer reconnecting keeps what it last said of itself and its sessions. */
function keptListing(
  previous: SessionsResponse | undefined,
  next: SessionsResponse
): SessionsResponse {
  const before = machinesById(previous?.machines ?? [])
  const kept = new Set<string>()
  const machines = next.machines?.map(m => {
    const was = before.get(m.id)
    if (!isReconnecting(m) || !was || !isReachable(was)) {
      return m
    }
    kept.add(m.id)
    const { error: _, ...said } = was
    return { ...said, status: m.status, ...(m.error ? { error: m.error } : {}) }
  })
  if (!machines || kept.size === 0) {
    return keepUnchanged(previous, next)
  }
  const rows = (previous?.sessions ?? []).filter(s => kept.has(s.machineId))
  const byId = machinesById(machines)
  const sessions =
    rows.length > 0
      ? newestFirst(
          withoutStoreCopies(
            [...(next.sessions ?? []), ...rows],
            id => kept.has(id),
            id => byId.get(id)?.storeId
          )
        )
      : next.sessions
  return keepUnchanged(previous, { ...next, machines, sessions })
}

/** Tells `listener` the machines of each listing `sessions` reads. */
export function whenListed(
  sessions: PwCodeSessions,
  listener: (machines: Machine[]) => void
) {
  listeners.get(sessions)?.add(listener)
}

/** The sessions listing and the count of sessions waiting on the reader, over
 *  the host's API client, without the rest of `createPwCodeApi`: for a host
 *  that shows them on every page and loads the rest with its sessions. Hand it
 *  to `createPwCodeApi` as `sessions`, so the two share one socket and poll. */
export function createPwCodeSessions<P extends {}>(
  client: Client<P> & CoversPwCodeRoutes<P>,
  options: PwCodeSocketOptions = {}
) {
  const routes = client as unknown as PwCodeClient
  const useQuery = createQuery(routes)
  const told = new Set<(machines: Machine[]) => void>()
  const listed = (machines: Machine[]) => {
    for (const listener of told) {
      listener(machines)
    }
  }
  const feed = sessionsFeed(options, listing => listed(listing.machines ?? []))

  /** The listing, asked for again every `every` ms while no socket sends it.
   *  `live` holds that socket open. */
  function useListing(
    enabled: boolean,
    every: number,
    live = false
  ): PwCodeQuery<SessionsResponse> {
    const { onErrorRetry, cache } = useSWRConfig()
    const fed = feed.useFed()
    const config = useMemo<SWRConfiguration<SessionsResponse, PwCodeApiError>>(
      () => ({
        refreshInterval: fed ? 0 : every,
        onSuccess: listing => {
          listed(listing.machines ?? [])
          feed.reachable()
        },
        // A listing that got no answer failed on the connection, which is
        // back when it is back: SWR's own retries back off into minutes, and
        // stop the poll meanwhile, so a reader whose connection returned
        // would look at a stale list. One the platform refused keeps them.
        onErrorRetry: (error, key, swr, revalidate, attempt) => {
          if (toApiError(error).code === 'network') {
            setTimeout(() => void revalidate(attempt), SESSIONS_REFRESH_MS)
            return
          }
          onErrorRetry(error, key, swr, revalidate, attempt)
        },
      }),
      [every, fed, onErrorRetry]
    )
    const read = useCallback(
      async (name: string) => {
        const { data, error } = await routes.GET('/api/code/sessions')
        if (error) {
          throw error
        }
        return keptListing(cache.get(name)?.data, data)
      },
      [cache]
    )
    const response = useQuery(
      '/api/code/sessions',
      enabled ? undefined : null,
      config,
      false,
      read
    )
    const { mutate } = response
    useEffect(() => {
      if (!live || !enabled) {
        return
      }
      return feed.read(
        listing =>
          void mutate(current => keptListing(current, listing), {
            revalidate: false,
          })
      )
    }, [live, enabled, mutate])
    const write = useCallback(
      async (...args: Parameters<typeof mutate>) => {
        const landed = feed.pause()
        try {
          return await mutate(...args)
        } finally {
          landed()
        }
      },
      [mutate]
    ) as typeof mutate
    // Getters, as SWR's own: a hook re-renders only for the state it reads.
    return {
      get data() {
        return response.data
      },
      get error() {
        return response.error
      },
      get isValidating() {
        return response.isValidating
      },
      get isLoading() {
        return response.isLoading
      },
      mutate: write,
    }
  }

  /** Every session on every machine the reader can reach, with each machine's reachability. */
  function useSessions(): PwCodeQuery<SessionsResponse> {
    return useListing(true, SESSIONS_REFRESH_MS, true)
  }

  /** The listing something else here already read, never asked for: a listing asks every machine and can start a stopped workspace. */
  function useHeldSessions(): SessionsResponse | undefined {
    return useQuery('/api/code/sessions', undefined, HELD_ONLY).data
  }

  /** Every listing asks each machine, so an app-wide count polls slower; the list's own poll keeps it current beside the list. */
  function useWaitingSessionCount(enabled: boolean): number {
    const { data } = useListing(enabled, WAITING_REFRESH_MS)
    return useMemo(
      () =>
        data
          ? triageSessions(
              data.sessions ?? [],
              machinesById(data.machines ?? [])
            ).blocked.length
          : 0,
      [data]
    )
  }

  const sessions = { useSessions, useHeldSessions, useWaitingSessionCount }
  listeners.set(sessions, told)
  return sessions
}

export type PwCodeSessions = ReturnType<typeof createPwCodeSessions>
