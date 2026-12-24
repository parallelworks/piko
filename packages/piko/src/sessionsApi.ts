// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type {
  ApprovalAnswerValue,
  MessagePaste,
} from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { toApiError } from '@parallelworks/problem'
import { type KeyedMutator, unstable_serialize, useSWRConfig } from 'swr'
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
import { createQuery, readRoute } from './query'
import { labeledPullRequests } from './pullRequestList'
import type { KeptTranscripts } from './keptTranscripts'
import {
  NOTHING_POINTED,
  type PwCodePointedRead,
  pointedReads,
} from './pointedReads'
import { isSession } from './session'
import { approvalAnswerBody } from './transcript'
import type { PwCodeSessions } from './sessionsListing'
import { createTranscriptReads } from './transcriptRead'
import type { PwCodeStartDraft } from './unreadStart'
import type { PwCodeOpeningPrompt, PwCodeTakenBack } from './useTranscript'

type Session = Schemas['AgentSession']
type SessionDetail = Schemas['AgentSessionDetail']
type SessionsResponse = Schemas['AgentSessionsResponse']
type PullRequest = Schemas['AgentPullRequest']

const PULL_REQUESTS_REFRESH_MS = 60_000
const CLOSED_PULL_REQUESTS_REFRESH_MS = 60 * 60_000
const SUBAGENTS_REFRESH_MS = 1000
/** How long a session's next view has to take what was left for it, such as when its page opens. */
export const HELD_FOR_NEXT_VIEW_MS = 60_000
const START_SCREEN = 'start'

function holdForNextView<T>(held: Map<string, T>, key: string, value: T) {
  held.set(key, value)
  setTimeout(() => {
    if (held.get(key) === value) {
      held.delete(key)
    }
  }, HELD_FOR_NEXT_VIEW_MS)
}
const NO_SUBAGENTS: Schemas['Subagent'][] = []
const NO_SHELLS: Schemas['Shell'][] = []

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
const SUBAGENT_DETAIL =
  '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}'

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

/** A platform from before a route answers it 404 or 405 with no problem code,
 *  which every refusal of a route it serves carries. */
function routeMissing({
  error,
  response,
}: {
  error?: unknown
  response: Response
}): boolean {
  if (typeof error === 'object' && error && 'code' in error) {
    return false
  }
  return response.status === 404 || response.status === 405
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
  /** Whether the host reads a subagent's earlier messages as the reader asks
   *  for them, through what `usePwCodeSubagent` returns as `earlier`. Set, a
   *  subagent's transcript is read from its end, and while it runs only what is
   *  recent is read again. A host that leaves it unset reads the subagent
   *  whole each time. */
  subagentEndFirst?: boolean | undefined
  /** A fetch that reports how much of a request's body has gone, for an
   *  image's save to report it while it uploads, as a browser's own fetch
   *  cannot. Without it the save says nothing until it ends. */
  uploadFetch?: PwCodeUploadFetch | undefined
  /** How many sessions keep their transcript once read, those opened most
   *  recently: 10 unless given. A session shown, or whose feed is open, keeps
   *  it too; any other is read again when it is next opened, as the first
   *  time. A transcript is the largest thing read, and a reader who clicks
   *  through sessions would otherwise hold every one they opened. */
  transcriptsKept?: number | undefined
}

/** How much of a body has gone: `sent` of `total` bytes. */
export type PwCodeUploadProgress = (sent: number, total: number) => void

/** Makes a fetch, for one request, that calls `onSent` as its body goes. */
export type PwCodeUploadFetch = (
  onSent: PwCodeUploadProgress
) => (request: Request) => Promise<Response>

interface ReadAhead<T> {
  read: Promise<T>
  stop: AbortController
  settled: boolean
}

/** Reads started as the reader opens something, by the name of its key, until
 *  the hook that shows it takes one over. */
function readsAhead<T>() {
  const ahead = new Map<string, ReadAhead<T>>()
  return {
    /** The read started for `name`, which `signal` gives up from now on. */
    take(name: string, signal: AbortSignal | undefined) {
      const started = ahead.get(name)
      if (!started) {
        return undefined
      }
      ahead.delete(name)
      const stop = () => started.stop.abort(signal?.reason)
      if (signal?.aborted) {
        stop()
      } else {
        signal?.addEventListener('abort', stop, { once: true })
      }
      return started.read
    },
    /** The read started for `name`, which stays for the hook that shows it. */
    peek(name: string) {
      return ahead.get(name)?.read
    },
    /** Gives up every read nothing took. */
    drop() {
      for (const started of ahead.values()) {
        started.stop.abort()
      }
      ahead.clear()
    },
    /** Starts `read` for `name`, unless one is on its way. A read that ended
     *  untaken, or was started for anything else, belongs to an open that
     *  never showed it, and is given up. */
    start(name: string, read: (signal: AbortSignal) => Promise<T>) {
      for (const [other, started] of ahead) {
        if (other !== name || started.settled) {
          ahead.delete(other)
          started.stop.abort()
        }
      }
      if (ahead.has(name)) {
        return
      }
      const stop = new AbortController()
      const started: ReadAhead<T> = {
        read: read(stop.signal),
        stop,
        settled: false,
      }
      const settle = () => {
        started.settled = true
      }
      started.read.then(settle, settle)
      ahead.set(name, started)
    },
  }
}

export function sessionsApi(
  client: PwCodeClient,
  {
    previewsByRef = false,
    transcriptEndFirst = false,
    subagentEndFirst = false,
    uploadFetch,
  }: PwCodeSessionOptions,
  { useSessions, useHeldSessions, useWaitingSessionCount }: PwCodeSessions,
  kept: KeptTranscripts
) {
  const useQuery = createQuery(client)
  const transcripts = createTranscriptReads(client, previewsByRef)

  /** Keeps the session while the hook shows `name`, a read of it, and opens
   *  it. Once the session falls out the read is forgotten, with the history
   *  read of it or, with `subId`, of its subagent. Built from nothing a render
   *  holds, so what it keeps for then holds nothing of the session. */
  function useKept(machine: string, id: string, name: string, subId?: string) {
    const { cache } = useSWRConfig()
    useLayoutEffect(() => {
      const session = `${machine}/${id}`
      const unfollow = kept.follow(session)
      kept.open(session, name, () => {
        cache.delete(name)
        // A read made while pointing at the session goes on from the same history.
        if (!pointed.holds(name)) {
          transcripts.forget(machine, id, subId)
        }
      })
      return unfollow
    }, [machine, id, name, cache, subId])
  }

  function detailInit(machine: string, id: string) {
    const query: { previews: typeof PREVIEWS_BY_REF } = {
      previews: PREVIEWS_BY_REF,
    }
    return {
      params: {
        path: { machine, id },
        ...(previewsByRef ? { query } : {}),
      },
    }
  }
  const detailName = (init: ReturnType<typeof detailInit>) =>
    unstable_serialize([QUERY_KEY_PREFIX, SESSION_DETAIL, init])
  const readDetail = (
    machine: string,
    id: string,
    name: string,
    signal: AbortSignal | undefined
  ) => {
    const reading = transcriptEndFirst
      ? transcripts.read(machine, id, name, signal)
      : transcripts.whole(machine, id, signal)
    // Once whoever reads the session has taken what this resolves to.
    const unseed = () => setTimeout(() => transcripts.unseed(name), 0)
    reading.then(unseed, unseed)
    return reading
  }

  const openingPrompts = new Map<string, PwCodeOpeningPrompt>()

  /** Shows `detail` as the session's end until a read of it settles, so a
   *  session just started opens on its first message rather than on nothing. */
  function seedSessionDetail(
    machine: string,
    id: string,
    detail: SessionDetail,
    prompt?: PwCodeOpeningPrompt
  ): void {
    const name = detailName(detailInit(machine, id))
    if (prompt) {
      holdForNextView(openingPrompts, name, prompt)
    }
    transcripts.seed(name, detail)
  }

  // By id alone: a copy a shared store moves to another machine keeps its id.
  const branchDrafts = new Map<string, PwCodeTakenBack>()

  /** Holds what a branch leaves for its copy's composer until the copy shows. */
  function holdBranchDraft(id: string, draft: PwCodeTakenBack): void {
    holdForNextView(branchDrafts, id, draft)
  }

  /** What a branch left for the session's composer, once. */
  function takeBranchDraft(id: string): PwCodeTakenBack | undefined {
    const draft = branchDrafts.get(id)
    branchDrafts.delete(id)
    return draft
  }

  const startDrafts = new Map<typeof START_SCREEN, PwCodeStartDraft>()

  /** Holds what a session was started with until the start screen shows again. */
  function holdStartDraft(draft: PwCodeStartDraft): void {
    holdForNextView(startDrafts, START_SCREEN, draft)
  }

  /** What the start screen opens on: a start whose session was left before the
   *  model read its prompt. The same for as long as the screen is open. */
  function useStartDraft(): PwCodeStartDraft | undefined {
    return useState(() => startDrafts.get(START_SCREEN))[0]
  }

  /** Lets go of a draft once a composer has its prompt, so the next start screen opens as usual. */
  function dropStartDraft(draft: PwCodeStartDraft): void {
    if (startDrafts.get(START_SCREEN) === draft) {
      startDrafts.delete(START_SCREEN)
    }
  }

  /** What was read of sessions pointed at, which opening one takes over. */
  const pointed = pointedReads({
    read: readDetail,
    isCurrent: cachedCopyCurrent,
    forget: (machine, id) => {
      if (!kept.holds(`${machine}/${id}`)) {
        transcripts.forget(machine, id)
      }
    },
  })

  /** What a peek at `session` shows of it before it is opened: the copy an
   *  earlier visit cached while its row says that still holds, or else what
   *  `point` read. The session opened next takes that read over instead of
   *  reading it again, while its row says it still holds. */
  function usePointedSession(
    session: Session | undefined
  ): PwCodePointedRead & {
    /** Starts reading a session the reader points at, unless it is shown or what
     *  is held of it still holds, and gives up the read of the one before. */
    point: (session: Session) => void
    /** Gives up a read on its way that no page took. */
    leave: () => void
  } {
    const { cache } = useSWRConfig()
    const { data } = useSessions()
    useEffect(() => pointed.list(data?.sessions ?? []), [data])
    const name =
      session && detailName(detailInit(session.machineId, session.id))
    const read = useSyncExternalStore(
      pointed.subscribe,
      () => (name ? pointed.shown(name) : NOTHING_POINTED),
      () => NOTHING_POINTED
    )
    const cachedCopy = useCallback(
      (s: Session): SessionDetail | undefined => {
        const copy = cache.get(detailName(detailInit(s.machineId, s.id)))
          ?.data as SessionDetail | undefined
        return copy && cachedCopyCurrent(s, copy) ? copy : undefined
      },
      [cache]
    )
    const point = useCallback(
      (s: Session) => {
        const at = detailName(detailInit(s.machineId, s.id))
        if (inView.has(at) || cachedCopy(s)) {
          pointed.leave()
        } else {
          pointed.point(s, at)
        }
      },
      [cachedCopy]
    )
    const copy = session && cachedCopy(session)
    return {
      ...(copy ? { ...NOTHING_POINTED, detail: copy } : read),
      point,
      leave: pointed.leave,
    }
  }

  /** By the name of the session's key, until a `useSessionDetail` takes it over. */
  const ahead = readsAhead<SessionDetail>()
  /** How many `useSessionDetail`s show each session, by the name of its key. */
  const inView = new Map<string, number>()

  /** Starts reading a session's transcript as the reader opens it, before
   *  anything shows it, for the `useSessionDetail` that shows it next to take
   *  over instead of reading it again. It takes over what was read while the
   *  reader pointed at the session, reads nothing for a session shown already,
   *  and gives up a read it started for another that nothing took. */
  function preloadSessionDetail(machine: string, id: string): void {
    const name = detailName(detailInit(machine, id))
    if (inView.has(name)) {
      return
    }
    ahead.start(
      name,
      signal =>
        pointed.take(name, signal) ?? readDetail(machine, id, name, signal)
    )
  }

  const subagentInit = (machine: string, id: string, subId: string) => ({
    params: { path: { machine, id, subId } },
  })
  const subagentName = (init: ReturnType<typeof subagentInit>) =>
    unstable_serialize([QUERY_KEY_PREFIX, SUBAGENT_DETAIL, init])
  /** `opening` starts a visit's reads of it, which later ones add to. */
  const readSubagent = (
    init: ReturnType<typeof subagentInit>,
    opening: boolean,
    signal?: AbortSignal
  ) => {
    const { machine, id, subId } = init.params.path
    return subagentEndFirst
      ? transcripts.readSubagent(machine, id, subId, opening, signal)
      : readRoute<Schemas['SubagentDetail']>(
          client,
          SUBAGENT_DETAIL,
          init,
          signal
        )
  }
  /** By the name of the subagent's key, until a `useSubagentDetail` takes it over. */
  const subagentAhead = readsAhead<Schemas['SubagentDetail']>()

  /** Starts reading a subagent's transcript as the reader opens the session
   *  on it, with the session's own as `preloadSessionDetail` does, for the
   *  `useSubagentDetail` that shows it next. The read is never older than
   *  the session's: the session's feed resumes after the session's read, so
   *  what came before that reaches the subagent's view only in its read. It
   *  reads nothing in a session shown already, whose view of the subagent
   *  reads it once it follows the session's feed, and gives up what it read
   *  for an open that never showed it. */
  function preloadSubagentDetail(
    machine: string,
    id: string,
    subId: string
  ): void {
    const session = detailName(detailInit(machine, id))
    if (inView.has(session)) {
      subagentAhead.drop()
      return
    }
    preloadSessionDetail(machine, id)
    const sessionRead = ahead.peek(session)
    const init = subagentInit(machine, id, subId)
    const name = subagentName(init)
    // A read nothing comes to show goes with its session, as one shown does.
    kept.open(`${machine}/${id}`, `ahead:${name}`, () =>
      transcripts.forget(machine, id, subId)
    )
    subagentAhead.start(name, async signal => {
      const [read, sessionAt] = await Promise.all([
        readSubagent(init, true, signal),
        sessionRead?.then(
          detail => detail.lastSeq,
          () => undefined
        ),
      ])
      return sessionAt !== undefined && read.lastSeq < sessionAt
        ? readSubagent(init, false, signal)
        : read
    })
  }

  /** A session's history before the end its transcript was read with, or its
   *  subagent's, a page at a time; read whole, it holds nothing more. */
  function sessionHistory(machine: string, id: string, subId?: string) {
    return transcripts.history(machine, id, subId)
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
    openingPrompt: PwCodeOpeningPrompt | undefined
    error: PwCodeApiError | undefined
    isLoading: boolean
    mutate: KeyedMutator<SessionDetail>
    fresh: boolean
  } {
    const init = useMemo(() => detailInit(machine, id), [machine, id])
    const read = useCallback(
      (name: string, signal: AbortSignal | undefined) =>
        ahead.take(name, signal) ??
        pointed.take(name, signal) ??
        readDetail(machine, id, name, signal),
      [machine, id]
    )
    const { data, error, isLoading, isValidating, mutate } = useQuery(
      SESSION_DETAIL,
      init,
      SESSION_DETAIL_READ,
      // A transcript is the largest thing the page reads, and a reader who
      // clicks through sessions is waiting for the last one.
      true,
      read
    )
    const name = useMemo(() => detailName(init), [init])
    const [openingPrompt] = useState(() => openingPrompts.get(name))
    useKept(machine, id, name)
    // In the commit that starts its read, so a preload after it never reads again.
    useLayoutEffect(() => {
      inView.set(name, (inView.get(name) ?? 0) + 1)
      return () => {
        const left = (inView.get(name) ?? 1) - 1
        if (left > 0) {
          inView.set(name, left)
        } else {
          inView.delete(name)
        }
      }
    }, [name])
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
      openingPrompt,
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
    const read = useQuery(
      '/api/code/machines/{machine}/sessions/{id}/subagents',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false, shouldRetryOnError: false }
    )
    const listed = read.data?.subagents
    // Reading the error draws the host again when one arrives, so it is read
    // only while there is a list for it to empty.
    const gone = !!listed?.length && notLoaded(read.error)
    const subagents = useMemo(
      () =>
        listed && !gone && listed.every(s => s.status) ? listed : NO_SUBAGENTS,
      [listed, gone]
    )
    const { mutate } = read
    const refresh = useThrottled(() => mutate(), SUBAGENTS_REFRESH_MS)
    return { subagents, refresh }
  }

  /** The commands and monitors the session's model left running in the
   *  background, as its machine lists them: none for a session its daemon has
   *  not loaded. The feed's state frames say when to ask again, so nothing polls. */
  function useBackgroundShells(
    machine: string,
    id: string,
    enabled: boolean
  ): { shells: Schemas['Shell'][]; refresh: () => void } {
    const read = useQuery(
      '/api/code/machines/{machine}/sessions/{id}/shells',
      enabled ? { params: { path: { machine, id } } } : null,
      { revalidateOnFocus: false, shouldRetryOnError: false }
    )
    const listed = read.data?.shells
    const gone = !!listed?.length && notLoaded(read.error)
    const shells = useMemo(
      () => (listed && !gone ? listed : NO_SHELLS),
      [listed, gone]
    )
    const { mutate } = read
    const refresh = useThrottled(() => mutate(), SUBAGENTS_REFRESH_MS)
    return { shells, refresh }
  }

  /** Resolves to the machine's refusal, or what was thrown when it did not
   *  answer, or null once the command is no longer running. */
  async function stopBackgroundShell(
    machine: string,
    id: string,
    shellId: string
  ): Promise<unknown> {
    try {
      const { error, response } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/shells/{shellId}/stop',
        { params: { path: { machine, id, shellId } } }
      )
      // One that ended on its own meanwhile is what was asked for.
      return error && response.status !== 409 ? error : null
    } catch (thrown) {
      return thrown
    }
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
    const init = useMemo(
      () => subagentInit(machine, id, subId),
      [machine, id, subId]
    )
    const opened = useRef<typeof init>(undefined)
    const read = useCallback(
      (name: string, signal: AbortSignal | undefined) => {
        const opening = opened.current !== init
        opened.current = init
        return (
          subagentAhead.take(name, signal) ??
          readSubagent(init, opening, signal)
        )
      },
      [init]
    )
    const { data, error, isValidating, mutate } = useQuery(
      SUBAGENT_DETAIL,
      init,
      {
        revalidateIfStale: false,
        revalidateOnFocus: false,
        revalidateOnReconnect: false,
        shouldRetryOnError: false,
        onSuccess: () => setReadHere(true),
      },
      false,
      read
    )
    const answered = useReadThisVisit(data, isValidating, mutate)
    const refresh = useThrottled(() => mutate(), SUBAGENTS_REFRESH_MS)
    const name = useMemo(() => subagentName(init), [init])
    useKept(machine, id, name, subId)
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

  /** Has the running turn read what was steered into it at once, as ctrl+enter does in the terminal. */
  async function sendDirectionNow(
    machine: string,
    id: string
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/direction/now',
        { params: { path: { machine, id } } }
      )
      return error ?? null
    } catch (thrown) {
      return thrown
    }
  }

  async function sendSubagentDirectionNow(
    machine: string,
    id: string,
    subId: string
  ): Promise<unknown> {
    try {
      const { error } = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/direction/now',
        { params: { path: { machine, id, subId } } }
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
      s: Session,
      point?: Schemas['AgentBranchBody'] | 'latest'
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
      async (s: Session, point?: Schemas['AgentBranchBody'] | 'latest') => {
        const { data, error } =
          point && point !== 'latest'
            ? await client.POST(
                '/api/code/machines/{machine}/sessions/{id}/branch',
                {
                  ...sessionPath(s),
                  body: point,
                }
              )
            : await client.POST(
                '/api/code/machines/{machine}/sessions/{id}/fork',
                {
                  params: {
                    ...sessionPath(s).params,
                    ...(point === 'latest'
                      ? { query: { requireIdle: true } }
                      : {}),
                  },
                }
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

  /** Whether this platform predates saving an image as a file, found by trying once. */
  let imageFilesMissing = false

  /** The fetch and signal an image's upload goes with: the host's, which says
   *  how much has gone, and one that stops it, which then throws. */
  const imageUpload = (
    onSent?: PwCodeUploadProgress,
    signal?: AbortSignal
  ) => ({
    ...(onSent && uploadFetch ? { fetch: uploadFetch(onSent) } : {}),
    ...(signal ? { signal } : {}),
  })

  /** The image itself in a form, typed as it was saved whatever the host's Blob says. */
  const imageForm =
    (file: Blob, mime: string, seq?: number) => (): FormData => {
      const form = new FormData()
      if (seq) {
        form.append('seq', String(seq))
      }
      form.append('file', new Blob([file], { type: mime }), 'image')
      return form
    }

  /** Saves an image with the session; a message names it by the path this
   *  resolves to. With `file`, the image's own bytes go as a multipart form,
   *  a third smaller than base64, on a platform that takes one. */
  async function saveImage(
    machine: string,
    id: string,
    { file, ...body }: Schemas['AgentImageBody'] & { file?: Blob | undefined },
    onSent?: PwCodeUploadProgress,
    signal?: AbortSignal
  ): Promise<PwCodeResult<Schemas['AgentImageSaved']>> {
    const params = { path: { machine, id } }
    const upload = imageUpload(onSent, signal)
    if (file && !imageFilesMissing) {
      const saved = await client.POST(
        '/api/code/machines/{machine}/sessions/{id}/image-files',
        // The spec types the binary part as a string; the form carries the image itself.
        {
          params,
          body: { seq: body.seq, file: '' },
          bodySerializer: imageForm(file, body.mime, body.seq),
          ...upload,
        }
      )
      if (saved.data !== undefined || !routeMissing(saved)) {
        return saved
      }
      imageFilesMissing = true
    }
    return client.POST('/api/code/machines/{machine}/sessions/{id}/images', {
      params,
      body,
      ...upload,
    })
  }

  /** Uploads an image to a machine before there is a session on it, for a
   *  session's `saveImage` to name by the token this resolves to; only on a
   *  machine whose listing says `stagedImages`. With `file`, the image's own
   *  bytes go as a multipart form. */
  function stageImage(
    machine: string,
    {
      file,
      ...body
    }: Schemas['AgentStagedImageBody'] & { file?: Blob | undefined },
    onSent?: PwCodeUploadProgress,
    signal?: AbortSignal
  ): Promise<PwCodeResult<Schemas['AgentImageStaged']>> {
    const params = { path: { machine } }
    const upload = imageUpload(onSent, signal)
    return file
      ? client.POST('/api/code/machines/{machine}/image-files', {
          params,
          body: { file: '' },
          bodySerializer: imageForm(file, body.mime),
          ...upload,
        })
      : client.POST('/api/code/machines/{machine}/images', {
          params,
          body,
          ...upload,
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

  function useCheckpoints(machine: string, id: string, enabled: boolean) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/checkpoints',
      enabled
        ? { params: { path: { machine, id }, query: { timelines: true } } }
        : null,
      {
        revalidateOnFocus: false,
        dedupingInterval: 0,
        shouldRetryOnError: false,
      }
    )
  }

  /** What rewinding to the checkpoint would do to the files; null reads nothing. */
  function useRewindPreview(
    machine: string,
    id: string,
    checkpointId: string | null
  ) {
    return useQuery(
      '/api/code/machines/{machine}/sessions/{id}/checkpoints/{checkpointId}/files',
      checkpointId === null
        ? null
        : { params: { path: { machine, id, checkpointId } } },
      {
        revalidateOnFocus: false,
        dedupingInterval: 0,
        shouldRetryOnError: false,
      }
    )
  }

  function rewindSession(
    machine: string,
    id: string,
    body: Schemas['AgentRewindBody']
  ): Promise<PwCodeResult<Schemas['AgentRewindResult']>> {
    return client.POST('/api/code/machines/{machine}/sessions/{id}/rewind', {
      params: { path: { machine, id } },
      body,
    })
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
    // A lost send can need confirmation after the view and its SWR fetcher are gone.
    readSessionDetail: (machine: string, id: string) =>
      readDetail(machine, id, detailName(detailInit(machine, id)), undefined),
    preloadSessionDetail,
    preloadSubagentDetail,
    usePointedSession,
    seedSessionDetail,
    holdBranchDraft,
    takeBranchDraft,
    holdStartDraft,
    useStartDraft,
    dropStartDraft,
    sessionHistory,
    usePullRequests,
    useSessionPullRequestStates,
    useMachine,
    useSubagents,
    useSubagentDetail,
    stopSubagent,
    stopAllSubagents,
    dismissSubagent,
    useBackgroundShells,
    stopBackgroundShell,
    useSessionWorktree,
    leaveWorktree,
    useSessionMutations,
    createSession,
    sendMessage,
    steer,
    withdrawDirection,
    sendDirectionNow,
    withdrawQueued,
    messageSubagent,
    steerSubagent,
    withdrawSubagentDirection,
    sendSubagentDirectionNow,
    saveImage,
    stageImage,
    answerApproval,
    removeSessionDirectory,
    useCheckpoints,
    useRewindPreview,
    rewindSession,
    upgradePw,
    uploadPaste,
  }
}
