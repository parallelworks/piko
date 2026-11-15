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
  /** Whether the app is out of sight, where animation frames do not run, so
   *  frames are applied as they arrive. */
  hidden?: (() => boolean) | undefined
}

const INITIAL_RETRY_MS = 1000
const MAX_RETRY_MS = 30_000
const SOCKET_OPEN = 1
const SOCKET_CLOSED = 3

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
  return `/ws/code/machines/${encodeURIComponent(machine)}/sessions/${encodeURIComponent(id)}/events?after=${after}${previews}`
}

/** Frames after which the list of subagents may read differently: one started
 *  or ended, one asked for or got an approval, or a turn began or closed. */
export function changesSubagents(ev: StreamEvent): boolean {
  return (
    ev.type === 'subagent_start' ||
    ev.type === 'subagent_end' ||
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
}: {
  open: ((path: string) => WebSocket | Promise<WebSocket>) | undefined
  /** Read on every attempt, so a reconnect resumes where the last one left off. */
  path: () => string
  connectionKey: string
  enabled: boolean
  onOpen: () => void
  onMessage: (data: unknown) => void
  onClose: () => void
  /** Hands over what tries the socket at once if it is waiting to try again,
   *  for whoever learns its far end can be reached; returns what takes it back. */
  whenReachable?: (tryNow: () => void) => () => void
}): boolean {
  const [connected, setConnected] = useState(false)
  const latest = useRef({
    open,
    path,
    onOpen,
    onMessage,
    onClose,
    whenReachable,
  })
  latest.current = { open, path, onOpen, onMessage, onClose, whenReachable }

  // biome-ignore lint/correctness/useExhaustiveDependencies: the key is what reopens the socket
  useEffect(() => {
    if (!enabled || !latest.current.open) {
      return
    }
    let stopped = false
    let socket: WebSocket | null = null
    let attempts = 0
    let hurried = false
    let timer: ReturnType<typeof setTimeout> | undefined

    const retry = () => {
      const delay = Math.min(INITIAL_RETRY_MS * 2 ** attempts, MAX_RETRY_MS)
      attempts += 1
      timer = setTimeout(connect, delay)
    }
    // A socket the host could not open reads as one that closed before opening.
    const failed = () => {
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
      const opened = () => {
        if (socket !== ws) {
          return
        }
        attempts = 0
        hurried = false
        setConnected(true)
        latest.current.onOpen()
      }
      const closed = () => {
        // A superseded socket reports its close late; acting on it kills the live one.
        if (socket !== ws) {
          return
        }
        socket = null
        setConnected(false)
        latest.current.onClose()
        if (!stopped) {
          retry()
        }
      }
      ws.addEventListener('open', opened)
      ws.addEventListener('message', event => {
        if (socket === ws) {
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
      let made: WebSocket | Promise<WebSocket>
      try {
        made = opener(latest.current.path())
      } catch {
        failed()
        return
      }
      // Attached at once when opened at once, so no frame is missed.
      if ('then' in made) {
        made.then(attach, failed)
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
      const ws = socket
      socket = null
      ws?.close()
      setConnected(false)
    }
  }, [enabled, connectionKey])

  return connected
}

export function sessionEvents({
  openSocket,
  hidden,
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
   *  arrives in a burst, and rendering each frame of it plays the turn back. */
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
    const onEventRef = useRef(onEvent)
    onEventRef.current = onEvent
    const flush = useCallback(() => {
      if (frame.current !== null) {
        cancelAnimationFrame(frame.current)
        frame.current = null
      }
      const frames = pending.current
      pending.current = []
      for (const ev of frames) {
        onEventRef.current(ev)
      }
    }, [])
    // Frames still held for a session the reader has left are not the next one's.
    // biome-ignore lint/correctness/useExhaustiveDependencies: the key is what drops them
    useEffect(
      () => () => {
        if (frame.current !== null) {
          cancelAnimationFrame(frame.current)
          frame.current = null
        }
        pending.current = []
      },
      [key]
    )
    const connected = useReconnectingSocket({
      open: openSocket,
      path: () =>
        sessionEventsPath(machine, id, cursor?.() ?? 0, previewsByRef),
      connectionKey: key,
      enabled: cursor !== undefined,
      whenReachable: tryNow => whenListed(machine, tryNow),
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
        if (hidden?.()) {
          flush()
        } else if (frame.current === null) {
          frame.current = requestAnimationFrame(flush)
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
