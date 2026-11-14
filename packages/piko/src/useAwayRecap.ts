import { DateTime } from 'luxon'
import { useCallback, useEffect, useRef } from 'react'
import type { PwCodeApi } from './createPwCodeApi'

// pw code's own waits: a recap is asked for this long after the last turn
// ended, or this long after the reader left when that comes later.
export const recapAfterTurnMs = 2 * 60_000
export const recapAfterLeavingMs = 2000

/** Whether the reader has the session in front of them, as the host's app knows it. */
export interface PwCodePresence {
  /** Whether the reader is away: the app is out of sight or out of focus. */
  away: () => boolean
  /** Calls `leave` when the reader may have left and `back` when they may
   *  have come back, until the returned call. Each reads `away` itself. */
  watch: (on: { leave: () => void; back: () => void }) => () => void
}

function nowMs(): number {
  return DateTime.now().toMillis()
}

/** Has the session recapped while the reader is away from it, as pw code
 *  does while its terminal is out of focus, so the recap is waiting when they
 *  come back. The machine declines while its recaps are off. */
export function useAwayRecap({
  api,
  machine,
  sessionId,
  turnEndSeq,
  idle,
  drafting,
  presence,
}: {
  api: Pick<PwCodeApi, 'requestRecap'>
  machine: string
  sessionId: string
  /** Changes each time the reader's view sees a main turn end. */
  turnEndSeq: number | undefined
  /** Whether the session rests between turns and can be reached; read when the wait ends. */
  idle: boolean
  /** Whether a message is being typed: nothing is asked for over one. Read when the wait ends. */
  drafting: () => boolean
  /** Read when the session opens and whenever it is asked again. */
  presence: PwCodePresence
}): void {
  const idleRef = useRef(idle)
  idleRef.current = idle
  const draftingRef = useRef(drafting)
  draftingRef.current = drafting
  const presenceRef = useRef(presence)
  presenceRef.current = presence
  const apiRef = useRef(api)
  apiRef.current = api
  const turnEndedAt = useRef<number | null>(null)
  const counted = useRef<number | undefined>(undefined)
  const leftAt = useRef<number | null>(null)
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const request = useRef<AbortController | null>(null)

  const ask = useCallback(async () => {
    if (
      request.current ||
      !presenceRef.current.away() ||
      !idleRef.current ||
      draftingRef.current()
    ) {
      return
    }
    const controller = new AbortController()
    request.current = controller
    // The recap arrives on the event feed, and one that fails is no news to the reader.
    await apiRef.current
      .requestRecap(machine, sessionId, controller.signal)
      .catch(() => undefined)
    if (request.current === controller) {
      request.current = null
    }
  }, [machine, sessionId])

  const arm = useCallback(() => {
    clearTimeout(timer.current)
    const ended = turnEndedAt.current
    const left = leftAt.current
    if (ended === null || left === null) {
      return
    }
    const now = nowMs()
    const wait = Math.max(
      ended + recapAfterTurnMs - now,
      left + recapAfterLeavingMs - now
    )
    timer.current = setTimeout(() => void ask(), wait)
  }, [ask])

  useEffect(() => {
    const away = () => presenceRef.current.away()
    leftAt.current = away() ? nowMs() : null
    const leave = () => {
      if (leftAt.current === null && away()) {
        leftAt.current = nowMs()
        arm()
      }
    }
    // Coming back leaves a recap being written to land: it's already paid for.
    const back = () => {
      if (!away()) {
        leftAt.current = null
        clearTimeout(timer.current)
      }
    }
    const unwatch = presenceRef.current.watch({ leave, back })
    return () => {
      unwatch()
      clearTimeout(timer.current)
      // Leaving the session stops its recap, as closing the terminal does.
      request.current?.abort()
      request.current = null
    }
  }, [arm])

  useEffect(() => {
    if (turnEndSeq === undefined || turnEndSeq === counted.current) {
      return
    }
    counted.current = turnEndSeq
    turnEndedAt.current = nowMs()
    arm()
  }, [turnEndSeq, arm])
}
