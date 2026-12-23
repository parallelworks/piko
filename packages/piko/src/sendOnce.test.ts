import type { PwCodeResult } from './apiClient'
import { type Resending, sendOnce } from './sendOnce'

type Answer = PwCodeResult<string>

const accepted: Answer = { data: 'accepted', response: new Response() }
const refused = (code: string, status: number): Answer => ({
  error: { code, message: code, error: true },
  response: new Response(null, { status }),
})
const noAnswer = refused('upstream_no_answer', 504)
const unreachable = refused('agents_unreachable', 502)
const forbidden = refused('forbidden', 403)

/** Sends to a machine that answers each attempt in turn, and the last way from then on. */
function send(
  named: boolean,
  answers: (Answer | Error)[],
  resending?: Partial<Resending>
) {
  const left = [...answers]
  const names: (string | undefined)[] = []
  const sent = sendOnce(
    async ({ sendId }) => {
      names.push(sendId)
      const answer = left.length > 1 ? left.shift() : left[0]
      if (!answer || answer instanceof Error) {
        throw answer
      }
      return answer
    },
    named,
    resending
  )
  // Settled later than it is made, while the timers run.
  sent.catch(() => {})
  return { names, sent }
}

describe('sendOnce', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it.each([
    ['the platform got no answer', noAnswer],
    ['the connection dropped', new TypeError('Failed to fetch')],
  ])('sends again under the same name when %s', async (_case, first) => {
    const { names, sent } = send(true, [first, accepted])
    await vi.runAllTimersAsync()
    expect(await sent).toBe(accepted)
    expect(names).toHaveLength(2)
    expect(names[0]).toBeTruthy()
    expect(names[1]).toBe(names[0])
  })

  it('names each send apart, within what the machine takes', () => {
    const [one] = send(true, [accepted]).names
    const [two] = send(true, [accepted]).names
    expect(one).not.toBe(two)
    expect(one?.length).toBeLessThanOrEqual(64)
  })

  it('sends once, unnamed, to a machine that would take a repeat as new', async () => {
    const { names, sent } = send(false, [noAnswer])
    await vi.runAllTimersAsync()
    expect(await sent).toBe(noAnswer)
    expect(names).toEqual([undefined])
  })

  it.each([
    ['refused', forbidden],
    ['never reached the machine', unreachable],
  ])('does not send again what was %s', async (_case, answer) => {
    const { names, sent } = send(true, [answer])
    await vi.runAllTimersAsync()
    expect(await sent).toEqual(answer)
    expect(names).toHaveLength(1)
  })

  it('sends once more, unnamed, when an older daemon running the session refuses the name', async () => {
    const { names, sent } = send(true, [refused('invalid', 422), noAnswer])
    await vi.runAllTimersAsync()
    expect(await sent).toBe(noAnswer)
    expect(names).toEqual([expect.any(String), undefined])
  })

  it.each([
    ['the machine is out of reach', unreachable],
    ['a gateway turns it away', refused('unavailable', 503)],
    ['the reader is held to a rate', refused('too_many_requests', 429)],
    [
      'the session moves to another daemon',
      refused('agents_live_elsewhere', 409),
    ],
  ])('goes on repeating while %s', async (_case, passing) => {
    const { names, sent } = send(true, [noAnswer, passing, accepted])
    await vi.runAllTimersAsync()
    expect(await sent).toBe(accepted)
    expect(names).toHaveLength(3)
  })

  it('leaves open whether the first landed when its repeat is refused', async () => {
    const { names, sent } = send(true, [noAnswer, forbidden])
    await vi.runAllTimersAsync()
    expect(await sent).toBe(noAnswer)
    expect(names).toHaveLength(2)
  })

  it('takes no answer at once, three times over, as the machine failing it', async () => {
    const { names, sent } = send(true, [noAnswer])
    await vi.advanceTimersByTimeAsync(3000)
    expect(await sent).toBe(noAnswer)
    expect(names).toHaveLength(3)
  })

  it('holds a repeat back while the session cannot be read', async () => {
    const arrived = vi
      .fn<Resending['arrived']>()
      .mockResolvedValueOnce(undefined)
      .mockResolvedValue(false)
    const { names, sent } = send(true, [noAnswer, accepted], { arrived })
    await vi.advanceTimersByTimeAsync(1500)
    expect(arrived).toHaveBeenCalledTimes(1)
    expect(names).toHaveLength(1)
    await vi.runAllTimersAsync()
    expect(await sent).toBe(accepted)
    expect(names).toHaveLength(2)
  })

  it('does not repeat what turned up in the session', async () => {
    const arrived = vi.fn(async () => true)
    const { names, sent } = send(true, [noAnswer], { arrived })
    await vi.runAllTimersAsync()
    expect(await sent).toBe(noAnswer)
    expect(names).toHaveLength(1)
    expect(arrived).toHaveBeenCalledTimes(1)
  })

  it('ends at once when told to stop, though it waits to repeat', async () => {
    const stop = new AbortController()
    const { names, sent } = send(true, [noAnswer, unreachable], {
      signal: stop.signal,
    })
    await vi.advanceTimersByTimeAsync(4000)
    const tries = names.length
    expect(tries).toBe(3)
    stop.abort()
    expect(await sent).toBe(noAnswer)
    expect(names).toHaveLength(tries)
  })

  it('says the send may have landed when no repeat is answered in a minute', async () => {
    const { names, sent } = send(true, [noAnswer, unreachable])
    await vi.advanceTimersByTimeAsync(60_000)
    expect(await sent).toBe(noAnswer)
    const tries = names.length
    expect(tries).toBeGreaterThan(5)
    await vi.runAllTimersAsync()
    expect(names).toHaveLength(tries)

    const dropped = send(true, [new TypeError('Failed to fetch')])
    await vi.advanceTimersByTimeAsync(60_000)
    await expect(dropped.sent).rejects.toThrow('Failed to fetch')
  })

  it('sends nothing on waking from a sleep past the minute', async () => {
    const { names, sent } = send(true, [noAnswer])
    await vi.advanceTimersByTimeAsync(500)
    vi.setSystemTime(Date.now() + 3_600_000)
    await vi.runAllTimersAsync()
    expect(await sent).toBe(noAnswer)
    expect(names).toHaveLength(1)
  })
})
