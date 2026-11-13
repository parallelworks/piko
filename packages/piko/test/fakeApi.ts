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
}

/** A real API client whose requests `answer` replies to, recording each. */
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
    const { status = 200, body } = await state.answer(call)
    return new Response(
      status === 204 || body === undefined ? null : JSON.stringify(body),
      { status, headers: { 'Content-Type': 'application/json' } }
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
