import type { PwCodeClient, Schemas } from './apiClient'
import { PREVIEWS_BY_REF } from './images'

type SessionDetail = Schemas['AgentSessionDetail']
type Transcript = Schemas['AgentTranscript']
type HistoryItem = Schemas['HistoryItem']
type HistorySearch = Schemas['AgentHistorySearch']
type SubagentDetail = Schemas['SubagentDetail']

/** The part of a session's or subagent's detail that says where its history begins. */
type HistoryEnd = Pick<SessionDetail, 'historyStart' | 'historyPrefix'>

/** A session's conversation, or one of its subagents'. */
interface Conversation {
  machine: string
  id: string
  subId?: string | undefined
}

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

/** Whether a machine refused a read because the history its reader holds was
 *  rewritten since, as by a compaction. */
function historyChanged(error: unknown): boolean {
  return (error as { code?: unknown } | null)?.code === 'agents_history_changed'
}

/** The subagent as `read` has it, its history after what stands of the one
 *  `held`: a read reaches back only to where that had settled, and the history
 *  keeps the start it was opened with, so nothing drawn goes. */
function continued(held: SubagentDetail, read: SubagentDetail): SubagentDetail {
  const start = held.historyStart ?? 0
  const from = (read.historyStart ?? 0) - start
  const { historyStart: _start, earlier: _earlier, ...now } = read
  return {
    ...now,
    ...(start > 0 ? { historyStart: start } : {}),
    ...(held.earlier ? { earlier: held.earlier } : {}),
    ...(held.historyPrefix !== undefined
      ? { historyPrefix: held.historyPrefix }
      : {}),
    history: [
      ...(held.history ?? []).slice(0, Math.max(0, from)),
      ...(read.history ?? []).slice(Math.max(0, -from)),
    ],
  }
}

/** A page of a session's history, read before what was held of it. */
export interface PwCodeHistoryPage {
  /** Where its items begin in the session's whole history. */
  start: number
  items: HistoryItem[]
  /** The last prompt before it, when it does not begin with one. */
  prompt?: string | undefined
}

/** What reading history before the end a session was read with told. A
 *  rewrite of what was held, such as a rewind, leaves only its end to read
 *  anew, and `reread` says that read of it answered or failed. */
export type PwCodeHistoryEvent =
  | { type: 'page'; page: PwCodeHistoryPage }
  | { type: 'rewritten' }
  | { type: 'reread' }

/** The history read of a session from its end: where the end begins, and the
 *  pages read above it this visit, which a later read of the end keeps while
 *  it meets them. */
interface Held {
  tailStart: number
  tailPrefix: string
  /** Oldest first, the last ending where the end begins. */
  pages: PwCodeHistoryPage[]
  /** Where what is held begins, and the name of the history before it. */
  start: number
  prefix: string
  searches: Map<string, Promise<HistorySearch>>
  reading: Promise<PwCodeHistoryPage | null> | undefined
  /** A subagent as last read, which its next read adds to, and which of the reads that was. */
  subagent?: { detail: SubagentDetail; read: number }
}

/** A session's history read a page at a time, before the end its transcript was read with. */
export interface PwCodeSessionHistory {
  /** The pages read above `detail`'s history, oldest first: none unless they meet it. */
  pagesAbove: (detail: HistoryEnd) => readonly PwCodeHistoryPage[]
  /** Whether `detail` is the end what is held was read with, so a page read now goes in above it. */
  holds: (detail: HistoryEnd) => boolean
  /** Where what is held of the history begins; undefined for a session read whole,
   *  and while the end of one that was rewritten is read again. */
  start: () => number | undefined
  /** Why the end could not be read again after what was held was rewritten,
   *  until the next page asked for reads it again. */
  rereadFailed: () => unknown
  /** Reads the page before what is held. Resolves to it, or to null at the
   *  history's start or once what was held was rewritten. One read runs at a
   *  time. Asked for after the end of a rewrite could not be read again, it has
   *  that end read again first. */
  loadPage: () => Promise<PwCodeHistoryPage | null>
  /** Reads pages back to the newest item before what is held that matches
   *  `query`, and resolves to whether earlier items may match still. */
  findEarlier: (query: string, signal: AbortSignal) => Promise<boolean>
  subscribe: (listener: (event: PwCodeHistoryEvent) => void) => () => void
}

/** Reads sessions' transcripts so the end of one can be shown while the rest
 *  of it arrives, which over a slow connection is most of the wait; from a
 *  machine that reads history a page at a time, only the end is read, and the
 *  rest a page at a time as the reader asks for it. */
export function createTranscriptReads(
  client: PwCodeClient,
  previewsByRef: boolean
) {
  const tails = new Map<string, SessionDetail>()
  const seeds = new Map<string, SessionDetail>()
  const listeners = new Set<() => void>()
  const tell = () => {
    for (const listener of listeners) {
      listener()
    }
  }
  const query: { previews?: typeof PREVIEWS_BY_REF } = previewsByRef
    ? { previews: PREVIEWS_BY_REF }
    : {}

  const held = new Map<string, Held>()
  // Sessions whose history was rewritten under what was held, until their end is read again, with
  // why the last read of it failed.
  const rewritten = new Map<string, { failed?: unknown }>()
  const historyListeners = new Map<
    string,
    Set<(event: PwCodeHistoryEvent) => void>
  >()
  const keyOf = ({ machine, id, subId }: Conversation) =>
    subId === undefined ? `${machine}/${id}` : `${machine}/${id}/${subId}`
  const emit = (key: string, event: PwCodeHistoryEvent) => {
    for (const listener of historyListeners.get(key) ?? []) {
      listener(event)
    }
  }
  const forget = (key: string, which: Held) => {
    if (held.get(key) === which) {
      held.delete(key)
      rewritten.set(key, {})
      emit(key, { type: 'rewritten' })
    }
  }

  /** Holds the end a read answered with, keeping the pages above it when it starts where the end held did. */
  const holdEnd = (key: string, tail: HistoryEnd, prefix: string): Held => {
    const tailStart = tail.historyStart ?? 0
    const was = held.get(key)
    if (was?.tailStart === tailStart && was.tailPrefix === prefix) {
      return was
    }
    const end: Held = {
      tailStart,
      tailPrefix: prefix,
      pages: [],
      start: tailStart,
      prefix,
      searches: new Map(),
      reading: undefined,
    }
    held.set(key, end)
    return end
  }

  /** Runs a read of the end of a history rewritten under what was held, if it
   *  was, and says how it went. */
  const rereading = async <T>(
    key: string,
    signal: AbortSignal | undefined,
    read: () => Promise<T>
  ): Promise<T> => {
    // Only a read made after the rewrite says how reading its end again went.
    const rewrite = rewritten.get(key)
    try {
      const detail = await read()
      if (rewrite && rewritten.get(key) === rewrite) {
        rewritten.delete(key)
        emit(key, { type: 'reread' })
      }
      return detail
    } catch (error) {
      if (rewrite && rewritten.get(key) === rewrite && !signal?.aborted) {
        rewrite.failed = error
        emit(key, { type: 'reread' })
      }
      throw error
    }
  }

  const getPage = (
    { subId, ...path }: Conversation,
    at: { before: number; prefix: string }
  ) =>
    subId === undefined
      ? client.GET('/api/code/machines/{machine}/sessions/{id}/history', {
          params: { path, query: { ...query, ...at } },
        })
      : client.GET(
          '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/history',
          { params: { path: { ...path, subId }, query: at } }
        )

  const getMatches = (
    { subId, ...path }: Conversation,
    asked: { q: string; before: number; prefix: string }
  ) =>
    subId === undefined
      ? client.GET('/api/code/machines/{machine}/sessions/{id}/search', {
          params: { path, query: asked },
        })
      : client.GET(
          '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}/search',
          { params: { path: { ...path, subId }, query: asked } }
        )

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

  const readPage = async (
    conversation: Conversation,
    key: string,
    from: Held
  ): Promise<PwCodeHistoryPage | null> => {
    const { data, error, response } = await getPage(conversation, {
      before: from.start,
      prefix: from.prefix,
    })
    if (error !== undefined) {
      if (response.status === 409) {
        forget(key, from)
        return null
      }
      throw error
    }
    if (held.get(key) !== from || data.start >= from.start) {
      return null
    }
    const page = {
      start: data.start,
      items: data.items ?? [],
      prompt: data.prompt,
    }
    from.pages.unshift(page)
    from.start = data.start
    from.prefix = data.prefix
    emit(key, { type: 'page', page })
    return page
  }

  const search = async (
    conversation: Conversation,
    key: string,
    from: Held,
    q: string,
    signal: AbortSignal
  ): Promise<HistorySearch | null> => {
    let found = from.searches.get(q)
    if (!found) {
      found = (async () => {
        const { data, error, response } = await getMatches(conversation, {
          q,
          before: from.start,
          prefix: from.prefix,
        })
        if (error !== undefined) {
          if (response.status === 409) {
            forget(key, from)
          }
          throw error
        }
        return data
      })()
      from.searches.set(q, found)
      found.catch(() => from.searches.delete(q))
    }
    try {
      return await found
    } catch (error) {
      if (held.get(key) !== from) {
        return null
      }
      throw error
    } finally {
      signal.throwIfAborted()
    }
  }

  const histories = new Map<string, PwCodeSessionHistory>()
  let subagentReads = 0

  const readSubagentEnd = async (
    { machine, id, subId }: Conversation & { subId: string },
    onto: SubagentDetail | undefined,
    signal: AbortSignal | undefined
  ): Promise<SubagentDetail> => {
    const key = keyOf({ machine, id, subId })
    const read = ++subagentReads
    const { at, prefix } = onto?.settled ?? {}
    const { data, error } = await client.GET(
      '/api/code/machines/{machine}/sessions/{id}/subagents/{subId}',
      {
        params: {
          path: { machine, id, subId },
          query: {
            older: 'omit',
            tail: TAIL_ITEMS,
            ...(at !== undefined && prefix !== undefined
              ? { since: at, prefix }
              : {}),
          },
        },
        ...(signal ? { signal } : {}),
      }
    )
    if (error !== undefined) {
      throw error
    }
    if (data.historyPrefix === undefined) {
      // A machine or platform that predates reading a subagent from its end sends it whole.
      held.delete(key)
      return data
    }
    const detail = onto ? continued(onto, data) : data
    const from = detail.historyPrefix ?? data.historyPrefix
    // One asked for before another that has landed says less than what is held.
    if ((held.get(key)?.subagent?.read ?? 0) < read) {
      holdEnd(key, detail, from).subagent = { detail, read }
    }
    return detail
  }

  return {
    /** The session whole, as a host whose fetch does not stream reads it. */
    whole: (machine: string, id: string, signal: AbortSignal | undefined) =>
      readWhole(machine, id, signal ? { signal } : {}),
    /** The end of the transcript being read under `name`, until the read ends,
     *  or else the end it was seeded with. */
    tail: (name: string) => tails.get(name) ?? seeds.get(name),
    /** Shows `detail` as the end of the transcript kept under `name` until
     *  `unseed`, such as a new session's first message before any read of it. */
    seed: (name: string, detail: SessionDetail) => {
      seeds.set(name, detail)
      tell()
    },
    unseed: (name: string) => {
      if (seeds.delete(name)) {
        tell()
      }
    },
    subscribe: (listener: () => void) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    /** Forgets what was read of the session's history, or its subagent's, so it is read as if never read. */
    forget(machine: string, id: string, subId?: string) {
      const key = keyOf({ machine, id, subId })
      held.delete(key)
      rewritten.delete(key)
      histories.delete(key)
      if (!historyListeners.get(key)?.size) {
        historyListeners.delete(key)
      }
    },
    /** The session's history as read from its end, or its subagent's. */
    history(machine: string, id: string, subId?: string): PwCodeSessionHistory {
      const conversation = { machine, id, subId }
      const key = keyOf(conversation)
      const known = histories.get(key)
      if (known) {
        return known
      }
      const loadPage = () => {
        const from = held.get(key)
        if (!from || from.start === 0) {
          // The end of a rewrite whose last read failed is read again, and the page above follows it.
          const rewrite = rewritten.get(key)
          if (!from && rewrite?.failed !== undefined) {
            rewrite.failed = undefined
            emit(key, { type: 'rewritten' })
          }
          return Promise.resolve(null)
        }
        from.reading ??= readPage(conversation, key, from).finally(() => {
          from.reading = undefined
        })
        return from.reading
      }
      const holds: PwCodeSessionHistory['holds'] = detail => {
        const from = held.get(key)
        return (
          !!from &&
          detail.historyPrefix === from.tailPrefix &&
          (detail.historyStart ?? 0) === from.tailStart
        )
      }
      const history: PwCodeSessionHistory = {
        pagesAbove: detail =>
          holds(detail) ? (held.get(key)?.pages ?? []) : [],
        holds,
        start: () => held.get(key)?.start,
        rereadFailed: () => rewritten.get(key)?.failed,
        loadPage,
        async findEarlier(q, signal) {
          const from = held.get(key)
          if (!from || from.start === 0) {
            return false
          }
          const found = await search(conversation, key, from, q, signal)
          if (!found) {
            return false
          }
          const matches = found.matches ?? []
          const before = (at: number) => matches.filter(m => m < at)
          const newest = before(from.start).at(-1)
          if (newest === undefined && found.truncated) {
            // Those left out are older than every match held: the next page may hold them.
            await loadPage()
          }
          while (newest !== undefined && from.start > newest) {
            signal.throwIfAborted()
            if (!(await loadPage()) || held.get(key) !== from) {
              return false
            }
          }
          return (
            held.get(key) === from &&
            from.start > 0 &&
            (found.truncated || before(from.start).length > 0)
          )
        },
        subscribe(listener) {
          const set = historyListeners.get(key) ?? new Set()
          historyListeners.set(key, set.add(listener))
          return () => {
            set.delete(listener)
          }
        },
      }
      histories.set(key, history)
      return history
    },
    /** The session, whole or from its end. `name` is what its end is kept under meanwhile. */
    async read(
      machine: string,
      id: string,
      name: string,
      signal: AbortSignal | undefined
    ): Promise<SessionDetail> {
      return rereading(keyOf({ machine, id }), signal, () =>
        readEnd(machine, id, name, signal)
      )
    },
    /** The subagent, from its end where its machine reads one so. Unless
     *  `opening`, only what is recent is read, back to where what is held had
     *  settled, and goes after it. Held no longer standing, as after a
     *  compaction, it is opened anew, once for each read. */
    async readSubagent(
      machine: string,
      id: string,
      subId: string,
      opening: boolean,
      signal: AbortSignal | undefined
    ): Promise<SubagentDetail> {
      const conversation = { machine, id, subId }
      const key = keyOf(conversation)
      const was = opening ? undefined : held.get(key)
      if (was?.subagent) {
        try {
          return await readSubagentEnd(
            conversation,
            was.subagent.detail,
            signal
          )
        } catch (error) {
          if (!historyChanged(error)) {
            throw error
          }
          if (held.get(key) === was) {
            held.delete(key)
            rewritten.set(key, {})
          }
        }
      }
      return rereading(key, signal, () =>
        readSubagentEnd(conversation, undefined, signal)
      )
    },
  }

  async function readEnd(
    machine: string,
    id: string,
    name: string,
    signal: AbortSignal | undefined
  ): Promise<SessionDetail> {
    const aborts = signal ? { signal } : {}
    const key = keyOf({ machine, id })
    const since = held.get(key)?.tailStart
    const { data, error, response } = await client.GET(
      '/api/code/machines/{machine}/sessions/{id}/transcript',
      {
        params: {
          path: { machine, id },
          query: {
            ...query,
            tail: TAIL_ITEMS,
            older: 'omit',
            ...(since !== undefined ? { since } : {}),
          },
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
      held.delete(key)
      return readWhole(machine, id, aborts)
    }
    if (!data) {
      // A fetch that hands over no body as it arrives: nothing can be drawn
      // early, and the answer it holds is not the session's shape.
      held.delete(key)
      return readWhole(machine, id, aborts)
    }
    try {
      const text = await readTailFirst(data, tail => {
        tails.set(name, tail)
        tell()
      })
      const { tail, older } = JSON.parse(text) as Transcript
      if (tail.historyPrefix !== undefined && !older?.length) {
        holdEnd(key, tail, tail.historyPrefix)
        return tail
      }
      // A machine that predates reading history a page at a time sends it whole.
      held.delete(key)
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
  }
}
