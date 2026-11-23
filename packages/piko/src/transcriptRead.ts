import type { PwCodeClient, Schemas } from './apiClient'
import { PREVIEWS_BY_REF } from './images'

type SessionDetail = Schemas['AgentSessionDetail']
type Transcript = Schemas['AgentTranscript']

/** About how many history items the end of a transcript holds. */
const TAIL_ITEMS = 200

/** How long the rest of a transcript may take before its end is shown without
 *  it: one that arrives whole is drawn once. */
const TAIL_GRACE_MS = 80

// The answer is `{"tail":{…},"older":[…]}`, the tail written first. A quote
// inside a JSON string is escaped, so this is never part of one.
const OLDER = ',"older":['

function tailBefore(text: string, at: number): SessionDetail | undefined {
  try {
    return (JSON.parse(`${text.slice(0, at)}}`) as Partial<Transcript>).tail
  } catch {
    // The same bytes inside the tail, as a key of something it holds.
    return undefined
  }
}

/** Reads a transcript answered tail first and resolves to its text. `onTail` is
 *  handed the tail once it has arrived, if the rest is still on its way a
 *  moment later. */
export async function readTailFirst(
  stream: ReadableStream<Uint8Array>,
  onTail: (tail: SessionDetail) => void
): Promise<string> {
  const reader = stream.getReader()
  const decoder = new TextDecoder()
  let text = ''
  let from = 0
  let found = false
  let grace: ReturnType<typeof setTimeout> | undefined
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) {
        break
      }
      text += decoder.decode(value, { stream: true })
      while (!found) {
        const at = text.indexOf(OLDER, from)
        if (at < 0) {
          from = Math.max(0, text.length - OLDER.length)
          break
        }
        const tail = tailBefore(text, at)
        if (tail) {
          found = true
          grace = setTimeout(() => onTail(tail), TAIL_GRACE_MS)
        } else {
          from = at + 1
        }
      }
    }
  } finally {
    clearTimeout(grace)
  }
  return text + decoder.decode()
}

/** Reads sessions' transcripts so the end of one can be shown while the rest
 *  of it arrives, which over a slow connection is most of the wait. */
export function createTranscriptReads(
  client: PwCodeClient,
  previewsByRef: boolean
) {
  const tails = new Map<string, SessionDetail>()
  const listeners = new Set<() => void>()
  const tell = () => {
    for (const listener of listeners) {
      listener()
    }
  }
  const query: { previews?: typeof PREVIEWS_BY_REF } = previewsByRef
    ? { previews: PREVIEWS_BY_REF }
    : {}

  const readWhole = async (
    machine: string,
    id: string,
    aborts: { signal?: AbortSignal }
  ): Promise<SessionDetail> => {
    const { data, error } = await client.GET(
      '/api/code/machines/{machine}/sessions/{id}',
      {
        params: {
          path: { machine, id },
          ...(previewsByRef ? { query } : {}),
        },
        ...aborts,
      }
    )
    if (error !== undefined) {
      throw error
    }
    return data
  }

  return {
    /** The end of the transcript being read under `name`, until the read ends. */
    tail: (name: string) => tails.get(name),
    subscribe: (listener: () => void) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    /** The session, whole. `name` is what its end is kept under meanwhile. */
    async read(
      machine: string,
      id: string,
      name: string,
      signal: AbortSignal | undefined
    ): Promise<SessionDetail> {
      const aborts = signal ? { signal } : {}
      const { data, error, response } = await client.GET(
        '/api/code/machines/{machine}/sessions/{id}/transcript',
        {
          params: {
            path: { machine, id },
            query: { ...query, tail: TAIL_ITEMS },
          },
          parseAs: 'stream',
          ...aborts,
        }
      )
      if (error !== undefined) {
        // A platform that predates the route has nothing there: the session is
        // read whole, as before, and says so itself if it is the one missing.
        if (response.status !== 404 && response.status !== 405) {
          throw error
        }
        return readWhole(machine, id, aborts)
      }
      if (!data) {
        // A fetch that hands over no body as it arrives: nothing can be drawn
        // early, and the answer it holds is not the session's shape.
        return readWhole(machine, id, aborts)
      }
      try {
        const text = await readTailFirst(data, tail => {
          tails.set(name, tail)
          tell()
        })
        const { tail, older } = JSON.parse(text) as Transcript
        const { historyStart: _, ...session } = tail
        return {
          ...session,
          history: [...(older ?? []), ...(tail.history ?? [])],
        }
      } finally {
        // Once whoever reads the session has taken what this resolves to.
        setTimeout(() => {
          if (tails.delete(name)) {
            tell()
          }
        }, 0)
      }
    },
  }
}
