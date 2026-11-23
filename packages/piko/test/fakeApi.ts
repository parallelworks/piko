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
  answer: (call: Call) => Reply | Promise<Reply> = () => ({})
) {
  const calls: Call[] = []
  const state = { answer }
  const fetch = async (request: Request): Promise<Response> => {
    const url = new URL(request.url)
    const text = await request.text()
    const call: Call = {
      method: request.method,
      path: decodeURIComponent(url.pathname),
      query: Object.fromEntries(url.searchParams),
      body: text ? JSON.parse(text) : undefined,
      signal: request.signal,
    }
    calls.push(call)
    const session = TRANSCRIPT.exec(call.path)?.[1]
    const reply = await state.answer(
      session ? { ...call, path: session } : call
    )
    const { status = 200 } = reply
    const body =
      session && status === 200
        ? tailFirst(reply.body, Number(call.query['tail']))
        : reply.body
    const headers = { 'Content-Type': 'application/json' }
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
