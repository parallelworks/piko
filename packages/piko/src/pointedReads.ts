import { DateTime } from 'luxon'
import type { Schemas } from './apiClient'
import { isSession } from './session'

type Session = Schemas['AgentSession']
type SessionDetail = Schemas['AgentSessionDetail']

/** How many sessions pointed at keep what was read of them. */
const POINTED_KEPT = 3
/** How long a read made while its session was pointed at stands in for one made as it opens. */
const POINTED_FRESH_MS = 60_000
/** A running session moves on under its read, which its row need not say. */
const RUNNING_FRESH_MS = 10_000

/** What was read of a session before it was opened. */
export interface PwCodePointedRead {
  detail: SessionDetail | undefined
  /** Why the last read failed; `detail` keeps what an earlier one answered. */
  error: unknown
  reading: boolean
  /** When what `detail` holds was read, in milliseconds. */
  readAt: number | undefined
}

export const NOTHING_POINTED: PwCodePointedRead = {
  detail: undefined,
  error: undefined,
  reading: false,
  readAt: undefined,
}

interface Pointed {
  machine: string
  id: string
  read: Promise<SessionDetail>
  stop: AbortController
  /** An open took the read over, so leaving the session's row no longer gives it up. */
  taken: boolean
  shown: PwCodePointedRead
}

const nowMs = () => DateTime.now().toMillis()

/** Sessions' transcripts read while the reader points at them, by the name of
 *  each one's key, for a peek at one and for the page that opens it next. One
 *  is read at a time, since a reader on the way down a list means none of the
 *  rows they pass. */
export function pointedReads({
  read,
  isCurrent,
  forget,
}: {
  read: (
    machine: string,
    id: string,
    name: string,
    signal: AbortSignal
  ) => Promise<SessionDetail>
  /** Whether a session at rest still is what `detail` holds, by its listed row. */
  isCurrent: (listed: Session | undefined, detail: SessionDetail) => boolean
  /** Called with a session whose read is no longer kept. */
  forget: (machine: string, id: string) => void
}) {
  const pointed = new Map<string, Pointed>()
  const listeners = new Set<() => void>()
  let listing: readonly Session[] = []
  const tell = () => {
    for (const listener of listeners) {
      listener()
    }
  }

  const fresh = ({ shown }: Pointed, listed: Session | undefined): boolean => {
    if (shown.reading) {
      return true
    }
    if (!shown.detail || shown.readAt === undefined || shown.error) {
      return false
    }
    const age = nowMs() - shown.readAt
    return listed?.status === 'running'
      ? shown.detail.status === 'running' && age < RUNNING_FRESH_MS
      : isCurrent(listed, shown.detail) && age < POINTED_FRESH_MS
  }
  // One an open took over is its page's to forget.
  const drop = (name: string, entry: Pointed) => {
    pointed.delete(name)
    if (!entry.taken) {
      forget(entry.machine, entry.id)
    }
  }
  const giveUp = (except?: string) => {
    let gaveUp = false
    for (const [name, entry] of pointed) {
      if (name !== except && entry.shown.reading && !entry.taken) {
        entry.stop.abort()
        drop(name, entry)
        gaveUp = true
      }
    }
    if (gaveUp) {
      tell()
    }
  }

  return {
    /** The sessions as listed now, which say whether what was read still holds. */
    list(sessions: readonly Session[]) {
      listing = sessions
    },
    /** Starts reading `session` unless what is held of it still holds, and
     *  gives up a read on its way for another that nothing took. */
    point(session: Session, name: string) {
      const held = pointed.get(name)
      giveUp(name)
      if (held && fresh(held, session)) {
        return
      }
      pointed.delete(name)
      const stop = new AbortController()
      const entry: Pointed = {
        machine: session.machineId,
        id: session.id,
        read: read(session.machineId, session.id, name, stop.signal),
        stop,
        taken: false,
        shown: {
          ...(held?.shown ?? NOTHING_POINTED),
          error: undefined,
          reading: true,
        },
      }
      const settle = (shown: Partial<PwCodePointedRead>) => {
        entry.shown = { ...entry.shown, ...shown, reading: false }
        if (pointed.get(name) !== entry) {
          return
        }
        if (stop.signal.aborted) {
          pointed.delete(name)
        }
        tell()
      }
      entry.read.then(
        detail => settle({ detail, readAt: nowMs() }),
        (error: unknown) => settle({ error })
      )
      pointed.set(name, entry)
      for (const [other, old] of pointed) {
        if (pointed.size <= POINTED_KEPT) {
          break
        }
        drop(other, old)
      }
      tell()
    },
    /** Gives up a read on its way that nothing took. */
    leave: () => giveUp(),
    /** Whether a read no page took over is held of the session. */
    holds: (name: string) => pointed.get(name)?.taken === false,
    /** The read of the session being opened, once, while it still holds;
     *  `signal` gives it up from now on. One that no longer holds is dropped:
     *  the page reads the session itself, and its row can come to match what
     *  was dropped again after the page has read past it. */
    take(name: string, signal: AbortSignal | undefined) {
      const entry = pointed.get(name)
      if (!entry || entry.taken) {
        return undefined
      }
      const listed = listing.find(s => isSession(s, entry.machine, entry.id))
      if (!fresh(entry, listed)) {
        drop(name, entry)
        tell()
        return undefined
      }
      entry.taken = true
      const stop = () => entry.stop.abort(signal?.reason)
      if (signal?.aborted) {
        stop()
      } else {
        signal?.addEventListener('abort', stop, { once: true })
      }
      return entry.read
    },
    shown: (name: string): PwCodePointedRead =>
      pointed.get(name)?.shown ?? NOTHING_POINTED,
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
  }
}
