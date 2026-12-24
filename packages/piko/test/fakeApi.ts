import createClient from 'openapi-fetch'
import type { PwCodePaths } from '../src/apiClient'

export interface Call {
  method: string
  path: string
  query: Record<string, string>
  body: unknown
  signal: AbortSignal
}

export interface Reply {
  status?: number
  body?: unknown
  /** A transcript read tail first arrives up to its tail, and the rest of it
   *  once this settles: a slow connection. */
  rest?: Promise<unknown>
}

const TRANSCRIPT =
  /^(\/api\/code\/machines\/[^/]+\/sessions\/[^/]+)\/transcript$/
const PAGED =
  /^(\/api\/code\/machines\/[^/]+\/sessions\/[^/]+(?:\/subagents\/[^/]+)?)\/(history|search)$/
const SUBAGENT =
  /^\/api\/code\/machines\/[^/]+\/sessions\/[^/]+\/subagents\/[^/]+$/

/** How a machine that reads history a page at a time answers: about `tail`
 *  items at the end, `page` at a time before them. Bump `epoch` to rewrite the
 *  history, which changes the name of every part of it. A machine whose pw is
 *  older answers `withoutPrompts`: a page doesn't say which prompt came before it. */
export interface PagedHistory {
  tail: number
  page: number
  epoch?: number
  withoutPrompts?: boolean
}

type Item = { kind: string; text?: string; callId?: string }

// Where a page may start: every call before it has its result.
function cleanStart(history: Item[], at: number): boolean {
  if (at === 0) {
    return true
  }
  if (at >= history.length || history[at]?.kind === 'tool_result') {
    return false
  }
  let open = 0
  for (const item of history.slice(0, at)) {
    if (item.kind === 'tool_call') {
      open++
    } else if (item.kind === 'tool_result') {
      open = Math.max(open - 1, 0)
    }
  }
  return open === 0
}

function startFrom(history: Item[], from: number): number {
  let at = Math.max(0, from)
  while (at > 0 && !cleanStart(history, at)) {
    at--
  }
  return at
}

// How far a history stands as it is: its last clean start, before any call with no result yet.
function settledAt(history: Item[]): number {
  const answered = new Set(
    history.flatMap(item => (item.kind === 'tool_result' ? [item.callId] : []))
  )
  const waiting = history.findIndex(
    item => item.kind === 'tool_call' && !answered.has(item.callId)
  )
  const last = startFrom(history, history.length - 1)
  return waiting === -1 ? last : Math.min(last, waiting)
}

function pagedAnswer(
  paged: PagedHistory,
  route: string,
  session: { history?: Item[] | null },
  query: Record<string, string>
): { status: number; body: unknown } {
  const history = session.history ?? []
  const prefix = (n: number) => `e${paged.epoch ?? 0}:${n}`
  const tailStart = startFrom(history, history.length - paged.tail)
  if (route === 'transcript') {
    const since = query['since'] === undefined ? -1 : Number(query['since'])
    const s =
      since >= 0 &&
      since <= tailStart &&
      since >= tailStart - 2 * paged.tail &&
      cleanStart(history, since)
        ? since
        : tailStart
    return {
      status: 200,
      body: {
        tail: {
          ...session,
          history: history.slice(s),
          ...(s > 0 ? { historyStart: s } : {}),
          historyPrefix: prefix(s),
        },
        older: [],
      },
    }
  }
  const rewritten = { status: 409, body: { code: 'agents_history_changed' } }
  if (route === 'subagent') {
    const since =
      query['since'] === undefined ? undefined : Number(query['since'])
    if (
      since !== undefined &&
      (since > history.length || query['prefix'] !== prefix(since))
    ) {
      return rewritten
    }
    const settled = settledAt(history)
    const s = Math.min(tailStart, settled, since ?? history.length)
    const before = history.slice(0, s)
    return {
      status: 200,
      body: {
        ...session,
        history: history.slice(s),
        ...(s > 0
          ? {
              historyStart: s,
              earlier: {
                fromMain: before.some(item => 'fromMain' in item),
                prompts: before.flatMap(item =>
                  item.kind === 'user' && !('fromMain' in item)
                    ? [item.text]
                    : []
                ),
              },
            }
          : {}),
        historyPrefix: prefix(s),
        settled: { at: settled, prefix: prefix(settled) },
      },
    }
  }
  const before = Number(query['before'])
  if (before > history.length || query['prefix'] !== prefix(before)) {
    return rewritten
  }
  if (route === 'history') {
    const start = startFrom(history, before - paged.page)
    const prompt =
      history[start]?.kind === 'user'
        ? undefined
        : history.slice(0, start).findLast(item => item.kind === 'user')?.text
    return {
      status: 200,
      body: {
        items: history.slice(start, before),
        start,
        prefix: prefix(start),
        ...(prompt && !paged.withoutPrompts ? { prompt } : {}),
      },
    }
  }
  const q = (query['q'] ?? '').toLowerCase()
  return {
    status: 200,
    body: {
      matches: history.flatMap((item, at) =>
        item.text?.toLowerCase().includes(q) ? [at] : []
      ),
      truncated: false,
    },
  }
}

// As the platform answers a transcript read: the session, its history in two
// parts with about the last `items` of it in the tail.
function tailFirst(session: unknown, items: number): unknown {
  if (!session || typeof session !== 'object') {
    return session
  }
  const history = (session as { history?: unknown[] | null }).history ?? []
  const at = Math.max(0, history.length - items)
  return {
    tail: {
      ...session,
      history: history.slice(at),
      ...(at > 0 ? { historyStart: at } : {}),
    },
    older: history.slice(0, at),
  }
}

/** A real API client whose requests `answer` replies to, recording each. A
 *  session's transcript read tail first is answered from what `answer` replies
 *  for the session itself, as the platform splits the same transcript. */
export function fakeApi(
  answer: (call: Call) => Reply | Promise<Reply> = () => ({}),
  /** Set, a session's transcript or a subagent asked for with older=omit is
   *  answered from its end, and its pages and search are answered, as such a
   *  machine does. */
  paged?: PagedHistory
) {
  const calls: Call[] = []
  const state = { answer }
  const fetch = async (request: Request): Promise<Response> => {
    const url = new URL(request.url)
    const multipart = request.headers
      .get('Content-Type')
      ?.startsWith('multipart/form-data')
    const form = multipart ? await request.clone().formData() : undefined
    const text = await request.text()
    const call: Call = {
      method: request.method,
      path: decodeURIComponent(url.pathname),
      query: Object.fromEntries(url.searchParams),
      body: form ?? (text ? JSON.parse(text) : undefined),
      signal: request.signal,
    }
    calls.push(call)
    const headers = { 'Content-Type': 'application/json' }
    const [, pagedSession, pagedRoute] = PAGED.exec(call.path) ?? []
    const omits = call.query['older'] === 'omit'
    const subagent = omits && SUBAGENT.test(call.path)
    const endOnly = omits
      ? (TRANSCRIPT.exec(call.path)?.[1] ?? (subagent ? call.path : undefined))
      : undefined
    if (paged && (pagedSession || endOnly)) {
      const path = pagedSession ?? endOnly ?? ''
      const reply = await state.answer({ ...call, path })
      if ((reply.status ?? 200) !== 200) {
        return new Response(JSON.stringify(reply.body), {
          status: reply.status ?? 200,
          headers,
        })
      }
      const { status, body } = pagedAnswer(
        paged,
        pagedRoute ?? (subagent ? 'subagent' : 'transcript'),
        reply.body as { history?: Item[] | null },
        call.query
      )
      return new Response(JSON.stringify(body), { status, headers })
    }
    const session = TRANSCRIPT.exec(call.path)?.[1]
    const reply = await state.answer(
      session ? { ...call, path: session } : call
    )
    const { status = 200 } = reply
    const body =
      session && status === 200
        ? tailFirst(reply.body, Number(call.query['tail']))
        : reply.body
    if (session && reply.rest && status === 200) {
      const text = JSON.stringify(body)
      const cut = text.indexOf(',"older":[') + 12
      const encoder = new TextEncoder()
      return new Response(
        new ReadableStream<Uint8Array>({
          async start(controller) {
            controller.enqueue(encoder.encode(text.slice(0, cut)))
            await reply.rest
            controller.enqueue(encoder.encode(text.slice(cut)))
            controller.close()
          },
        }),
        { status, headers }
      )
    }
    return new Response(
      status === 204 || body === undefined ? null : JSON.stringify(body),
      { status, headers }
    )
  }
  const client = createClient<PwCodePaths>({
    baseUrl: 'https://pw.test',
    fetch,
  })
  return {
    client,
    calls,
    /** Answers a request as the client's own fetch does, for a fetch a test lends in its place. */
    fetch,
    /** Replaces how requests from here on are answered. */
    answer: (next: (call: Call) => Reply | Promise<Reply>) => {
      state.answer = next
    },
  }
}

/** Answers held until `release` is called, in the order they were asked. */
export function heldAnswers() {
  const held: ((reply: Reply) => void)[] = []
  return {
    held,
    answer: () =>
      new Promise<Reply>(resolve => {
        held.push(resolve)
      }),
    release: (reply: Reply) => {
      for (const resolve of held.splice(0)) {
        resolve(reply)
      }
    },
  }
}
