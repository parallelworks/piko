// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { Client } from 'openapi-fetch'
import { useMemo } from 'react'
import { accountApi, type PwCodeAccountOptions } from './accountApi'
import type {
  PwCodeApiError,
  PwCodeClient,
  PwCodePaths,
  Schemas,
} from './apiClient'
import { claudeApi } from './claudeApi'
import { commandsApi } from './commandsApi'
import { directoriesApi } from './directories'
import { createQuery } from './query'
import { sandboxesApi } from './sandboxes'
import {
  type PwCodeSocketOptions,
  reachedByFeed,
  sessionEvents,
} from './sessionEvents'
import { type PwCodeSessionOptions, sessionsApi } from './sessionsApi'
import { sessionsFeed } from './sessionsFeed'
import { settingsApi } from './settingsApi'

export type PwCodeApiOptions = PwCodeSocketOptions &
  PwCodeAccountOptions &
  PwCodeSessionOptions

/** Refuses a client whose API types lack a route this package calls, or type
 *  one differently, naming the routes it lacks. */
type CoversPwCodeRoutes<P> = [P] extends [PwCodePaths]
  ? unknown
  : { missingPwCodeRoutes: Exclude<keyof PwCodePaths, keyof P> }

/** The calls and data hooks of pw code sessions over the host's API client,
 *  which carries its base URL and signs its requests. Create it once per
 *  client: its hooks share SWR cache entries keyed as
 *  `@parallelworks/client/swr`'s are, and the open feeds it counts are its own. */
export function createPwCodeApi<P extends {}>(
  client: Client<P> & CoversPwCodeRoutes<P>,
  options: PwCodeApiOptions = {}
) {
  const routes = client as unknown as PwCodeClient
  const useQuery = createQuery(routes)
  const { useSessionEvents, useFedMachines, listed } = sessionEvents(options)
  const feed = sessionsFeed(options, listing => listed(listing.machines ?? []))
  const sessions = sessionsApi(routes, options, listed, feed)

  /** The AI chat a new session is to carry on, for `chatHandoffStart`;
   *  undefined without one. */
  function useChatHandoff(chat: string | undefined):
    | {
        conversation: Schemas['ConversationResponse'] | undefined
        error: PwCodeApiError | undefined
      }
    | undefined {
    const { data, error } = useQuery(
      '/api/aichat/conversations/{id}',
      chat ? { params: { path: { id: chat } } } : null
    )
    return chat ? { conversation: data, error } : undefined
  }

  /** The listing's machines. One with a session feed open counts as connected
   *  whatever the poll says: the feed is the machine answering, and the polled
   *  listing can lose a machine it still reaches. */
  function useMachines(): Schemas['AgentMachine'][] {
    const { data } = sessions.useSessions()
    const fed = useFedMachines()
    return useMemo(() => reachedByFeed(data?.machines ?? [], fed), [data, fed])
  }

  return {
    ...sessions,
    ...commandsApi(routes),
    ...directoriesApi(routes),
    ...claudeApi(routes),
    ...settingsApi(routes),
    ...accountApi(routes, options),
    ...sandboxesApi(routes),
    useMachines,
    useSessionEvents,
    useChatHandoff,
  }
}

export type PwCodeApi = ReturnType<typeof createPwCodeApi>
