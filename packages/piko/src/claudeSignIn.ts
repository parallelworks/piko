import { useCallback, useEffect, useRef, useState } from 'react'
import { base64ToBytes, bytesToBase64 } from './base64'
import {
  type ClaudeLogin,
  type ClaudeLoginEvent,
  type ClaudeLoginInput,
  type claudeApi,
  claudeLoginFinished,
} from './claudeApi'
import type { PwCodeAccountCli } from './claudeAccounts'
import { usePwCodeTranslations } from './messages'

/** The sign-in calls of `createPwCodeApi`, or of its `antigravityAccounts`. */
export type ClaudeSignInCalls = Pick<
  ReturnType<typeof claudeApi>,
  | 'startClaudeLogin'
  | 'followClaudeLogin'
  | 'writeClaudeLogin'
  | 'cancelClaudeLogin'
>

export interface ClaudeTerminalSize {
  columns: number
  rows: number
}

/** The host's terminal that Claude Code's sign-in prompt runs in. */
export interface ClaudeSignInTerminal {
  /** Its size in cells, read as the sign-in starts and on `resized`. */
  size: () => ClaudeTerminalSize
  /** Output as Claude Code printed it, escape sequences included. */
  write?: (bytes: Uint8Array) => void
  /** Clears the screen: the output before this is gone. */
  reset?: () => void
  /** Whether what is typed into it reaches Claude Code. */
  setInputEnabled?: (enabled: boolean) => void
  /** Called once the sign-in has started and waits for input. */
  focus?: () => void
}

export interface ClaudeSignInState {
  /** Bumped by `retry`, which starts a new sign-in; give each attempt a fresh terminal. */
  attempt: number
  login: ClaudeLogin | null
  /** Why starting, following or writing failed. */
  error: unknown
  /** Earlier output was dropped, so the screen was cleared. */
  truncated: boolean
  /** The last input was refused for not fitting the queue. */
  inputTooLong: boolean
  /** The sign-in page's address, as Claude Code last printed it. */
  link: string | null
  /** The address to offer opening the sign-in page at: `link`, while the
   *  sign-in runs. */
  signInPage: string | null
  /** What to do, until the sign-in completes. */
  instructions: string | null
  /** That earlier output was dropped, until the sign-in completes. */
  truncatedNote: string | null
  /** Leaving the view: back once the sign-in finished, cancelling it before. */
  closeLabel: string
  /** The last 8192 characters of output since the screen was last cleared. */
  output: string
  acceptsInput: boolean
  starting: boolean
  signedIn: boolean
  finished: boolean
  /** `onUse`, offered only once the account is signed in. */
  use: (() => void) | undefined
  /** Following broke while the sign-in still runs. */
  canReconnect: boolean
  /** The sign-in never started or ended without signing in. */
  canRetry: boolean
  /** Where the sign-in stands, in words. */
  status: string | null
  /** Queues text, such as a pasted code (Enter is `\r`); false when refused. */
  input: (data: string) => boolean
  /** Sends the terminal's new size, if it changed while the sign-in runs. */
  resized: () => void
  /** Follows the sign-in again from the last output read. */
  reconnect: () => void
  retry: () => void
}

interface Running {
  input: (data: string) => boolean
  resized: () => void
  reconnect: () => void
}

// A restart must not reuse a login that the previous one is still cancelling.
const pendingStops = new Map<string, Promise<void>>()

// Output can end partway through the address, so a match must be followed by a non-URL character.
const signInUrls: Record<PwCodeAccountCli, RegExp> = {
  claude:
    /https:\/\/claude\.(?:ai|com)\/[\w\-.~:/?#[\]@!$&'()*+,;=%]+(?=[^\w\-.~:/?#[\]@!$&'()*+,;=%])/g,
  antigravity:
    /https:\/\/accounts\.google\.com\/[\w\-.~:/?#[\]@!$&'()*+,;=%]+(?=[^\w\-.~:/?#[\]@!$&'()*+,;=%])/g,
}

const keptOutput = 8192
const maxQueuedInput = 16_384
const inputChunk = 4096
const inputBatchMs = 30

/** Whether a link in the sign-in's output may be opened: web addresses only,
 *  never a script or a local file. */
export function canOpenSignInLink(uri: string): boolean {
  return /^https?:\/\//i.test(uri)
}

/** Runs the sign-in of `cli`, Claude Code by default, for `account` on a
 *  machine: starts it at the terminal's size, follows its output into the terminal, sends what is typed,
 *  and cancels it when the host leaves before it finishes. */
export function useClaudeSignIn(
  calls: ClaudeSignInCalls,
  {
    cli = 'claude',
    machine,
    machineName,
    sessionId,
    account,
    terminal,
    onSignedIn,
    onUse,
  }: {
    cli?: PwCodeAccountCli | undefined
    machine: string
    machineName: string
    sessionId: string | undefined
    account: string
    terminal: ClaudeSignInTerminal
    onSignedIn?: (() => void) | undefined
    /** Makes the account the one in use, such as `useClaudeAccountPanel`'s
     *  `selectSignedIn`; unset where it can't be. */
    onUse?: (() => void) | undefined
  }
): ClaudeSignInState {
  const t = usePwCodeTranslations('agents')
  const [attempt, setAttempt] = useState(0)
  const [login, setLogin] = useState<ClaudeLogin | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [truncated, setTruncated] = useState(false)
  const [inputTooLong, setInputTooLong] = useState(false)
  const [link, setLink] = useState<string | null>(null)
  const [output, setOutput] = useState('')
  const [acceptsInput, setAcceptsInput] = useState(false)
  const running = useRef<Running | null>(null)
  const latest = useRef({ calls, terminal, onSignedIn })
  latest.current = { calls, terminal, onSignedIn }

  // biome-ignore lint/correctness/useExhaustiveDependencies: a retry is a new attempt, which starts a new sign-in
  useEffect(() => {
    const { calls } = latest.current
    const screen = () => latest.current.terminal
    let disposed = false
    let current: ClaudeLogin | null = null
    let cursor = 0
    let pending = new Uint8Array(0)
    let queuedBytes = 0
    let writeEpoch = 0
    let writeFailed = false
    let inputEnabled = false
    let flushTimer: ReturnType<typeof setTimeout> | undefined
    let writes = Promise.resolve()
    let reading: AbortController | undefined
    let tail = ''
    let sentSize = ''
    const decoder = new TextDecoder()
    setLogin(null)
    setError(null)
    setTruncated(false)
    setInputTooLong(false)
    setLink(null)
    setOutput('')
    setAcceptsInput(false)

    const allowInput = (enabled: boolean) => {
      inputEnabled = enabled
      screen().setInputEnabled?.(enabled)
      setAcceptsInput(enabled)
    }
    const findLink = (bytes: Uint8Array) => {
      tail = (tail + decoder.decode(bytes, { stream: true })).slice(-keptOutput)
      const found = tail.match(signInUrls[cli])?.at(-1)
      if (found) {
        setLink(found)
      }
    }
    const receive = (event: ClaudeLoginEvent) => {
      if (disposed) {
        return
      }
      if (event.offset > cursor || cursor > event.next) {
        screen().reset?.()
        tail = ''
        setTruncated(true)
      }
      current = event.login
      allowInput(!writeFailed && current.status === 'running')
      setLogin(current)
      if (event.data) {
        const bytes = base64ToBytes(event.data)
        screen().write?.(bytes)
        findLink(bytes)
      }
      setOutput(tail)
      cursor = event.next
      if (current.status === 'signed_in') {
        latest.current.onSignedIn?.()
      }
    }

    const read = async () => {
      if (!current || disposed) {
        return
      }
      reading?.abort()
      const controller = new AbortController()
      reading = controller
      writeFailed = false
      setError(null)
      try {
        await calls.followClaudeLogin(
          machine,
          current,
          cursor,
          controller.signal,
          receive
        )
      } catch (cause) {
        if (controller.signal.aborted) {
          return
        }
        allowInput(false)
        setError(cause)
      }
    }
    const send = (input: ClaudeLoginInput, bytes = 0) => {
      const id = current?.id
      if (!id || disposed) {
        return
      }
      const epoch = writeEpoch
      writes = writes
        .then(async () => {
          if (
            !disposed &&
            !writeFailed &&
            epoch === writeEpoch &&
            current?.status === 'running'
          ) {
            await calls.writeClaudeLogin(machine, id, input)
          } else if (input.columns) {
            sentSize = ''
          }
        })
        .catch(cause => {
          if (input.columns) {
            sentSize = ''
          }
          if (!disposed) {
            writeEpoch++
            writeFailed = true
            allowInput(false)
            setError(cause)
          }
        })
        .finally(() => {
          queuedBytes -= bytes
        })
    }
    const flush = () => {
      flushTimer = undefined
      const bytes = pending
      pending = new Uint8Array(0)
      for (let offset = 0; offset < bytes.length; offset += inputChunk) {
        const chunk = bytes.subarray(offset, offset + inputChunk)
        send({ data: bytesToBase64(chunk) }, chunk.length)
      }
    }
    const input = (data: string) => {
      if (
        !inputEnabled ||
        current?.status !== 'running' ||
        disposed ||
        writeFailed
      ) {
        return false
      }
      const bytes = new TextEncoder().encode(data)
      if (queuedBytes + bytes.length > maxQueuedInput) {
        setInputTooLong(true)
        return false
      }
      queuedBytes += bytes.length
      setInputTooLong(false)
      const buffer = new Uint8Array(pending.length + bytes.length)
      buffer.set(pending)
      buffer.set(bytes, pending.length)
      pending = buffer
      flushTimer ??= setTimeout(flush, inputBatchMs)
      return true
    }
    const size = () => {
      const { columns, rows } = screen().size()
      return {
        columns: Math.min(500, Math.max(1, columns)),
        rows: Math.min(200, Math.max(1, rows)),
      }
    }
    const resized = () => {
      const next = size()
      const key = `${next.columns}x${next.rows}`
      if (current?.status === 'running' && key !== sentSize) {
        sentSize = key
        send(next)
      }
    }
    running.current = {
      input,
      resized,
      reconnect: () => {
        void read()
        resized()
      },
    }

    const key = JSON.stringify([cli, machine, sessionId, account])
    const previousStop = pendingStops.get(key)
    const started = Promise.resolve().then(async () => {
      await previousStop
      if (disposed) {
        return
      }
      const { columns, rows } = size()
      sentSize = `${columns}x${rows}`
      return calls.startClaudeLogin(machine, account, sessionId, columns, rows)
    })
    void started
      .then(async event => {
        if (!event || disposed) {
          return
        }
        receive(event)
        resized()
        screen().focus?.()
        await read()
      })
      .catch(cause => {
        if (!disposed) {
          setError(cause)
        }
      })

    return () => {
      disposed = true
      reading?.abort()
      if (flushTimer) {
        clearTimeout(flushTimer)
      }
      running.current = null
      const stopped = started
        .then(async event => {
          const login = current ?? event?.login
          if (login && !claudeLoginFinished(login.status)) {
            await calls.cancelClaudeLogin(machine, login.id)
          }
        })
        .catch(() => {})
      pendingStops.set(key, stopped)
      void stopped.then(() => {
        if (pendingStops.get(key) === stopped) {
          pendingStops.delete(key)
        }
      })
    }
  }, [cli, machine, account, sessionId, attempt])

  const input = useCallback(
    (data: string) => running.current?.input(data) ?? false,
    []
  )
  const resized = useCallback(() => running.current?.resized(), [])
  const reconnect = useCallback(() => running.current?.reconnect(), [])
  const retry = useCallback(() => setAttempt(value => value + 1), [])

  const finished = login ? claudeLoginFinished(login.status) : false
  const signedIn = login?.status === 'signed_in'
  return {
    attempt,
    login,
    error,
    truncated,
    inputTooLong,
    link,
    signInPage: login?.status === 'running' ? link : null,
    instructions: signedIn
      ? null
      : t(`${cli}.signInInstructions`, { host: machineName }),
    truncatedNote:
      truncated && !signedIn ? t('claude.terminalTruncated') : null,
    closeLabel: finished
      ? t('claude.backToAccounts')
      : t('claude.cancelSignIn'),
    output,
    acceptsInput,
    starting: !login && !error,
    signedIn,
    finished,
    use: signedIn ? onUse : undefined,
    canReconnect: Boolean(error) && !!login && !finished,
    canRetry: (Boolean(error) && !login) || (finished && !signedIn),
    status: login
      ? t(`claude.signInStatus.${login.status}`, {
          email: login.email ?? account,
        })
      : null,
    input,
    resized,
    reconnect,
    retry,
  }
}
