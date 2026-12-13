import type { Schemas } from '../src/apiClient'

type StreamEvent = Schemas['AgentStreamEvent']

/** A session feed a test emits on, as `usePwCodeConversation`'s `subscribe` gives it. */
export function feed() {
  const listeners = new Set<(event: StreamEvent) => void>()
  return {
    subscribe: (listener: (event: StreamEvent) => void) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
    emit: (event: StreamEvent) => {
      for (const listener of listeners) {
        listener(event)
      }
    },
    listening: () => listeners.size,
  }
}
