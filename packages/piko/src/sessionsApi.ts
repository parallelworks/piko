// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type {
  ApprovalAnswerValue,
  MessagePaste,
} from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { toApiError } from '@parallelworks/problem'
import {
  type KeyedMutator,
  type SWRConfiguration,
  unstable_serialize,
  useSWRConfig,
} from 'swr'
import {
  type PwCodeApiError,
  type PwCodeClient,
  type PwCodeQuery,
  type PwCodeResult,
  QUERY_KEY_PREFIX,
  type Schemas,
} from './apiClient'
import { bytesToBase64 } from './base64'
import { PREVIEWS_BY_REF } from './images'
import { keepUnchanged } from './keepUnchanged'
import { createQuery } from './query'
import { machinesById } from './machine'
import { labeledPullRequests } from './pullRequestList'
import { isSession, triageSessions } from './session'
import { approvalAnswerBody } from './transcript'
import type { SessionsFeed } from './sessionsFeed'
import { createTranscriptReads } from './transcriptRead'

type Session = Schemas['AgentSession']
type SessionDetail = Schemas['AgentSessionDetail']
type SessionsResponse = Schemas['AgentSessionsResponse']
type PullRequest = Schemas['AgentPullRequest']

export const SESSIONS_REFRESH_MS = 5000
const WAITING_REFRESH_MS = 30_000
const HELD_ONLY = {
  revalidateOnMount: false,
  revalidateIfStale: false,
  revalidateOnFocus: false,
  revalidateOnReconnect: false,
  refreshInterval: 0,
}
const PULL_REQUESTS_REFRESH_MS = 60_000
const CLOSED_PULL_REQUESTS_REFRESH_MS = 60 * 60_000
const SUBAGENTS_REFRESH_MS = 1000

// A machine answers 404 for a session it no longer has loaded, whose subagents an earlier visit may still hold as running.
function notLoaded(error: unknown): boolean {
  return !!error && toApiError(error).status === 404
}

/** Whether a copy cached by an earlier visit still holds everything the
 *  session's listed row reports. A running session's copy trails its turn. */
export function cachedCopyCurrent(
  listed: Session | undefined,
  cached: SessionDetail
): boolean {
  return (
    !!listed &&
    listed.status !== 'running' &&
    listed.status === cached.status &&
    listed.messages === cached.messages &&
    listed.updatedAt === cached.updatedAt
  )
}

const SESSION_DETAIL = '/api/code/machines/{machine}/sessions/{id}'

const SESSION_DETAIL_READ = {
  revalidateIfStale: false,
  revalidateOnFocus: false,
  revalidateOnReconnect: false,
}

/** Whether this visit's own read has answered: a copy cached by an earlier
 *  visit has not, until the read started on mounting lands. */
function useReadThisVisit<T>(
  data: T | undefined,
  isValidating: boolean,
  mutate: () => Promise<unknown>
): boolean {
  const [cachedCopy] = useState(data)
  const cached = cachedCopy !== undefined
  const [refetched, setRefetched] = useState(false)
  useEffect(() => {
    if (cached) {
      const done = () => setRefetched(true)
      void mutate().then(done, done)
    }
  }, [cached, mutate])
  // A mutate() overtaken by another resolves with the copy still cached, so
  // the answer is in hand once the data changes or nothing is still fetching.
  // Latched: a later refetch must not take the transcript away again.
  const [answered, setAnswered] = useState(!cached)
  if (!answered && refetched && (data !== cachedCopy || !isValidating)) {
    setAnswered(true)
  }
  return answered
}

/** Each session listed from `machine` that links a pull request in `read` takes its state, as the machine stores it for every one of them. */
export function patchPullRequestStates(
  current: SessionsResponse | undefined,
  machine: string,
  read: PullRequest[]
): SessionsResponse | undefined {
  if (!current?.sessions) {
    return current
  }
  let changed = false
  const sessions = current.sessions.map(s => {
    if (s.machineId !== machine) {
      return s
    }
    const states: Record<string, string> = {}
    for (const { url, state } of read) {
      if (
        state &&
        s.pullRequests?.includes(url) &&
        s.pullRequestStates?.[url] !== state
      ) {
        states[url] = state
      }
    }
    if (Object.keys(states).length === 0) {
      return s
    }
    changed = true
    return { ...s, pullRequestStates: { ...s.pullRequestStates, ...states } }
  })
  return changed ? { ...current, sessions } : current
}

type PullRequestStates = { pullRequests?: PullRequest[] | null }

/** Every minute while any of `urls` may still change or has no state yet, hourly once all are merged or closed, and never once all are merged. */
export function pullRequestsRefreshMs(
  data: PullRequestStates | undefined,
  urls: string[]
): number {
  const known = new Map(
    (data?.pullRequests ?? []).map(({ url, state }) => [url, state])
  )
  const states = urls.map(url => known.get(url))
  if (
    states.length === 0 ||
    states.some(s => s !== 'merged' && s !== 'closed')
  ) {
    return PULL_REQUESTS_REFRESH_MS
  }
  return states.every(s => s === 'merged') ? 0 : CLOSED_PULL_REQUESTS_REFRESH_MS
}

/** Runs `run` at once, then again once it settles and `ms` passed, however
 *  often it is asked: a read started over one in flight would discard it. */
function useThrottled(run: () => Promise<unknown>, ms: number): () => void {
  const runRef = useRef(run)
  runRef.current = run
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const busy = useRef(false)
  const asked = useRef(false)
  useEffect(
    () => () => {
      if (timer.current !== null) {
        clearTimeout(timer.current)
      }
    },
    []
  )
  return useCallback(() => {
    if (busy.current) {
      asked.current = true
      return
    }
    const go = () => {
      busy.current = true
      const spaced = new Promise(resolve => {
        timer.current = setTimeout(resolve, ms)
      })
      void Promise.allSettled([runRef.current(), spaced]).then(() => {
        timer.current = null
        busy.current = false
        if (asked.current) {
          asked.current = false
          go()
        }
      })
    }
    go()
  }, [ms])
}

/** When this client last read the session from its machine: its fetch, or the
 *  moment its open feed closed, since an open feed is still reading. */
export function useLastReadAt(
  detail: SessionDetail | undefined,
  feedOpen: boolean
): DateTime | null {
  const [at, setAt] = useState<DateTime | null>(null)
  useEffect(() => {
    if (detail) {
      setAt(DateTime.now())
    }
  }, [detail])
  useEffect(() => {
    if (!feedOpen) {
      return
    }
    return () => setAt(DateTime.now())
  }, [feedOpen])
  return at
}

export function patchSessionNames(
  current: SessionsResponse | undefined,
  machine: string,
  id: string,
  names: Pick<Session, 'name' | 'autoName'>
): SessionsResponse | undefined {
  const session = current?.sessions?.find(s => isSession(s, machine, id))
  if (!current || !session) {
    return current
  }
  const renamed = { ...session, ...names }
  if (
    (session.name ?? '') === (renamed.name ?? '') &&
    (session.autoName ?? '') === (renamed.autoName ?? '')
  ) {
    return current
  }
  return {
    ...current,
    sessions: (current.sessions ?? []).map(s => (s === session ? renamed : s)),
  }
}

/** The listing with the listed machine's sandbox as `changed` has it; its reachability stays the listing's. */
export function patchSandbox(
  current: SessionsResponse | undefined,
  changed: Schemas['AgentMachine']
): SessionsResponse | undefined {
  const { sandbox } = changed
  if (!sandbox || !current?.machines?.some(m => m.id === changed.id)) {
    return current
  }
  return {
    ...current,
    machines: current.machines.map(m =>
      m.id === changed.id ? { ...m, sandbox } : m
    ),
  }
}

/** The part of a paste a message names it by. */
export function pasteRefs(pastes: MessagePaste[] | undefined) {
  return pastes?.length
    ? { pastes: pastes.map(p => ({ placeholder: p.placeholder, id: p.id })) }
    : {}
}

export type PwCodePasteUpload =
  | { paste: Schemas['AgentPasteSaved'] }
  | { error: string }
  | { unsupported: true }

function utf8ToBase64(text: string): string {
  return bytesToBase64(new TextEncoder().encode(text))
}

type SessionRef = Pick<Session, 'machineId' | 'id'>

function sameSession(a: Session, b: SessionRef): boolean {
  return isSession(a, b.machineId, b.id)
}

function sessionPath(s: SessionRef) {
  return { params: { path: { machine: s.machineId, id: s.id } } }
}

export interface PwCodeSessionOptions {
  /** Whether the host shows an image from its URL on the platform's API, signed
   *  in as the API client is, as a browser on the platform's origin does. Set,
   *  a session's transcript is read with each image's preview left to its ref,
   *  and the preview is loaded from there when it is drawn: previews are most
   *  of what a transcript with pictures weighs. */
  previewsByRef?: boolean | undefined
  /** Whether the host's `fetch` hands over a response's body as it arrives
   *  (`response.body`), as a browser's does. Set, a session's transcript is
   *  read end first, and the end of the conversation is drawn while the rest
   *  arrives: over a slow connection the transcript is most of the wait. A
   *  host without it, such as React Native's own fetch, reads the session
   *  whole. */
  transcriptEndFirst?: boolean | undefined
}

export function sessionsApi(
  client: PwCodeClient,
  {
    previewsByRef = false,
    transcriptEndFirst = false,
  }: PwCodeSessionOptions = {},
  /** Told the machines of each listing that answers. */
  listed?: (machines: Schemas['AgentMachine'][]) => void,
  /** The listing as the platform sends it over a socket, for a host that opens them. */
  feed?: SessionsFeed
) {
  const useQuery = createQuery(client)
  const transcripts = createTranscriptReads(client, previewsByRef)
  const useFed = feed?.useFed ?? (() => false)

  /** The listing, asked for again every `every` ms while no socket sends it.
   *  `live` holds that socket open. */
  function useListing(
    enabled: boolean,
    every: number,
    live = false
  ): PwCodeQuery<SessionsResponse> {
    const { onErrorRetry, cache } = useSWRConfig()
    const fed = useFed()
    const config = useMemo<SWRConfiguration<SessionsResponse, PwCodeApiError>>(
      () => ({
        refreshInterval: fed ? 0 : every,
        onSuccess: listing => {
          listed?.(listing.machines ?? [])
          feed?.reachable()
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
        const { data, error } = await client.GET('/api/code/sessions')
        if (error) {
          throw error
        }
        return keepUnchanged(cache.get(name)?.data, data)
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
      if (!live || !enabled || !feed) {
        return
      }
      return feed.read(
        listing =>
          void mutate(current => keepUnchanged(current, listing), {
            revalidate: false,
          })
      )
    }, [live, enabled, mutate])
    const write = useCallback(
      async (...args: Parameters<typeof mutate>) => {
        const landed = feed?.pause()
        try {
          return await mutate(...args)
        } finally {
          landed?.()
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

  /** A session's history before the end its transcript was read with, a page
   *  at a time; read whole, it holds nothing more. */
  function sessionHistory(machine: string, id: string) {
    return transcripts.history(machine, id)
  }

  /** `fresh` once this visit has fetched the session: a copy cached by an earlier
   *  visit trails the feed, and resuming from it replays everything since. It is
   *  not revalidated after that, which would reseed the live transcript mid-turn.
   *  A cached copy the listed row says the session has moved past stays hidden
   *  until that fetch answers, so the newer turns don't land under the reader. */
  function useSessionDetail(
    machine: string,
    id: string,
    listed: Session | undefined
  ): {
    data: SessionDetail | undefined
    /** The session with only the end of its history, while the rest of the
     *  transcript is still arriving and there is nothing else to show. */
    preview: SessionDetail | undefined
    error: PwCodeApiError | undefined
    isLoading: boolean
    mutate: KeyedMutator<SessionDetail>
    fresh: boolean
  } {
    const init = useMemo(() => {
      const query: { previews: typeof PREVIEWS_BY_REF } = {
        previews: PREVIEWS_BY_REF,
      }
      return {
        params: {
          path: { machine, id },
          ...(previewsByRef ? { query } : {}),
        },
      }
    }, [machine, id])
    const read = useCallback(
      (name: string, signal: AbortSignal | undefined) =>
        transcripts.read(machine, id, name, signal),
      [machine, id]
    )
    const { data, error, isLoading, isValidating, mutate } = useQuery(
      SESSION_DETAIL,
      init,
      SESSION_DETAIL_READ,
      // A transcript is the largest thing the page reads, and a reader who
      // clicks through sessions is waiting for the last one.
      true,
      transcriptEndFirst ? read : undefined
    )
    const name = useMemo(
      () => unstable_serialize([QUERY_KEY_PREFIX, SESSION_DETAIL, init]),
      [init]
    )
    const tail = useSyncExternalStore(
      transcripts.subscribe,
      () => transcripts.tail(name),
      () => undefined
    )
    const [current] = useState(
      () => data !== undefined && cachedCopyCurrent(listed, data)
    )
    const answered = useReadThisVisit(data, isValidating, mutate)
    const hidden = !current && !answered
    const shown = hidden ? undefined : data
    return {
      data: shown,
      preview: shown === undefined ? tail : undefined,
      error,
      isLoading: isLoading || hidden,
      mutate,
      fresh: data !== undefined && answered,
    }
  }

  /** A query of its own, so a pull request merged while the session is open
   *  shows without revalidating the detail. */
  function usePullRequests(
    machine: string,
    id: string,
    urls: string[],
    onRead?: (read: PullRequest[]) => void
  ): PwCodeQuery<Schemas['AgentPullRequests']> {
    const shown = urls.join(' ')
    // Stable while the pull requests are, since SWR restarts its polling timer whenever this changes.
    const refreshInterval = useCallback(
      (latest: PullRequestStates | undefined) =>
        pullRequestsRefreshMs(latest, shown ? shown.split(' ') : []),
      [shown]
    )
    const query = useQuery(
      '/api/code/machines/{machine}/sessions/{id}/pull-requests',
      shown ? { params: { path: { machine, id } } } : null,
      {
        refreshInterval,
        onSuccess: data => onRead?.(data.pullRequests ?? []),
      }
    )
    const { mutate } = query
    const asked = useRef(shown)
    // A pull request the session opens later needs its state now, even after polling stopped because the rest merged.
    useEffect(() => {
      if (asked.current && asked.current !== shown) {
        void mutate()
      }
      asked.current = shown
    }, [shown, mutate])
    return query
  }

  /** The states of the session's `pullRequests` that are pull or merge requests
   *  (`labeledPullRequests`), as the sessions list has them so every view of
   *  the session agrees, or its own read where the list has none. Each read
   *  goes into the list at once. */
  function useSessionPullRequestStates(
    machine: string,
    id: string,
    pullRequests: readonly string[] | null | undefined
  ): { url: string; state: string | undefined }[] | undefined {
    const urls = labeledPullRequests(pullRequests).map(({ url }) => url)
    const { data: list, mutate } = useSessions()
    // Only a fetch lands here, never a copy cached by an earlier visit, which could put back a state the list has moved past.
    const { data } = usePullRequests(machine, id, urls, read => {
      if (patchPullRequestStates(list, machine, read) !== list) {
        void mutate(current => patchPullRequestStates(current, machine, read), {
          revalidate: false,
        })
      }
    })
    const listed = list?.sessions?.find(s =>
      isSession(s, machine, id)
    )?.pullRequestStates
    const read = data?.pullRequests
    if (!listed && !read) {
      return undefined
    }
    return urls.map(url => ({
      url,
      state: listed?.[url] ?? read?.find(s => s.url === url)?.state,
    }))
  }

  /** Read out of the polled listing: a per-machine query without a refresh
   *  interval would freeze at whatever it first loaded. */
  function useMachine(machine: string): {
    machine: Schemas['AgentMachine'] | undefined
    recheck: () => void
    /** Lists the sandbox a change to it answered with at once, then rechecks. */
    update: (changed: Schemas['AgentMachine']) => void
  } {
    const { data, mutate } = useSessions()
    const found = useMemo(
      () => data?.machines?.find(m => m.id === machine),
      [data, machine]
    )
    const recheck = useCallback(() => void mutate(), [mutate])
    const update = useCallback(
      (changed: Schemas['AgentMachine']) =>
        void mutate(current => patchSandbox(current, changed)),
      [mutate]
    )
    return { machine: found, recheck, update }
  }

  /** The session's subagents as its machine lists them: none for a session its
   *  daemon has not loaded, or from a pw code that does not say how each stands.
   *  The feed says when to ask again, so nothing polls. */
  function useSubagents(
    machine: string,
    id: string,
    enabled: boolean
  ): { subagents: Schemas['Subagent'][]; refresh: () => void } {
    const { data, error, mutate } = useQuery(
      '/api/code/machines/{machine}/sessions/{id}/subagents',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false, shouldRetryOnError: false }
    )
    const gone = notLoaded(error)
    const subagents = useMemo(() => {
      const listed = gone ? [] : (data?.subagents ?? [])
      return listed.every(s => s.status) ? listed : []
    }, [data, gone])
    const refresh = useThrottled(() => mutate(), SUBAGENTS_REFRESH_MS)
    return { subagents, refresh }
  }

  /** A subagent's transcript, read again on every visit: a copy an earlier visit
   *  cached trails the session's feed, and seeding from it would drop what
   *  streamed since. */
  function useSubagentDetail(
    machine: string,
    id: string,
    subId: string
  ): {
    data: Schemas['SubagentDetail'] | undefined
    error: unknown
    refresh: () => void
  } {
    const [readHere, setReadHere] = useState(false)
    const { data, error, isValidating, mutate } = useQuery(
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}',
      { params: { path: { machine, id, subId } } },
      {
        revalidateIfStale: false,
        revalidateOnFocus: false,
        revalidateOnReconnect: false,
        shouldRetryOnError: false,
        onSuccess: () => setReadHere(true),
      }
    )
    const answered = useReadThisVisit(data, isValidating, mutate)
    const refresh = useThrottled(() => mutate(), SUBAGENTS_REFRESH_MS)
    return {
      data: answered && (readHere || !notLoaded(error)) ? data : undefined,
      error: answered ? error : undefined,
      refresh,
    }
  }

  /** Each resolves to the machine's refusal, or what was thrown when it did not answer, or null once it took the stop. */
  async function stopSubagent(
    machine: string,
    id: string,
    subId: string
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/stop',
        { params: { path: { machine, id, subId } } }
      )
      return error ?? null
    } catch (thrown) {
      return thrown
    }
  }

  async function dismissSubagent(
    machine: string,
    id: string,
    subId: string
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/dismiss',
        { params: { path: { machine, id, subId } } }
      )
      return error ?? null
    } catch (thrown) {
      return thrown
    }
  }

  async function stopAllSubagents(
    machine: string,
    id: string
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/subagents/stop-all',
        { params: { path: { machine, id } } }
      )
      return error ?? null
    } catch (thrown) {
      return thrown
    }
  }

  function useSessionWorktree(
    s: Session | undefined
  ): PwCodeQuery<Schemas['AgentSessionWorktree']> {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/worktree',
      s ? sessionPath(s) : null
    )
  }

  /** Resolves to the machine's refusal, or what leaving did once it agreed. Given
   *  the root the reader saw, removes that worktree too. */
  async function leaveWorktree(
    s: Session,
    removeRoot?: string
  ): Promise<{ left?: Schemas['AgentWorktreeLeft']; refusal?: unknown }> {
    const { data, error } = await client.POST(
      '/api/code/machines/{machine}/sessions/{id}/worktree/leave',
      {
        ...sessionPath(s),
        body: removeRoot ? { remove: true, worktreeRoot: removeRoot } : {},
      }
    )
    return error ? { refusal: error } : { left: data }
  }

  /** Each resolves to the daemon's refusal, or null once the list is patched,
   *  which happens at once so the row does not linger until the next poll. A
   *  pin, a group and a restore show before the machine answers. */
  function useSessionMutations(): {
    /** Given the root of the worktree the session works in, removes that worktree too. */
    deleteSession: (s: SessionRef, removeWorktree?: string) => Promise<unknown>
    renameSession: (s: Session, name: string) => Promise<unknown>
    archiveSession: (s: Session) => Promise<unknown>
    archiveAfterTurn: (
      s: Session
    ) => Promise<{ refusal: unknown; deferred: boolean }>
    restoreSession: (s: Session) => Promise<unknown>
    pinSession: (s: Session, pinned: boolean) => Promise<unknown>
    /** `group` is the id of one of the reader's groups, or null for none. */
    groupSession: (s: SessionRef, group: string | null) => Promise<unknown>
    stopSession: (s: Session) => Promise<unknown>
    forkSession: (
      s: Session
    ) => Promise<{ forked?: Schemas['AgentSessionForked']; refusal?: unknown }>
  } {
    const { mutate } = useSessions()
    const patched = useCallback(
      async (
        s: Session,
        request: Promise<{ error?: unknown }>,
        change: (session: Session) => Session
      ) => {
        const { error } = await request
        if (error) {
          return error
        }
        await mutate(
          current =>
            current && {
              ...current,
              sessions: (current.sessions ?? []).map(x =>
                sameSession(x, s) ? change(x) : x
              ),
            },
          { revalidate: true }
        )
        return null
      },
      [mutate]
    )
    // Shown before the machine answers, which over a slow link is a moment the reader would
    // otherwise spend looking at a row that has not moved. Taken back if it refuses or does not
    // answer; the read that follows either says how the list really stands.
    const patchedAtOnce = useCallback(
      async (
        s: SessionRef,
        request: Promise<{ error?: unknown }>,
        change: (session: Session) => Session
      ) => {
        const refused: { error?: unknown } = {}
        try {
          await mutate(
            async () => {
              const { error } = await request
              if (error) {
                refused.error = error
                throw error
              }
              return undefined
            },
            {
              // From what the list shows, so a change still waiting on its own answer stays.
              optimisticData: (_read, shown) =>
                (shown && {
                  ...shown,
                  sessions: (shown.sessions ?? []).map(x =>
                    sameSession(x, s) ? change(x) : x
                  ),
                }) as SessionsResponse,
              populateCache: false,
              rollbackOnError: true,
              revalidate: true,
            }
          )
        } catch (thrown) {
          if ('error' in refused) {
            return refused.error
          }
          throw thrown
        }
        return null
      },
      [mutate]
    )
    const deleteSession = useCallback(
      async (s: SessionRef, removeWorktree?: string) => {
        const { error } = await client.DELETE(
          '/api/code/machines/{machine}/sessions/{id}',
          removeWorktree
            ? {
                params: {
                  ...sessionPath(s).params,
                  query: { worktree: 'remove', worktreeRoot: removeWorktree },
                },
              }
            : sessionPath(s)
        )
        if (error) {
          return error
        }
        await mutate(
          current =>
            current && {
              ...current,
              sessions: (current.sessions ?? []).filter(
                x => !sameSession(x, s)
              ),
            },
          { revalidate: true }
        )
        return null
      },
      [mutate]
    )
    const renameSession = useCallback(
      (s: Session, name: string) =>
        patched(
          s,
          client.POST('/api/code/machines/{machine}/sessions/{id}/rename', {
            ...sessionPath(s),
            body: { name },
          }),
          x => ({ ...x, name })
        ),
      [patched]
    )
    const archiveSession = useCallback(
      (s: Session) =>
        patched(
          s,
          client.POST(
            '/api/code/machines/{machine}/sessions/{id}/archive',
            sessionPath(s)
          ),
          x => ({ ...x, archivedAt: DateTime.now().toISO() })
        ),
      [patched]
    )
    /** An idle session archives at once; a running one once its turn ends, unless a message or a stop cancels it. */
    const archiveAfterTurn = useCallback(
      async (s: Session) => {
        const response = await client.POST(
          '/api/code/machines/{machine}/sessions/{id}/archive',
          { ...sessionPath(s), body: { afterTurn: true } }
        )
        const deferred = response.data?.deferred === true
        const refusal = await patched(s, Promise.resolve(response), x =>
          deferred ? x : { ...x, archivedAt: DateTime.now().toISO() }
        )
        return { refusal, deferred }
      },
      [patched]
    )
    const restoreSession = useCallback(
      (s: Session) =>
        patchedAtOnce(
          s,
          client.DELETE(
            '/api/code/machines/{machine}/sessions/{id}/archive',
            sessionPath(s)
          ),
          ({ archivedAt: _, ...x }) => x
        ),
      [patchedAtOnce]
    )
    const pinSession = useCallback(
      (s: Session, pinned: boolean) =>
        pinned
          ? patchedAtOnce(
              s,
              client.POST(
                '/api/code/machines/{machine}/sessions/{id}/pin',
                sessionPath(s)
              ),
              x => ({ ...x, pinnedAt: DateTime.now().toISO() })
            )
          : patchedAtOnce(
              s,
              client.DELETE(
                '/api/code/machines/{machine}/sessions/{id}/pin',
                sessionPath(s)
              ),
              ({ pinnedAt: _, ...x }) => x
            ),
      [patchedAtOnce]
    )
    const groupSession = useCallback(
      (s: SessionRef, group: string | null) =>
        group
          ? patchedAtOnce(
              s,
              client.PUT('/api/code/machines/{machine}/sessions/{id}/group', {
                ...sessionPath(s),
                body: { group },
              }),
              x => ({ ...x, group })
            )
          : patchedAtOnce(
              s,
              client.DELETE(
                '/api/code/machines/{machine}/sessions/{id}/group',
                sessionPath(s)
              ),
              ({ group: _, ...x }) => x
            ),
      [patchedAtOnce]
    )
    const stopSession = useCallback(
      (s: Session) =>
        patched(
          s,
          client.POST(
            '/api/code/machines/{machine}/sessions/{id}/stop',
            sessionPath(s)
          ),
          x => x
        ),
      [patched]
    )
    const forkSession = useCallback(
      async (s: Session) => {
        const { data, error } = await client.POST(
          '/api/code/machines/{machine}/sessions/{id}/fork',
          sessionPath(s)
        )
        if (error) {
          return { refusal: error }
        }
        await mutate()
        return { forked: data }
      },
      [mutate]
    )
    return {
      deleteSession,
      renameSession,
      archiveSession,
      archiveAfterTurn,
      restoreSession,
      pinSession,
      groupSession,
      stopSession,
      forkSession,
    }
  }

  /** Starts a session on the machine, sending `prompt` as its first message when the body has one. */
  function createSession(
    machine: string,
    body: Schemas['CreateSessionBody']
  ): Promise<PwCodeResult<SessionDetail>> {
    return client.POST('/api/code/machines/{machine}/sessions', {
      params: { path: { machine } },
      body,
    })
  }

  /** A message the session takes as its next turn, or queues behind the one running. */
  function sendMessage(
    machine: string,
    id: string,
    body: Schemas['SendMessageBody']
  ): Promise<PwCodeResult<Schemas['AgentMessageAccepted']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/messages', {
      params: { path: { machine, id } },
      body,
    })
  }

  /** Hands text to the turn that is running. */
  function steer(
    machine: string,
    id: string,
    body: Schemas['AgentDirectionBody']
  ): Promise<PwCodeResult<Schemas['AgentDirectionDelivered']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/direction', {
      params: { path: { machine, id } },
      body,
    })
  }

  /** Takes back steered text the model has not read, by the ids steering answered with. */
  function withdrawDirection(
    machine: string,
    id: string,
    ids: string[]
  ): Promise<PwCodeResult<Schemas['AgentDirectionWithdrawn']>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/direction/withdraw',
      { params: { path: { machine, id } }, body: { ids } }
    )
  }

  /** Takes back a message still queued behind the running turn. */
  function withdrawQueued(
    machine: string,
    id: string,
    turnId: string
  ): Promise<PwCodeResult<undefined>> {
    return client.DELETE(
      '/api/code/machines/{machine}/sessions/{id}/queued/{turnId}',
      { params: { path: { machine, id, turnId } } }
    )
  }

  function messageSubagent(
    machine: string,
    id: string,
    subId: string,
    body: Schemas['SendMessageBody']
  ): Promise<PwCodeResult<Schemas['AgentMessageAccepted']>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/messages',
      { params: { path: { machine, id, subId } }, body }
    )
  }

  function steerSubagent(
    machine: string,
    id: string,
    subId: string,
    body: Schemas['AgentDirectionBody']
  ): Promise<PwCodeResult<Schemas['AgentDirectionDelivered']>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/direction',
      { params: { path: { machine, id, subId } }, body }
    )
  }

  function withdrawSubagentDirection(
    machine: string,
    id: string,
    subId: string,
    ids: string[]
  ): Promise<PwCodeResult<Schemas['AgentDirectionWithdrawn']>> {
    return client.POST(
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/direction/withdraw',
      { params: { path: { machine, id, subId } }, body: { ids } }
    )
  }

  /** Saves an image, base64-encoded, with the session; a message names it by
   *  the path this resolves to. */
  function saveImage(
    machine: string,
    id: string,
    body: Schemas['AgentImageBody']
  ): Promise<PwCodeResult<Schemas['AgentImageSaved']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/images', {
      params: { path: { machine, id } },
      body,
    })
  }

  /** Resolves to the daemon's refusal, or what was thrown when it did not answer, or null once the answer is accepted. */
  async function answerApproval(
    machine: string,
    sessionId: string,
    approvalId: string,
    answer: ApprovalAnswerValue
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/approvals/{approvalId}',
        {
          params: { path: { machine, id: sessionId, approvalId } },
          body: approvalAnswerBody(answer),
        }
      )
      return error ?? null
    } catch (thrown) {
      return thrown
    }
  }

  /** Closes a directory added for this session only; resolves to the daemon's refusal, or null once it is closed. */
  async function removeSessionDirectory(
    machine: string,
    sessionId: string,
    path: string
  ): Promise<unknown> {
    const { error } = await client.POST(
      '/api/code/machines/{machine}/sessions/{id}/commands',
      {
        params: { path: { machine, id: sessionId } },
        body: { name: 'permissions', args: `remove dir "${path}"` },
      }
    )
    return error ?? null
  }

  /** Runs /upgrade on the session, which installs the newest pw on its machine
   *  in the background; resolves to what the daemon answered, or its refusal. */
  async function upgradePw(
    machine: string,
    sessionId: string
  ): Promise<{ answer: string } | { error: unknown }> {
    try {
      const { data, error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/commands',
        {
          params: { path: { machine, id: sessionId } },
          body: { name: 'upgrade' },
        }
      )
      return error ? { error } : { answer: data.output }
    } catch (thrown) {
      return { error: thrown }
    }
  }

  /** Saves a paste with the session on its machine. A machine whose pw code
   *  predates paste uploads answers 404, and the paste stays text. */
  async function uploadPaste(
    machine: string,
    sessionId: string,
    text: string,
    describe: (error: unknown) => string
  ): Promise<PwCodePasteUpload> {
    const { data, error, response } = await client.POST(
      '/api/code/machines/{machine}/sessions/{id}/texts',
      {
        params: { path: { machine, id: sessionId } },
        body: { data: utf8ToBase64(text) },
      }
    )
    if (response.status === 404) {
      return { unsupported: true }
    }
    if (error) {
      return { error: describe(error) }
    }
    return { paste: data }
  }

  return {
    useSessions,
    useHeldSessions,
    useWaitingSessionCount,
    useSessionDetail,
    sessionHistory,
    usePullRequests,
    useSessionPullRequestStates,
    useMachine,
    useSubagents,
    useSubagentDetail,
    stopSubagent,
    stopAllSubagents,
    dismissSubagent,
    useSessionWorktree,
    leaveWorktree,
    useSessionMutations,
    createSession,
    sendMessage,
    steer,
    withdrawDirection,
    withdrawQueued,
    messageSubagent,
    steerSubagent,
    withdrawSubagentDirection,
    saveImage,
    answerApproval,
    removeSessionDirectory,
    upgradePw,
    uploadPaste,
  }
}
