// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type { Client } from 'openapi-fetch'
import { useMemo } from 'react'
import { accountApi, type PwCodeAccountOptions } from './accountApi'
import { antigravityApi } from './antigravityApi'
import type {
  CoversPwCodeRoutes,
  PwCodeApiError,
  PwCodeClient,
  Schemas,
} from './apiClient'
import { claudeApi } from './claudeApi'
import { commandsApi } from './commandsApi'
import { directoriesApi } from './directories'
import { keptTranscripts, TRANSCRIPTS_KEPT } from './keptTranscripts'
import { isConnected } from './machine'
import { createQuery } from './query'
import { sandboxesApi } from './sandboxes'
import {
  type PwCodeSocketOptions,
  reachedByFeed,
  sessionEvents,
} from './sessionEvents'
import { type PwCodeSessionOptions, sessionsApi } from './sessionsApi'
import {
  createPwCodeSessions,
  type PwCodeSessions,
  whenListed,
} from './sessionsListing'
import { settingsApi } from './settingsApi'

export type PwCodeApiOptions = PwCodeSocketOptions &
  PwCodeAccountOptions &
  PwCodeSessionOptions & {
    /** The listing `createPwCodeSessions` built over the same client, for the
     *  API to read instead of building its own. */
    sessions?: PwCodeSessions | undefined
  }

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
  const kept = keptTranscripts(options.transcriptsKept ?? TRANSCRIPTS_KEPT)
  const { useSessionEvents, useFedMachines, listed } = sessionEvents(
    options,
    kept
  )
  const listing = options.sessions ?? createPwCodeSessions(routes, options)
  whenListed(listing, listed)
  const sessions = sessionsApi(routes, options, listing, kept)
  const account = accountApi(routes, options)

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
    // A feed reads only for a machine the listing does not show connected.
    const lost = useMemo(
      () => (data?.machines ?? []).filter(m => !isConnected(m)).map(m => m.id),
      [data]
    )
    const fed = useFedMachines(lost)
    return useMemo(() => reachedByFeed(data?.machines ?? [], fed), [data, fed])
  }

  return {
    /** The host's client, for a panel's calls built apart, as `createPwCodeHooksApi` builds them. */
    client: routes,
    ...sessions,
    ...commandsApi(routes),
    ...directoriesApi(routes),
    ...claudeApi(routes),
    ...antigravityApi(routes),
    ...settingsApi(routes, account),
    ...account,
    ...sandboxesApi(routes),
    useMachines,
    useSessionEvents,
    useChatHandoff,
  }
}

export type PwCodeApi = ReturnType<typeof createPwCodeApi>
