// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import type { Schemas } from './apiClient'
import {
  HEARTBEAT_S,
  type HeldSocket,
  holdSocket,
  isHeartbeat,
} from './heldSocket'
import { PREVIEWS_BY_REF } from './images'
import type { KeptTranscripts } from './keptTranscripts'
import { isConnected } from './machine'

type StreamEvent = Schemas['AgentStreamEvent']
type Machine = Schemas['AgentMachine']

export interface PwCodeSocketOptions {
  /** Opens a WebSocket to `path` on the platform's host, signed in as the API
   *  client is. Resolving asynchronously lets a host fetch a token first. Each
   *  reconnect calls it again, with the path resuming after the last frame. */
  openSocket?: ((path: string) => WebSocket | Promise<WebSocket>) | undefined
  /** Whether the app is out of sight, where animation frames do not run. A
   *  reply streaming there is applied about once a second, and every other
   *  frame as it arrives. */
  hidden?: (() => boolean) | undefined
  /** Calls `shown` each time the app comes back into sight, until the returned
   *  call, so what streamed while it was hidden is drawn at once. */
  whenShown?: ((shown: () => void) => () => void) | undefined
}

/** How long a hidden app holds a streaming reply's frames: each one applied
 *  re-renders the transcript and reads its layout. */
export const HIDDEN_STREAM_MS = 1000

/** Frames a reply sends many times a second while it streams. */
function streams(ev: StreamEvent): boolean {
  return (
    ev.type === 'chunk' || ev.type === 'reasoning' || ev.type === 'tool_update'
  )
}

/** The path a session's event feed is served at, resuming after frame `after`.
 *  With `previewsByRef` the images a tool read come without their previews,
 *  which the host loads by URL: a preview is tens of kilobytes, and over a slow
 *  connection what the session says next waits behind it. */
export function sessionEventsPath(
  machine: string,
  id: string,
  after: number,
  previewsByRef = false
): string {
  const previews = previewsByRef ? `&previews=${PREVIEWS_BY_REF}` : ''
  return `/ws/code/machines/${encodeURIComponent(machine)}/sessions/${encodeURIComponent(id)}/events?after=${after}${previews}&heartbeat=${HEARTBEAT_S}`
}

/** Frames after which the list of subagents may read differently: one started,
 *  ended or was dismissed, one asked for or got an approval, or a turn began or closed. */
export function changesSubagents(ev: StreamEvent): boolean {
  return (
    ev.type === 'subagent_start' ||
    ev.type === 'subagent_end' ||
    ev.type === 'subagent_dismissed' ||
    ev.type === 'approval_request' ||
    ev.type === 'approval_resolved' ||
    ev.type === 'user_message' ||
    ev.type === 'done' ||
    ev.type === 'error'
  )
}

/** Calls `refresh` on each event of `types` the session's feed sends while `on`, except one `skip` holds back. */
export function useRefreshOn(
  on: boolean,
  subscribe: (listener: (event: StreamEvent) => void) => () => void,
  types: readonly StreamEvent['type'][],
  refresh: () => unknown,
  skip?: (event: StreamEvent) => boolean
) {
  const latest = useRef({ types, refresh, skip })
  latest.current = { types, refresh, skip }
  useEffect(
    () =>
      on
        ? subscribe(event => {
            const now = latest.current
            if (now.types.includes(event.type) && !now.skip?.(event)) {
              void now.refresh()
            }
          })
        : undefined,
    [on, subscribe]
  )
}

/** `machines` with each one in `fed` that the listing lost counted as connected. */
export function reachedByFeed(
  machines: Machine[],
  fed: ReadonlySet<string>
): Machine[] {
  const lost = (m: Machine) => fed.has(m.id) && !isConnected(m)
  if (!machines.some(lost)) {
    return machines
  }
  return machines.map(m => {
    if (!lost(m)) {
      return m
    }
    const { error: _, ...reached } = m
    return { ...reached, status: 'connected' }
  })
}

/** Holds one socket open while `enabled`, reopening it with backoff after it
 *  drops, and from scratch whenever `connectionKey` changes. */
function useReconnectingSocket({
  open,
  path,
  connectionKey,
  enabled,
  onOpen,
  onMessage,
  onClose,
  whenReachable,
  heartbeat,
}: HeldSocket & { connectionKey: string; enabled: boolean }): boolean {
  const [connected, setConnected] = useState(false)
  const latest = useRef<HeldSocket>({
    open,
    path,
    onOpen,
    onMessage,
    onClose,
    whenReachable,
    heartbeat,
  })
  latest.current = {
    open,
    path,
    onOpen,
    onMessage,
    onClose,
    whenReachable,
    heartbeat,
  }

  // biome-ignore lint/correctness/useExhaustiveDependencies: the key is what reopens the socket
  useEffect(() => {
    if (!enabled || !latest.current.open) {
      return
    }
    return holdSocket(latest, setConnected)
  }, [enabled, connectionKey])

  return connected
}

export function sessionEvents(
  {
    openSocket,
    hidden,
    whenShown,
    previewsByRef = false,
  }: PwCodeSocketOptions & { previewsByRef?: boolean | undefined },
  kept?: Pick<KeptTranscripts, 'follow'>
) {
  const openFeeds = new Map<string, number>()
  const listeners = new Set<() => void>()
  let fedMachines: ReadonlySet<string> = new Set()

  function countFeed(machine: string, by: 1 | -1) {
    const open = (openFeeds.get(machine) ?? 0) + by
    const fed = open > 0
    if (fed) {
      openFeeds.set(machine, open)
    } else {
      openFeeds.delete(machine)
    }
    if (fed !== fedMachines.has(machine)) {
      fedMachines = new Set(openFeeds.keys())
      for (const notify of listeners) {
        notify()
      }
    }
  }

  function subscribe(notify: () => void) {
    listeners.add(notify)
    return () => {
      listeners.delete(notify)
    }
  }

  // What tries each machine's feeds that are waiting to try again.
  const waiting = new Map<string, Set<() => void>>()
  function whenListed(machine: string, tryNow: () => void) {
    const feeds = waiting.get(machine) ?? new Set<() => void>()
    waiting.set(machine, feeds.add(tryNow))
    return () => {
      feeds.delete(tryNow)
      if (feeds.size === 0) {
        waiting.delete(machine)
      }
    }
  }

  /** The listing answered, so the platform can be reached: a feed waiting to
   *  try a machine the listing shows connected again tries at once, once for
   *  each time it drops. */
  function listed(machines: readonly Machine[]) {
    for (const machine of machines) {
      if (isConnected(machine)) {
        for (const tryNow of [...(waiting.get(machine.id) ?? [])]) {
          tryNow()
        }
      }
    }
  }

  /** Which of `among` a session feed is open to: the same set until a feed
   *  to one of them opens or closes, so a feed to any other draws nothing. */
  function useFedMachines(among: readonly string[]): ReadonlySet<string> {
    const fed = useSyncExternalStore(subscribe, () =>
      among.filter(id => fedMachines.has(id)).join('\n')
    )
    return useMemo(() => new Set(fed ? fed.split('\n') : []), [fed])
  }

  /** The transcript owns the cursor; this only reconnects from it. Frames are
   *  applied once per animation frame: the backlog a reconnect catches up on
   *  arrives in a burst, and rendering each frame of it plays the turn back.
   *  Out of sight, where none run, a streaming reply is applied about once a
   *  second and anything else at once, after it. */
  function useSessionEvents(
    machine: string,
    id: string,
    cursor: (() => number) | undefined,
    onEvent: (event: StreamEvent) => void
  ): { connected: boolean; disconnected: boolean } {
    const key = `${machine}/${id}`
    // `disconnected` is not `!connected`: the socket is closed until it first opens, which is no disconnect.
    const [feed, setFeed] = useState<{ key: string; open: boolean } | null>(
      null
    )
    const pending = useRef<StreamEvent[]>([])
    const frame = useRef<number | null>(null)
    const held = useRef<ReturnType<typeof setTimeout> | null>(null)
    const onEventRef = useRef(onEvent)
    onEventRef.current = onEvent
    const unschedule = useCallback(() => {
      if (frame.current !== null) {
        cancelAnimationFrame(frame.current)
        frame.current = null
      }
      if (held.current !== null) {
        clearTimeout(held.current)
        held.current = null
      }
    }, [])
    const flush = useCallback(() => {
      unschedule()
      const frames = pending.current
      pending.current = []
      for (const ev of frames) {
        onEventRef.current(ev)
      }
    }, [unschedule])
    // Frames still held for a session the reader has left are not the next one's.
    // biome-ignore lint/correctness/useExhaustiveDependencies: the key is what drops them
    useEffect(
      () => () => {
        unschedule()
        pending.current = []
      },
      [key]
    )
    useEffect(() => whenShown?.(flush), [flush])
    const live = cursor !== undefined
    useEffect(() => (live ? kept?.follow(key) : undefined), [live, key])
    const connected = useReconnectingSocket({
      open: openSocket,
      path: () =>
        sessionEventsPath(machine, id, cursor?.() ?? 0, previewsByRef),
      connectionKey: key,
      enabled: cursor !== undefined,
      whenReachable: tryNow => whenListed(machine, tryNow),
      heartbeat: isHeartbeat,
      onOpen: () => setFeed({ key, open: true }),
      // Applied before the reconnect reads the cursor, so it resumes after them.
      onClose: () => {
        flush()
        setFeed({ key, open: false })
      },
      onMessage: data => {
        let parsed: StreamEvent
        try {
          parsed = JSON.parse(String(data)) as StreamEvent
        } catch {
          return
        }
        pending.current.push(parsed)
        if (!hidden?.()) {
          frame.current ??= requestAnimationFrame(flush)
        } else if (streams(parsed)) {
          held.current ??= setTimeout(flush, HIDDEN_STREAM_MS)
        } else {
          flush()
        }
      },
    })
    const open = feed?.key === key ? feed.open : undefined
    // The socket's own flag is still the last session's for a render after the key changes.
    const reading = connected && open === true
    useEffect(() => {
      if (!reading) {
        return
      }
      countFeed(machine, 1)
      return () => countFeed(machine, -1)
    }, [reading, machine])
    return { connected: reading, disconnected: open === false }
  }

  return { useSessionEvents, useFedMachines, listed }
}
