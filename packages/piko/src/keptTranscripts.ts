/** How many sessions keep what was read of them, those opened most recently,
 *  for a host that does not say. */
export const TRANSCRIPTS_KEPT = 10

/** What an API keeps of the sessions it read: a transcript is the largest
 *  thing read, and a reader who clicks through sessions would otherwise hold
 *  every one they opened. Each session opened most recently keeps what was
 *  read of it, as does one shown or followed; the rest is forgotten, and read
 *  again when its session is next opened. Sessions are named `machine/id`. */
export function keptTranscripts(kept: number) {
  /** Least recently opened first, each with what forgets a read of it, by the read's name. */
  const opened = new Map<string, Map<string, () => void>>()
  const followed = new Map<string, number>()

  function trim() {
    let newer = 0
    for (const [session, reads] of [...opened].reverse()) {
      if (newer++ < kept || followed.has(session)) {
        continue
      }
      opened.delete(session)
      for (const forget of reads.values()) {
        forget()
      }
    }
  }

  return {
    /** Counts the session as opened now and keeps `forget`, which forgets the
     *  read named `name`, for when it falls out. */
    open(session: string, name: string, forget: () => void) {
      const reads = opened.get(session) ?? new Map<string, () => void>()
      opened.delete(session)
      opened.set(session, reads.set(name, forget))
      trim()
    },
    /** Whether what was read of the session is kept, or it is shown or followed. */
    holds: (session: string) => opened.has(session) || followed.has(session),
    /** Keeps the session, as shown or followed, until the call this returns. */
    follow(session: string): () => void {
      followed.set(session, (followed.get(session) ?? 0) + 1)
      return () => {
        const left = (followed.get(session) ?? 1) - 1
        if (left > 0) {
          followed.set(session, left)
        } else {
          followed.delete(session)
        }
        // StrictMode stops following and follows again at once, so a session
        // is left only if it is still not followed a moment later.
        queueMicrotask(trim)
      }
    },
  }
}

export type KeptTranscripts = ReturnType<typeof keptTranscripts>
