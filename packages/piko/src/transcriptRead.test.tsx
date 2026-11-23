// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import createClient from 'openapi-fetch'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import type { PwCodePaths } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import { createTranscriptReads, readTailFirst } from './transcriptRead'

const item = (text: string) => ({ kind: 'assistant', text })
const session = {
  id: 's1',
  machineId: 'm1',
  status: 'idle',
  lastSeq: 7,
}
const tail = {
  ...session,
  history: [item('near the end'), item('the end')],
  historyStart: 2,
}
const older = [item('the start'), item('the middle')]
const written = JSON.stringify({ tail, older })
const whole = { ...session, history: [...older, ...tail.history] }
// As a slow connection delivers it: the tail and a little more, and then the rest.
const cut = written.indexOf(',"older":[') + 14
const [early, rest] = [written.slice(0, cut), written.slice(cut)]

/** A body written to as the test goes. */
function body() {
  const encoder = new TextEncoder()
  let controller!: ReadableStreamDefaultController<Uint8Array>
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      controller = c
    },
  })
  return {
    stream,
    push: (text: string | Uint8Array) =>
      controller.enqueue(
        typeof text === 'string' ? encoder.encode(text) : text
      ),
    end: () => controller.close(),
  }
}

const settle = (ms: number) =>
  act(() => new Promise(resolve => setTimeout(resolve, ms)))

describe('readTailFirst', () => {
  it('hands over the tail once it has arrived and the rest is still on its way', async () => {
    const sent = body()
    const onTail = vi.fn()
    const read = readTailFirst(sent.stream, onTail)
    sent.push(early)
    await settle(150)
    expect(onTail).toHaveBeenCalledExactlyOnceWith(tail)
    sent.push(rest)
    sent.end()
    expect(await read).toBe(written)
    expect(onTail).toHaveBeenCalledTimes(1)
  })

  // Over a fast connection the end and the rest come together, and a page that
  // drew the end first would draw the conversation twice.
  it('hands nothing over for a transcript that arrives whole', async () => {
    const sent = body()
    const onTail = vi.fn()
    const read = readTailFirst(sent.stream, onTail)
    sent.push(early)
    sent.push(rest)
    sent.end()
    expect(await read).toBe(written)
    await settle(150)
    expect(onTail).not.toHaveBeenCalled()
  })

  it('finds the tail whichever way the bytes are cut, a character and the mark between the parts included', async () => {
    const accented = JSON.stringify({
      tail: { ...tail, history: [item('déjà vu — 終わり')] },
      older,
    })
    const encoder = new TextEncoder()
    const bytes = encoder.encode(accented)
    // Where the mark starts, in bytes: the text before it holds longer characters.
    const mark = encoder.encode(
      accented.slice(0, accented.indexOf(',"older":['))
    ).length
    for (const cut of [1, 40, mark - 3, mark + 4]) {
      const sent = body()
      const onTail = vi.fn()
      const read = readTailFirst(sent.stream, onTail)
      // Byte by byte up to the cut, so every character is split somewhere.
      for (let i = 0; i < cut; i++) {
        sent.push(bytes.slice(i, i + 1))
      }
      sent.push(bytes.slice(cut, mark + 10))
      await settle(120)
      expect(onTail).toHaveBeenCalledTimes(1)
      expect(onTail.mock.calls[0]?.[0].history[0].text).toBe('déjà vu — 終わり')
      sent.push(bytes.slice(mark + 10))
      sent.end()
      expect(await read).toBe(accented)
    }
  })

  it('passes over the same mark inside the tail', async () => {
    const nested = JSON.stringify({
      tail: { ...tail, goal: { text: 'x', older: [1] } },
      older,
    })
    const sent = body()
    const onTail = vi.fn()
    const read = readTailFirst(sent.stream, onTail)
    sent.push(nested.slice(0, nested.lastIndexOf(',"older":[') + 12))
    await settle(120)
    expect(onTail).toHaveBeenCalledTimes(1)
    expect(onTail.mock.calls[0]?.[0].goal).toEqual({ text: 'x', older: [1] })
    sent.push(nested.slice(nested.lastIndexOf(',"older":[') + 12))
    sent.end()
    expect(await read).toBe(nested)
  })
})

/** A client whose transcript route answers with `answer`, recording paths. */
function platform(answer: (path: string) => Response | Promise<Response>) {
  const paths: string[] = []
  const client = createClient<PwCodePaths>({
    baseUrl: 'https://pw.test',
    fetch: async (request: Request) => {
      const { pathname } = new URL(request.url)
      paths.push(pathname)
      return answer(pathname)
    },
  })
  return { client, paths }
}
const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })

describe('a transcript read tail first', () => {
  it('is the session with its history whole, older first', async () => {
    const { client } = platform(() => json({ tail, older }))
    const reads = createTranscriptReads(client, false)
    const read = await reads.read('m1', 's1', 'k', undefined)
    expect(read).toEqual(whole)
    // Whole, its history starts where the session's does.
    expect(read).not.toHaveProperty('historyStart')
    expect(reads.tail('k')).toBeUndefined()
  })

  // The page and the platform are not always the same release.
  it('is read whole from a platform that predates the route', async () => {
    const { client, paths } = platform(path =>
      path.endsWith('/transcript')
        ? json({ code: 'not_found' }, 404)
        : json(whole)
    )
    const reads = createTranscriptReads(client, false)
    expect(await reads.read('m1', 's1', 'k', undefined)).toEqual(whole)
    expect(paths).toEqual([
      '/api/code/machines/m1/sessions/s1/transcript',
      '/api/code/machines/m1/sessions/s1',
    ])
  })

  // React Native's own fetch answers with no body to read as it arrives.
  it('is read whole through a fetch that hands over no body as it arrives', async () => {
    const paths: string[] = []
    const client = createClient<PwCodePaths>({
      baseUrl: 'https://pw.test',
      fetch: async (request: Request) => {
        const { pathname } = new URL(request.url)
        paths.push(pathname)
        const answer = json(
          pathname.endsWith('/transcript') ? { tail, older } : whole
        )
        if (pathname.endsWith('/transcript')) {
          Object.defineProperty(answer, 'body', { value: undefined })
        }
        return answer
      },
    })
    const reads = createTranscriptReads(client, false)
    expect(await reads.read('m1', 's1', 'k', undefined)).toEqual(whole)
    expect(paths).toEqual([
      '/api/code/machines/m1/sessions/s1/transcript',
      '/api/code/machines/m1/sessions/s1',
    ])
  })

  it('fails with what the platform answered: the session missing, or anything else', async () => {
    const missing = platform(() => json({ code: 'not_found' }, 404))
    await expect(
      createTranscriptReads(missing.client, false).read(
        'm1',
        's1',
        'k',
        undefined
      )
    ).rejects.toEqual({ code: 'not_found' })
    const down = platform(() => json({ code: 'machine_unreachable' }, 502))
    await expect(
      createTranscriptReads(down.client, false).read('m1', 's1', 'k', undefined)
    ).rejects.toEqual({ code: 'machine_unreachable' })
    expect(down.paths).toHaveLength(1)
  })
})

describe('a host that does not say its fetch streams', () => {
  it('reads the session whole, from the route it always has, and shows no end early', async () => {
    const { client, paths } = platform(() => json(whole))
    const api = createPwCodeApi(client)
    const { result } = renderHook(
      () => api.useSessionDetail('m1', 's1', undefined),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <SWRConfig value={{ provider: () => new Map() }}>
            {children}
          </SWRConfig>
        ),
      }
    )
    await waitFor(() => expect(result.current.data).toEqual(whole))
    expect(result.current.preview).toBeUndefined()
    expect(paths).toEqual(['/api/code/machines/m1/sessions/s1'])
  })
})

describe('a session whose transcript is still arriving', () => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      {children}
    </SWRConfig>
  )

  it('shows its end as a preview, then the session whole and no preview', async () => {
    const sent = body()
    const { client } = platform(() => new Response(sent.stream))
    const api = createPwCodeApi(client, { transcriptEndFirst: true })
    const { result } = renderHook(
      () => api.useSessionDetail('m1', 's1', undefined),
      { wrapper }
    )
    await act(async () => {})
    expect(result.current).toMatchObject({
      data: undefined,
      preview: undefined,
      isLoading: true,
    })

    sent.push(early)
    await waitFor(() => expect(result.current.preview).toEqual(tail))
    expect(result.current).toMatchObject({ data: undefined, isLoading: true })

    sent.push(rest)
    sent.end()
    await waitFor(() => expect(result.current.data).toEqual(whole))
    expect(result.current.preview).toBeUndefined()
    // Nothing draws the end again once the whole is there.
    await settle(30)
    expect(result.current).toMatchObject({ data: whole, preview: undefined })
  })

  it('shows no preview of a read that fails partway', async () => {
    const sent = body()
    const { client } = platform(() => new Response(sent.stream))
    const api = createPwCodeApi(client, { transcriptEndFirst: true })
    const { result } = renderHook(
      () => api.useSessionDetail('m1', 's1', undefined),
      { wrapper }
    )
    sent.push(early)
    await waitFor(() => expect(result.current.preview).toEqual(tail))
    sent.end()
    await waitFor(() => expect(result.current.error).toBeDefined())
    await waitFor(() => expect(result.current.preview).toBeUndefined())
    expect(result.current.data).toBeUndefined()
  })
})
