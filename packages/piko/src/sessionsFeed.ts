// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import { useSyncExternalStore } from 'react'
import type { Schemas } from './apiClient'
import {
  HEARTBEAT_S,
  type HeldSocket,
  holdSocket,
  isHeartbeat,
} from './heldSocket'
import type { PwCodeSocketOptions } from './sessionEvents'

type Listing = Schemas['AgentSessionsResponse']

/** Where the platform sends the sessions listing as it changes. */
export const SESSIONS_FEED_PATH = `/ws/code/sessions?heartbeat=${HEARTBEAT_S}`

function listingFrame(data: unknown): Listing | undefined {
  try {
    const frame = JSON.parse(String(data)) as {
      type?: unknown
      listing?: Listing
    }
    return frame.type === 'sessions' ? frame.listing : undefined
  } catch {
    return undefined
  }
}

/** The sessions listing as the platform sends it over a socket: at once, and
 *  again each time it changes. A listing that is polled for shows a change up
 *  to a poll late, and when a connection that went silent returns it waits
 *  most of a minute on the request it had out, which a fetch cannot take to
 *  another connection as a socket can. One socket serves every hook that reads
 *  the listing, open while any does and the app is in sight: out of sight the
 *  listing is not polled for either. */
export function sessionsFeed(
  { openSocket, hidden }: PwCodeSocketOptions,
  /** Told each listing, once however many read it. */
  onListing: (listing: Listing) => void
) {
  const readers = new Set<(listing: Listing) => void>()
  const watchers = new Set<() => void>()
  let fed = false
  // Whether the socket that is open has sent the listing.
  let sent = false
  let stop: (() => void) | undefined
  let tryNow: (() => void) | undefined
  // How much of what the page itself is writing into the listing has yet to land.
  let writing = 0

  function setFed(next: boolean) {
    if (fed !== next) {
      fed = next
      for (const notify of [...watchers]) {
        notify()
      }
    }
  }

  const socket: { current: HeldSocket } = {
    current: {
      open: openSocket,
      path: () => SESSIONS_FEED_PATH,
      // A new socket is sent the listing first, and one that carries on after
      // going silent already was.
      onOpen: revived => {
        sent &&= revived
        setFed(sent)
      },
      onClose: () => setFed(false),
      onMessage: data => {
        const listing = listingFrame(data)
        if (!listing) {
          return
        }
        sent = true
        setFed(true)
        onListing(listing)
        for (const read of [...readers]) {
          read(listing)
        }
      },
      whenReachable: now => {
        tryNow = now
        return () => {
          tryNow = undefined
        }
      },
      heartbeat: data => {
        // Out of sight nothing reads the listing, which the platform asks
        // every machine for: the socket is left at its next frame.
        if (hidden?.()) {
          queueMicrotask(() => {
            if (hidden()) {
              leave()
            }
          })
        }
        return isHeartbeat(data)
      },
    },
  }

  function open() {
    if (
      !stop &&
      openSocket &&
      readers.size > 0 &&
      writing === 0 &&
      !hidden?.()
    ) {
      stop = holdSocket(socket, () => {})
    }
  }

  function leave() {
    if (stop) {
      stop()
      stop = undefined
      sent = false
      setFed(false)
    }
  }

  /** Hands `reader` each listing until the returned call. */
  function read(reader: (listing: Listing) => void): () => void {
    readers.add(reader)
    open()
    return () => {
      readers.delete(reader)
      // StrictMode unmounts a hook and mounts it again at once, so the socket
      // closes only if nothing reads it a moment later.
      queueMicrotask(() => {
        if (readers.size === 0) {
          leave()
        }
      })
    }
  }

  /** Leaves the socket until the returned call, while the page itself writes
   *  the listing or reads it again. A listing the platform sent before that
   *  would put back what it changed; another socket's first listing is asked
   *  for after it opened. The listing is polled for meanwhile. */
  function pause(): () => void {
    writing += 1
    leave()
    let landed = false
    return () => {
      if (!landed) {
        landed = true
        writing -= 1
        open()
      }
    }
  }

  function watch(notify: () => void) {
    watchers.add(notify)
    return () => {
      watchers.delete(notify)
    }
  }

  /** Whether the listing comes over the socket, so that nothing need poll for it. */
  function useFed(): boolean {
    return useSyncExternalStore(
      watch,
      () => fed,
      () => false
    )
  }

  /** The platform answered, so a socket waiting to try again tries at once,
   *  and one left while the app was out of sight opens again. */
  function reachable() {
    open()
    tryNow?.()
  }

  return { read, pause, useFed, reachable }
}

export type SessionsFeed = ReturnType<typeof sessionsFeed>
