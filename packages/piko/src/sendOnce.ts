import type { PwCodeResult } from './apiClient'
import { steerMayHaveLanded } from './command'
import { isUnreachableError } from './machine'
import { newRequestId } from './requestId'

/** How long a send that gets no answer is sent again, and the waits between. */
const RESEND_FOR_MS = 60_000
const FIRST_WAIT_MS = 1000
const LONGEST_WAIT_MS = 8000

/** What decides, besides the answers, whether an unanswered send goes again. */
export interface Resending {
  /** Ends the repeats, as stopping the turn does. */
  signal: AbortSignal
  /** Whether the send turned up in the session, so it must not go again: a
   *  machine whose pw restarted forgot the names of what it took. */
  arrived: () => Promise<boolean>
}

/** `lost`: a refusal of a repeat, which leaves open whether the send before it landed. */
export type SentResult<Data> = PwCodeResult<Data> & { lost?: boolean }

type Attempt<Data> = { result: PwCodeResult<Data> } | { thrown: unknown }

async function attempt<Data>(
  post: () => Promise<PwCodeResult<Data>>
): Promise<Attempt<Data>> {
  try {
    return { result: await post() }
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
 *  that takes no names would take each repeat as new, so it is sent once. */
export async function sendOnce<Data>(
  post: (name: { sendId?: string }) => Promise<PwCodeResult<Data>>,
  named: boolean,
  { signal, arrived }: Partial<Resending> = {}
): Promise<SentResult<Data>> {
  if (!named) {
    return post({})
  }
  const sendId = newRequestId()
  const until = Date.now() + RESEND_FOR_MS
  let lost = await attempt(() => post({ sendId }))
  if (!mayHaveLanded(lost)) {
    const answer = outcome(lost)
    // An older daemon still running the session refuses a field it doesn't know, before it takes anything.
    return answer.error && answer.response.status === 422 ? post({}) : answer
  }
  // Checked again after each wait: a phone or a tab asleep through one wakes long after.
  const over = () => !!signal?.aborted || Date.now() > until
  for (
    let wait = FIRST_WAIT_MS;
    Date.now() + wait <= until;
    wait = Math.min(wait * 2, LONGEST_WAIT_MS)
  ) {
    await pause(wait, signal)
    if (over() || (await arrived?.()) || over()) {
      break
    }
    const made = await attempt(() => post({ sendId }))
    if (mayHaveLanded(made)) {
      lost = made
      continue
    }
    const answer = outcome(made)
    if (!answer.error) {
      return answer
    }
    if (!mayPass(answer)) {
      return { ...answer, lost: true }
    }
  }
  return outcome(lost)
}
