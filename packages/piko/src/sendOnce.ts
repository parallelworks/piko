import type { PwCodeResult } from './apiClient'
import { steerMayHaveLanded } from './command'
import { isUnreachableError } from './machine'
import { newRequestId } from './requestId'

/** How long a send that gets no answer is sent again, and the waits between. */
const RESEND_FOR_MS = 60_000
const FIRST_WAIT_MS = 1000
const LONGEST_WAIT_MS = 8000
/** A machine that fails a send itself reads as one that gave no answer, but at
 *  once: this many in a row, each this quick, are taken as its answer. */
const QUICK_FAILURES = 3
const QUICK_MS = 5000

/** What decides, besides the answers, whether an unanswered send goes again. */
export interface Resending {
  /** The name it goes by, so one sent again later is known to be the same. */
  sendId: string
  /** Ends the repeats, as stopping the turn does. */
  signal: AbortSignal
  /** Whether the send turned up in the session, so it must not go again: a
   *  machine whose pw restarted forgot the names of what it took. Undefined
   *  while that can't be told, which holds the repeat back. */
  arrived: () => Promise<boolean | undefined>
}

type Attempt<Data> =
  { result: PwCodeResult<Data>; tookMs: number } | { thrown: unknown }

async function attempt<Data>(
  post: () => Promise<PwCodeResult<Data>>
): Promise<Attempt<Data>> {
  const from = Date.now()
  try {
    const result = await post()
    return { result, tookMs: Date.now() - from }
  } catch (thrown) {
    return { thrown }
  }
}

function mayHaveLanded(made: Attempt<unknown>): boolean {
  return (
    'thrown' in made ||
    (!!made.result.error && steerMayHaveLanded(made.result.error))
  )
}

function failedQuickly(made: Attempt<unknown>): boolean {
  return (
    'result' in made &&
    made.result.error?.code === 'upstream_no_answer' &&
    made.tookMs < QUICK_MS
  )
}

function outcome<Data>(made: Attempt<Data>): PwCodeResult<Data> {
  if ('thrown' in made) {
    throw made.thrown
  }
  return made.result
}

/** A refusal that can pass by itself, such as while the machine reconnects or a session moves between its daemons. */
function mayPass({ error, response }: PwCodeResult<unknown>): boolean {
  return (
    isUnreachableError(error) ||
    error?.code === 'agents_live_elsewhere' ||
    response.status === 408 ||
    response.status === 429 ||
    response.status >= 500
  )
}

function pause(ms: number, signal: AbortSignal | undefined): Promise<void> {
  return new Promise(resolve => {
    const done = () => {
      clearTimeout(timer)
      signal?.removeEventListener('abort', done)
      resolve()
    }
    const timer = setTimeout(done, ms)
    signal?.addEventListener('abort', done)
    if (signal?.aborted) {
      done()
    }
  })
}

/** Sends a message or direction, again while no answer comes when it is
 *  `named`: the machine then answers a repeat as it did the first, so neither
 *  a slow answer nor a lost one leaves the reader to send it twice. A machine
 *  that takes no names would take each repeat as new, so it is sent once.
 *  Unanswered to the end, or refused only once repeated, it resolves as the
 *  last attempt that got no answer: the first may still have landed. */
export async function sendOnce<Data>(
  post: (name: { sendId?: string }) => Promise<PwCodeResult<Data>>,
  named: boolean,
  { sendId = newRequestId(), signal, arrived }: Partial<Resending> = {}
): Promise<PwCodeResult<Data>> {
  if (!named) {
    return post({})
  }
  const until = Date.now() + RESEND_FOR_MS
  let lost = await attempt(() => post({ sendId }))
  if (!mayHaveLanded(lost)) {
    const answer = outcome(lost)
    // An older daemon still running the session refuses a field it doesn't know, before it takes anything.
    return answer.error && answer.response.status === 422 ? post({}) : answer
  }
  // Checked again after each wait: a phone or a tab asleep through one wakes long after.
  const over = () => !!signal?.aborted || Date.now() > until
  let quick = failedQuickly(lost) ? 1 : 0
  for (
    let wait = FIRST_WAIT_MS;
    Date.now() + wait <= until;
    wait = Math.min(wait * 2, LONGEST_WAIT_MS)
  ) {
    await pause(wait, signal)
    if (over()) {
      break
    }
    const there = arrived ? await arrived() : false
    if (there || over()) {
      break
    }
    if (there === undefined) {
      continue
    }
    const made = await attempt(() => post({ sendId }))
    if (mayHaveLanded(made)) {
      lost = made
      quick = failedQuickly(made) ? quick + 1 : 0
      if (quick === QUICK_FAILURES) {
        break
      }
      continue
    }
    const answer = outcome(made)
    if (!answer.error) {
      return answer
    }
    if (!mayPass(answer)) {
      break
    }
  }
  return outcome(lost)
}
