import type { MessagePaste } from '@parallelworks/ui/ai/headless'
import {
  type RefObject,
  useCallback,
  useEffect,
  useSyncExternalStore,
} from 'react'
import type { TranscriptState } from './transcript'

export function canSteerText(text: string) {
  return !/^[/!]/.test(text.trimStart())
}

type Batch = { ids: ReadonlySet<string>; requested: boolean }
export type OnQueued = (id: string, delivery: Promise<unknown>) => void

export function createSendNowQueue(isUnread: (id: string) => boolean) {
  let active: Batch | null = null
  const listeners = new Set<() => void>()
  const refusals = new Set<(error: unknown) => void>()
  const update = (batch: Batch | null, next: Batch | null) => {
    if (active !== batch) {
      return false
    }
    active = next
    for (const listener of listeners) {
      listener()
    }
    return true
  }
  return {
    current: () => active,
    subscribe: (listener: () => void) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    subscribeRefusal: (report: (error: unknown) => void) => {
      refusals.add(report)
      return () => {
        refusals.delete(report)
      }
    },
    reportRefusal: (error: unknown) => {
      for (const report of refusals) {
        report(error)
      }
    },
    update,
    interrupt: () => active && update(active, null),
    unread: (batch: Batch) => active === batch && [...batch.ids].some(isUnread),
  }
}

/** Has a running turn read what this window steered into it at once, as
 *  ctrl+enter does in the terminal, after whatever is still on its way there
 *  lands. Offered while the turn runs with one of those messages unread. */
export function useSendNow({
  post,
  running,
  working,
  transcript,
  queue,
  delivering,
  stalled,
  sendTyped,
  onRefusal,
}: {
  /** Resolves to the machine's refusal, or null once it took the request. */
  post: () => Promise<unknown>
  running: boolean
  working: boolean
  transcript: TranscriptState | null
  queue: ReturnType<typeof createSendNowQueue>
  /** The message being sent, which the request must not overtake. */
  delivering: RefObject<Promise<unknown> | null>
  /** Messages going nowhere until something is done about one whose images
   *  failed, which no request can hurry. */
  stalled: ReadonlySet<string>
  sendTyped: (
    text: string,
    pastes?: MessagePaste[],
    onQueued?: OnQueued
  ) => Promise<boolean | 'withdrawn'>
  onRefusal: (refusal: unknown) => void
}) {
  const pending = useSyncExternalStore(
    queue.subscribe,
    queue.current,
    queue.current
  )
  useEffect(() => queue.subscribeRefusal(onRefusal), [queue, onRefusal])
  const begin = useCallback(() => {
    const ids = new Set(
      transcript?.steered.map(m => m.id).filter(id => !stalled.has(id))
    )
    const batch = { ids, requested: false }
    return queue.update(null, batch) ? batch : null
  }, [stalled, transcript, queue])
  useEffect(() => {
    if (
      pending?.requested &&
      transcript &&
      !transcript.steered.some(m => pending.ids.has(m.id))
    ) {
      queue.update(pending, null)
    }
  }, [pending, transcript, queue])

  const request = useCallback(
    async (batch: Batch, delivery: Promise<unknown> | null, typed = false) => {
      let current = batch
      let refusal: unknown
      try {
        const failed = await delivery
        if ((typed && failed) || !queue.unread(batch)) {
          queue.update(batch, null)
          return
        }
        current = { ...batch, requested: true }
        queue.update(batch, current)
        queue.reportRefusal(null)
        refusal = await post()
      } catch (error) {
        refusal = error
      }
      if (refusal) {
        const unread = queue.unread(current)
        if (queue.update(current, null) && unread) {
          queue.reportRefusal(refusal)
        }
      }
    },
    [queue, post]
  )
  const sendQueued = useCallback(async () => {
    const batch = begin()
    if (batch) {
      await request(batch, delivering.current)
    }
  }, [begin, delivering, request])
  const send = useCallback(
    async (
      typed: string,
      pastes?: MessagePaste[],
      options?: { now?: boolean }
    ): Promise<boolean> => {
      if (
        !options?.now ||
        !running ||
        !canSteerText(typed) ||
        stalled.size > 0
      ) {
        return (await sendTyped(typed, pastes)) !== false
      }
      const batch = begin()
      if (!batch) {
        return false
      }
      try {
        const sent = await sendTyped(typed, pastes, (id, delivery) => {
          const queued = { ids: new Set(batch.ids).add(id), requested: false }
          if (queue.update(batch, queued)) {
            void request(queued, delivery, true)
          }
        })
        return sent !== false
      } finally {
        queue.update(batch, null)
      }
    },
    [begin, queue, request, running, sendTyped, stalled]
  )
  const sendNow: PwCodeSendNow = {
    available: working && !!transcript?.steered.some(m => !stalled.has(m.id)),
    sending: pending !== null,
    pendingIds: pending?.ids,
    send: sendQueued,
  }
  return { sendNow, send }
}

export interface PwCodeSendNow {
  /** A message steered into the running turn waits for the model's next step. */
  available: boolean
  sending: boolean
  pendingIds?: ReadonlySet<string> | undefined
  send: () => Promise<void>
}
