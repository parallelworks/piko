// @vitest-environment jsdom
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { type ReactNode, StrictMode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agents.json'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import type { ClaudeLoginEvent } from './claudeApi'
import {
  type ClaudeSignInTerminal,
  canOpenSignInLink,
  useClaudeSignIn,
} from './claudeSignIn'
import { createPwCodeApi } from './createPwCodeApi'

type Status = ClaudeLoginEvent['login']['status']

const machine = '0123456789abcdef01234567'
const sessionId = '20261030-120000-abcdef'
const prompt = 'Official sign-in prompt'
const address =
  'https://claude.com/cai/oauth/authorize?code=true&client_id=abc&state=xyz'

function frame(
  status: Status = 'running',
  text = prompt,
  offset = 0,
  id = 'a'.repeat(32)
): ClaudeLoginEvent {
  const bytes = new TextEncoder().encode(text)
  return {
    login: {
      id,
      account: 'work',
      status,
      expiresAt: '2026-10-30T23:00:00Z',
      email: 'work@example.test',
    },
    data: Buffer.from(bytes).toString('base64url'),
    offset,
    next: offset + bytes.length,
  }
}

const isStart = (c: Call) => c.method === 'POST' && c.path.endsWith('/logins')
const isInput = (c: Call) => c.method === 'POST' && c.path.endsWith('/input')
const isCancel = (c: Call) => c.method === 'DELETE'

/** A machine whose sign-in starts with `started`, whose reads wait until the
 *  test answers them, and which takes input as `replies.input` says. */
function signInMachine(started: () => Reply | Promise<Reply>) {
  const reads: { call: Call; answer: (reply: Reply) => void }[] = []
  const replies = { input: (): Reply => ({ status: 204 }) }
  const fake = fakeApi(call => {
    if (isStart(call)) {
      return started()
    }
    if (isInput(call)) {
      return replies.input()
    }
    if (call.method === 'GET') {
      return new Promise<Reply>((resolve, reject) => {
        reads.push({ call, answer: resolve })
        call.signal.addEventListener('abort', () => reject(call.signal.reason))
      })
    }
    return { status: 204 }
  })
  return { ...fake, reads, replies, api: createPwCodeApi(fake.client) }
}

function fakeTerminal() {
  const screen = {
    size: { columns: 80, rows: 24 },
    written: '',
    resets: 0,
    inputEnabled: undefined as boolean | undefined,
    focused: 0,
  }
  const decoder = new TextDecoder()
  const terminal: ClaudeSignInTerminal = {
    size: () => screen.size,
    write: bytes => {
      screen.written += decoder.decode(bytes, { stream: true })
    },
    reset: () => {
      screen.written = ''
      screen.resets++
    },
    setInputEnabled: enabled => {
      screen.inputEnabled = enabled
    },
    focus: () => {
      screen.focused++
    },
  }
  return { screen, terminal }
}

function wrapper({ children }: { children: ReactNode }) {
  return (
    <StrictMode>
      <IntlProvider locale='en' messages={{ agents: en }}>
        {children}
      </IntlProvider>
    </StrictMode>
  )
}

function renderSignIn(
  started: () => Reply | Promise<Reply> = () => ({ body: frame() }),
  onUse?: () => void
) {
  const machineApi = signInMachine(started)
  const { screen, terminal } = fakeTerminal()
  const onSignedIn = vi.fn()
  const hook = renderHook(
    () =>
      useClaudeSignIn(machineApi.api, {
        machine,
        machineName: 'My computer',
        sessionId,
        account: 'work',
        terminal,
        onSignedIn,
        onUse,
      }),
    { wrapper }
  )
  return { ...machineApi, ...hook, screen, onSignedIn }
}

afterEach(cleanup)

it('starts once at the terminal’s size, then follows the output it draws and keeps', async () => {
  const { result, calls, reads, screen } = renderSignIn()
  expect(result.current.starting).toBe(true)
  await waitFor(() => expect(reads).toHaveLength(1))

  expect(calls.filter(isStart)).toMatchObject([
    { body: { account: 'work', sessionId, columns: 80, rows: 24 } },
  ])
  expect(reads[0]?.call.query).toEqual({
    after: String(frame().next),
    status: 'running',
    wait: 'false',
  })
  expect(screen.written).toBe(prompt)
  expect(screen.inputEnabled).toBe(true)
  expect(screen.focused).toBe(1)
  expect(result.current).toMatchObject({
    starting: false,
    acceptsInput: true,
    output: prompt,
    link: null,
    finished: false,
    canReconnect: false,
    canRetry: false,
    status: en.claude.signInStatus.running,
  })

  await act(async () => {
    reads[0]?.answer({ body: frame('running', ' more', frame().next) })
  })
  expect(screen.written).toBe(`${prompt} more`)
  expect(result.current.output).toBe(`${prompt} more`)
  await waitFor(() => expect(reads).toHaveLength(2))
  expect(reads[1]?.call.query).toMatchObject({ wait: 'true' })
})

it('offers the sign-in address once all of it has arrived', async () => {
  const first = `visit: ${address.slice(0, 50)}`
  const { result, reads } = renderSignIn(() => ({
    body: frame('running', first),
  }))
  await waitFor(() => expect(reads).toHaveLength(1))
  expect(result.current.link).toBeNull()
  await act(async () => {
    reads[0]?.answer({
      body: frame(
        'running',
        `${address.slice(50)}\r\nPaste code here if prompted > `,
        frame('running', first).next
      ),
    })
  })
  expect(result.current.link).toBe(address)
})

it('offers the sign-in page only while the sign-in runs, and words the view until it completes', async () => {
  const printed = `visit: ${address}\r\n`
  const { result, reads } = renderSignIn(() => ({
    body: frame('running', printed),
  }))
  await waitFor(() => expect(reads).toHaveLength(1))
  expect(result.current).toMatchObject({
    signInPage: address,
    instructions: en.claude.signInInstructions.replace('{host}', 'My computer'),
    truncatedNote: null,
    closeLabel: en.claude.cancelSignIn,
  })

  await act(async () => {
    reads[0]?.answer({ body: frame('running', 'later output', 70_000) })
  })
  expect(result.current).toMatchObject({
    signInPage: address,
    truncatedNote: en.claude.terminalTruncated,
  })

  await waitFor(() => expect(reads).toHaveLength(2))
  await act(async () => {
    reads[1]?.answer({ body: frame('checking', '', 70_012) })
  })
  expect(result.current).toMatchObject({
    signInPage: null,
    truncatedNote: en.claude.terminalTruncated,
    closeLabel: en.claude.cancelSignIn,
  })

  await waitFor(() => expect(reads).toHaveLength(3))
  await act(async () => {
    reads[2]?.answer({ body: frame('signed_in', '', 70_012) })
  })
  expect(result.current).toMatchObject({
    signInPage: null,
    instructions: null,
    truncatedNote: null,
    closeLabel: en.claude.backToAccounts,
  })
})

it('signs in to Antigravity through its own routes, with Google’s address and its own words', async () => {
  const google =
    'https://accounts.google.com/o/oauth2/auth?access_type=offline&state=q_An'
  const event = { body: frame('running', `${address}\r\n  ${google}\r\n`) }
  const fake = fakeApi(call =>
    call.method === 'POST' ? event : new Promise<Reply>(() => {})
  )
  const { terminal } = fakeTerminal()
  const { result } = renderHook(
    () =>
      useClaudeSignIn(createPwCodeApi(fake.client).antigravityAccounts, {
        cli: 'antigravity',
        machine,
        machineName: 'My computer',
        sessionId,
        account: 'work',
        terminal,
      }),
    { wrapper }
  )
  await waitFor(() => expect(result.current.signInPage).toBe(google))
  expect(result.current.instructions).toBe(
    en.antigravity.signInInstructions.replace('{host}', 'My computer')
  )
  expect(fake.calls.length).toBeGreaterThan(0)
  expect(fake.calls.every(c => c.path.includes('/antigravity/logins'))).toBe(
    true
  )
})

it('opens only web links from the sign-in’s output', () => {
  expect(canOpenSignInLink(address)).toBe(true)
  expect(canOpenSignInLink('HTTP://example.test/')).toBe(true)
  for (const uri of [
    'javascript:alert(1)',
    'file:///etc/passwd',
    'data:text/html,hi',
    ' https://claude.com/',
    'claude.com/oauth',
  ]) {
    expect(canOpenSignInLink(uri)).toBe(false)
  }
})

it('sends input as UTF-8 in batches of at most 4 KiB, and refuses what overfills the queue', async () => {
  const { result, calls, reads } = renderSignIn()
  await waitFor(() => expect(reads).toHaveLength(1))
  const text = '猫🙂'.repeat(700)
  act(() => {
    expect(result.current.input(text)).toBe(true)
  })
  await waitFor(() => expect(calls.filter(isInput)).toHaveLength(2))
  const sent = calls
    .filter(isInput)
    .map(c => Buffer.from((c.body as { data: string }).data, 'base64'))
  expect(sent.every(chunk => chunk.length <= 4096)).toBe(true)
  expect(Buffer.concat(sent).toString('utf8')).toBe(text)

  act(() => {
    expect(result.current.input('x'.repeat(16_385))).toBe(false)
  })
  expect(result.current.inputTooLong).toBe(true)
  act(() => {
    expect(result.current.input('code\r')).toBe(true)
  })
  expect(result.current.inputTooLong).toBe(false)
  await waitFor(() => expect(calls.filter(isInput)).toHaveLength(3))
  expect(calls.filter(isInput)[2]?.body).toEqual({
    data: Buffer.from('code\r').toString('base64'),
  })
})

it('stops taking input when a write fails, and reconnects from the last output read', async () => {
  const { result, reads, replies, screen } = renderSignIn()
  await waitFor(() => expect(reads).toHaveLength(1))
  replies.input = () => ({ status: 503, body: { code: 'network' } })
  act(() => {
    result.current.input('code\r')
  })
  await waitFor(() => expect(result.current.error).toEqual({ code: 'network' }))
  expect(screen.inputEnabled).toBe(false)
  expect(result.current).toMatchObject({
    acceptsInput: false,
    canReconnect: true,
    canRetry: false,
  })
  act(() => {
    expect(result.current.input('again\r')).toBe(false)
  })

  act(() => result.current.reconnect())
  await waitFor(() => expect(reads).toHaveLength(2))
  expect(result.current.error).toBeNull()
  expect(reads[1]?.call.query).toMatchObject({
    after: String(frame().next),
    wait: 'false',
  })
  await act(async () => {
    reads[1]?.answer({ body: frame('running', ' next', frame().next) })
  })
  expect(result.current.acceptsInput).toBe(true)
  expect(screen.inputEnabled).toBe(true)
  expect(screen.written).toBe(`${prompt} next`)
})

it('reports a completed sign-in once, and leaves it in place on unmount', async () => {
  const { result, reads, calls, onSignedIn, unmount } = renderSignIn()
  await waitFor(() => expect(reads).toHaveLength(1))
  await act(async () => {
    reads[0]?.answer({ body: frame('signed_in', 'Success', frame().next) })
  })
  expect(onSignedIn).toHaveBeenCalledTimes(1)
  expect(result.current).toMatchObject({
    signedIn: true,
    finished: true,
    acceptsInput: false,
    canRetry: false,
    canReconnect: false,
    status: 'Signed in as work@example.test.',
  })
  unmount()
  await act(async () => {})
  expect(calls.filter(isCancel)).toHaveLength(0)
})

it('offers using the account only once it is signed in', async () => {
  const onUse = vi.fn()
  const { result, reads } = renderSignIn(undefined, onUse)
  await waitFor(() => expect(reads).toHaveLength(1))
  expect(result.current.use).toBeUndefined()
  await act(async () => {
    reads[0]?.answer({ body: frame('signed_in', 'Success', frame().next) })
  })
  expect(result.current.use).toBe(onUse)
})

it('offers no use of an account whose sign-in failed, or that can’t be used', async () => {
  const failed = renderSignIn(undefined, vi.fn())
  await waitFor(() => expect(failed.reads).toHaveLength(1))
  await act(async () => {
    failed.reads[0]?.answer({ body: frame('failed', '', frame().next) })
  })
  expect(failed.result.current.use).toBeUndefined()

  const fixed = renderSignIn()
  await waitFor(() => expect(fixed.reads).toHaveLength(1))
  await act(async () => {
    fixed.reads[0]?.answer({
      body: frame('signed_in', 'Success', frame().next),
    })
  })
  expect(fixed.result.current).toMatchObject({
    signedIn: true,
    use: undefined,
  })
})

it('clears the screen and says so when earlier output was dropped', async () => {
  const { result, reads, screen } = renderSignIn()
  await waitFor(() => expect(reads).toHaveLength(1))
  await act(async () => {
    reads[0]?.answer({ body: frame('running', 'later output', 70_000) })
  })
  expect(screen.resets).toBe(1)
  expect(screen.written).toBe('later output')
  expect(result.current.truncated).toBe(true)
  expect(result.current.output).toBe('later output')
})

it('offers a retry after a failed sign-in, which starts a new one', async () => {
  const { result, reads, calls } = renderSignIn()
  await waitFor(() => expect(reads).toHaveLength(1))
  await act(async () => {
    reads[0]?.answer({ body: frame('failed', '', frame().next) })
  })
  expect(result.current).toMatchObject({
    finished: true,
    signedIn: false,
    canRetry: true,
    status: en.claude.signInStatus.failed,
    closeLabel: en.claude.backToAccounts,
  })
  act(() => result.current.retry())
  expect(result.current).toMatchObject({ attempt: 1, login: null })
  await waitFor(() => expect(calls.filter(isStart)).toHaveLength(2))
  await waitFor(() => expect(result.current.login?.status).toBe('running'))
  expect(calls.filter(isCancel)).toHaveLength(0)
})

it('offers a retry when the sign-in cannot start', async () => {
  const { result } = renderSignIn(() => ({
    status: 503,
    body: { code: 'service_unavailable' },
  }))
  await waitFor(() =>
    expect(result.current.error).toEqual({ code: 'service_unavailable' })
  )
  expect(result.current).toMatchObject({
    login: null,
    starting: false,
    canRetry: true,
    canReconnect: false,
  })
})

it('cancels a sign-in left running, before a new one for that account starts', async () => {
  const start = Promise.withResolvers<Reply>()
  const first = renderSignIn(() => start.promise)
  await waitFor(() => expect(first.calls.filter(isStart)).toHaveLength(1))
  first.unmount()
  const cancelledFirst: number[] = []
  const second = renderSignIn(() => {
    cancelledFirst.push(first.calls.filter(isCancel).length)
    return { body: frame('running', prompt, 0, 'b'.repeat(32)) }
  })
  await act(async () => {})
  expect(cancelledFirst).toEqual([])
  await act(async () => start.resolve({ body: frame() }))
  await waitFor(() => expect(second.reads).toHaveLength(1))
  expect(cancelledFirst).toEqual([1])
  expect(first.calls.filter(isCancel)[0]?.path).toBe(
    `/api/code/machines/${machine}/claude-code/logins/${'a'.repeat(32)}`
  )
})

it('sends a new terminal size only while the sign-in runs, within the bounds the machine takes', async () => {
  const start = Promise.withResolvers<Reply>()
  const { result, calls, reads, screen } = renderSignIn(() => start.promise)
  await waitFor(() => expect(calls.filter(isStart)).toHaveLength(1))
  screen.size = { columns: 120, rows: 30 }
  act(() => result.current.resized())
  await act(async () => start.resolve({ body: frame() }))
  await waitFor(() => expect(reads).toHaveLength(1))
  await waitFor(() =>
    expect(calls.filter(isInput).map(c => c.body)).toEqual([
      { columns: 120, rows: 30 },
    ])
  )
  act(() => result.current.resized())
  screen.size = { columns: 1000, rows: 0 }
  act(() => result.current.resized())
  await waitFor(() =>
    expect(calls.filter(isInput).map(c => c.body)).toEqual([
      { columns: 120, rows: 30 },
      { columns: 500, rows: 1 },
    ])
  )
})
