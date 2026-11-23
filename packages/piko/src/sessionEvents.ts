// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import type { Schemas } from './apiClient'
import { PREVIEWS_BY_REF } from './images'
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

const INITIAL_RETRY_MS = 1000
const MAX_RETRY_MS = 30_000
/** The seconds between the heartbeats a feed asks the platform for. */
export const HEARTBEAT_S = 10
/** How long a socket that has sent a heartbeat may say nothing: two are missed. */
const SILENT_AFTER_MS = 25_000
/** The platform gives a machine 15 seconds to answer before it refuses a socket. */
const OPEN_WITHIN_MS = 20_000
const SOCKET_OPEN = 1
const SOCKET_CLOSED = 3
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

/** Whether a frame is the heartbeat the platform sends a feed that asked for one. */
export function isHeartbeat(data: unknown): boolean {
  if (typeof data !== 'string' || data.length > 64) {
    return false
  }
  try {
    return (JSON.parse(data) as { type?: unknown }).type === 'heartbeat'
  } catch {
    return false
  }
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

/** What a held socket reads at each step, so its holder can change them
 *  without the socket reopening. */
export interface HeldSocket {
  open: ((path: string) => WebSocket | Promise<WebSocket>) | undefined
  /** Read on every attempt, so a reconnect resumes where the last one left off. */
  path: () => string
  /** `revived` when it is the socket that had gone silent, carrying on. */
  onOpen: (revived: boolean) => void
  onMessage: (data: unknown) => void
  onClose: () => void
  /** Hands over what tries the socket at once if it is waiting to try again,
   *  for whoever learns its far end can be reached; returns what takes it back. */
  whenReachable?: ((tryNow: () => void) => () => void) | undefined
  /** Whether a frame is the far end's heartbeat, which is no message. Once a
   *  socket has sent one, it is left when it says nothing for too long. */
  heartbeat?: ((data: unknown) => boolean) | undefined
}

/** Holds one socket open until the returned call, reopening it with backoff
 *  after it drops. */
export function holdSocket(
  latest: { current: HeldSocket },
  setConnected: (connected: boolean) => void
): () => void {
  let stopped = false
  let socket: WebSocket | null = null
  // The socket that went silent, kept in case its link returns before
  // another opens.
  let silent: WebSocket | null = null
  let attempt = 0
  let attempts = 0
  let hurried = false
  let timer: ReturnType<typeof setTimeout> | undefined
  let opening: ReturnType<typeof setTimeout> | undefined
  let silence: ReturnType<typeof setTimeout> | undefined

  const retry = () => {
    const delay = Math.min(INITIAL_RETRY_MS * 2 ** attempts, MAX_RETRY_MS)
    attempts += 1
    timer = setTimeout(connect, delay)
  }
  // A socket the host could not open reads as one that closed before opening.
  const failed = () => {
    clearTimeout(opening)
    if (stopped) {
      return
    }
    latest.current.onClose()
    retry()
  }
  const attach = (ws: WebSocket) => {
    if (stopped) {
      ws.close()
      return
    }
    socket = ws
    let beats = false
    const opened = () => {
      if (socket !== ws) {
        return
      }
      clearTimeout(opening)
      const left = silent
      silent = null
      left?.close()
      attempts = 0
      hurried = false
      setConnected(true)
      latest.current.onOpen(false)
    }
    // Its link came back before another socket opened, and it still has its
    // place in the feed.
    const revived = () => {
      silent = null
      clearTimeout(timer)
      timer = undefined
      clearTimeout(opening)
      attempt += 1
      const tried = socket
      socket = ws
      tried?.close()
      attempts = 0
      hurried = false
      setConnected(true)
      latest.current.onOpen(true)
    }
    // On a link that went silent no close comes for minutes. Another socket
    // is tried, and this one is kept: a browser opens one socket to a host
    // at a time, so the new one can wait behind another's attempt for
    // longer than this one's link takes to return.
    const wentSilent = () => {
      if (socket !== ws) {
        return
      }
      silent = ws
      socket = null
      setConnected(false)
      latest.current.onClose()
      connect()
    }
    const closed = () => {
      if (silent === ws) {
        silent = null
        return
      }
      // A superseded socket reports its close late; acting on it kills the live one.
      if (socket !== ws) {
        return
      }
      socket = null
      clearTimeout(opening)
      clearTimeout(silence)
      setConnected(false)
      latest.current.onClose()
      if (!stopped) {
        retry()
      }
    }
    ws.addEventListener('open', opened)
    // Timed from this socket's first heartbeat, which comes behind what it
    // had to catch up on: a far end that sends none is never timed, and
    // neither is a first frame a slow link takes long to carry, which a
    // socket opened in its place would only be sent again.
    const heartbeat = (data: unknown) => {
      const beat = latest.current.heartbeat?.(data) === true
      beats ||= beat
      if (beats) {
        clearTimeout(silence)
        silence = setTimeout(wentSilent, SILENT_AFTER_MS)
      }
      return beat
    }
    ws.addEventListener('message', event => {
      if (silent === ws) {
        revived()
      }
      if (socket === ws && !heartbeat(event.data)) {
        latest.current.onMessage(event.data)
      }
    })
    ws.addEventListener('close', closed)
    // A host that resolves once its socket opened, or failed to, hands it
    // over after the event it would have waited for.
    if (ws.readyState === SOCKET_OPEN) {
      opened()
    } else if (ws.readyState === SOCKET_CLOSED) {
      closed()
    }
  }
  function connect() {
    timer = undefined
    const opener = latest.current.open
    if (!opener) {
      return
    }
    attempt += 1
    const mine = attempt
    // An attempt this old will not open, and on a silent link it holds up
    // the one that would.
    opening = setTimeout(() => {
      const ws = socket
      socket = null
      latest.current.onClose()
      ws?.close()
      connect()
    }, OPEN_WITHIN_MS)
    let made: WebSocket | Promise<WebSocket>
    try {
      made = opener(latest.current.path())
    } catch {
      failed()
      return
    }
    // Attached at once when opened at once, so no frame is missed.
    if ('then' in made) {
      made.then(
        ws => (mine === attempt ? attach(ws) : ws.close()),
        () => {
          if (mine === attempt) {
            failed()
          }
        }
      )
    } else {
      attach(made)
    }
  }
  connect()
  // The backoff reaches half a minute, which a reader whose connection is
  // back would otherwise sit through: one waiting out a retry tries now.
  // Once for each time it drops, so a socket that cannot open while its far
  // end can be reached, behind a proxy that blocks them say, keeps to it.
  const forget = latest.current.whenReachable?.(() => {
    if (stopped || timer === undefined || hurried) {
      return
    }
    hurried = true
    clearTimeout(timer)
    attempts = 0
    connect()
  })
  return () => {
    stopped = true
    forget?.()
    clearTimeout(timer)
    clearTimeout(opening)
    clearTimeout(silence)
    const ws = socket
    const left = silent
    socket = null
    silent = null
    ws?.close()
    left?.close()
    setConnected(false)
  }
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

export function sessionEvents({
  openSocket,
  hidden,
  whenShown,
  previewsByRef = false,
}: PwCodeSocketOptions & { previewsByRef?: boolean | undefined }) {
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

  /** The machines a session feed is open to. */
  function useFedMachines(): ReadonlySet<string> {
    return useSyncExternalStore(subscribe, () => fedMachines)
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
