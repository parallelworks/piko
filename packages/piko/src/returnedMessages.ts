import type { PwCodeSessionHistory } from './transcriptRead'
import type { PwCodeTakenBack } from './useTranscript'

/** Why a message came back: what the machine said to it, or why its images did not go up. */
export type PwCodeReturnReason =
  { text: string } | { error: unknown; images: number }

interface Returned {
  messages: PwCodeTakenBack[]
  /** Unset for those a stop gave back, which the reader asked for. */
  reason?: PwCodeReturnReason | undefined
}

interface View {
  take: (returned: Returned) => void
  /** A message to a subagent came back with no view of it open to take it. */
  stranded?: (() => void) | undefined
}

const MAIN = ''

/** What a session's conversations sent that came back once the view that sent
 *  it had closed, each kept until a view of the same conversation opens. */
function createReturnedMessages() {
  const kept = new Map<string, Returned[]>()
  const views = new Map<string, Set<View>>()
  return {
    /** The highest number an image sent from any of the session's views was
     *  given: a message can be on its way, or kept here, with no view showing it. */
    imageSeq: 0,
    give(subagent: string | undefined, returned: Returned) {
      const conversation = subagent ?? MAIN
      const view = [...(views.get(conversation) ?? [])].at(-1)
      if (view) {
        view.take(returned)
        return
      }
      kept.set(conversation, [...(kept.get(conversation) ?? []), returned])
      if (conversation !== MAIN) {
        for (const main of views.get(MAIN) ?? []) {
          main.stranded?.()
        }
      }
    },
    /** Hands over what is kept for the conversation, then what comes back until the returned call. */
    open(subagent: string | undefined, view: View) {
      const conversation = subagent ?? MAIN
      const open = views.get(conversation) ?? new Set()
      views.set(conversation, open.add(view))
      const waiting = kept.get(conversation) ?? []
      kept.delete(conversation)
      for (const returned of waiting) {
        view.take(returned)
      }
      if (kept.size > 0) {
        view.stranded?.()
      }
      return () => {
        open.delete(view)
      }
    },
  }
}

export type ReturnedMessages = ReturnType<typeof createReturnedMessages>

// Evicted with the session's history, as its outbox is.
const sessions = new WeakMap<PwCodeSessionHistory, ReturnedMessages>()

export function returnedMessages(
  history: PwCodeSessionHistory | undefined
): ReturnedMessages {
  const known = history && sessions.get(history)
  if (known) {
    return known
  }
  const returned = createReturnedMessages()
  if (history) {
    sessions.set(history, returned)
  }
  return returned
}
