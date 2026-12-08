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
