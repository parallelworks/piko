import { type RefObject, useCallback, useState } from 'react'
import type { TranscriptState } from './transcript'

/** Has a running turn read what this window steered into it at once, as
 *  ctrl+enter does in the terminal, after whatever is still on its way there
 *  lands. Offered while the turn runs with one of those messages unread. */
export function useSendNow({
  post,
  working,
  transcript,
  delivering,
  onRefusal,
}: {
  /** Resolves to the machine's refusal, or null once it took the request. */
  post: () => Promise<unknown>
  working: boolean
  transcript: TranscriptState | null
  /** The message being sent, which the request must not overtake. */
  delivering: RefObject<Promise<unknown> | null>
  onRefusal: (refusal: unknown) => void
}): PwCodeSendNow {
  const [sending, setSending] = useState(false)
  const send = useCallback(async () => {
    setSending(true)
    await delivering.current
    const refusal = await post()
    setSending(false)
    if (refusal) {
      onRefusal(refusal)
    }
  }, [delivering, onRefusal, post])
  return {
    available: working && !!transcript && transcript.steered.length > 0,
    sending,
    send,
  }
}

export interface PwCodeSendNow {
  /** A message steered into the running turn waits for the model's next step. */
  available: boolean
  sending: boolean
  send: () => Promise<void>
}
