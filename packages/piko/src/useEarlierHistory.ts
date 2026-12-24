import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useState } from 'react'
import type { TranscriptState } from './transcript'
import type { PwCodeSessionHistory } from './transcriptRead'
import type { PwCodeSessionDetail } from './types'
import { typedPrompts } from './useComposer'
import { useMounted } from './useMounted'

/** Whether the reply `id` is in starts before the first message held. */
function replyCut(messages: readonly ChatMessage[], id: string): boolean {
  let at = messages.findIndex(m => m.id === id)
  if (at === -1) {
    return false
  }
  while (at > 0 && messages[at]?.continues) {
    at--
  }
  return at === 0 && !!messages[0]?.continues
}

/** Every prompt typed into a conversation, oldest first. What pages above its
 *  end hold, the end's own word on what came before it already says. */
export function useTypedPrompts(
  detail: PwCodeSessionDetail | undefined,
  transcript: TranscriptState | null
): string[] {
  const before = detail?.earlier?.prompts
  const { messages, paged } = transcript ?? {}
  return useMemo(
    () => [
      ...(before ?? []),
      ...typedPrompts((messages ?? []).slice(paged ?? 0)),
    ],
    [before, messages, paged]
  )
}

/** The history of a conversation read from its end, before what it holds: a
 *  view asks for it a page at a time as the reader scrolls up, finds or copies. */
export interface PwCodeEarlierHistory {
  /** Asks for the page above the first message held; unset once that is the
   *  conversation's first, or for a conversation read whole. */
  onReachStart: (() => void) | undefined
  /** A page asked for is on its way. */
  loadingStart: boolean
  /** Why the last page asked for could not be read, until it is asked for again. */
  failed: unknown
  retry: () => void
  /** The prompt the turn the first message held is in answers, when that
   *  prompt is not held. */
  earlierPrompt: string | undefined
  /** Reads back to the start of the reply the message is in and resolves to
   *  the messages then held. */
  loadReplyStart: ((messageId: string) => Promise<ChatMessage[]>) | undefined
  /** Reads back to the newest message before those held that matches the
   *  query, resolving to whether earlier ones may match still. */
  findEarlier:
    | ((query: string, signal: AbortSignal) => Promise<boolean>)
    | undefined
}

export function useEarlierHistory({
  history,
  transcript,
  latest,
  detail,
}: {
  history: PwCodeSessionHistory
  transcript: TranscriptState | null
  /** The transcript as it stands now, read outside render. */
  latest: () => TranscriptState | null
  detail: PwCodeSessionDetail | undefined
}): PwCodeEarlierHistory {
  const start = transcript?.start
  const paged = start !== undefined && start > 0
  const [reading, setReading] = useState(0)
  const [failed, setFailed] = useState<unknown>(null)
  // A page found what was held rewritten, and its end is read again: the page above that end
  // follows once the transcript holds it.
  const [rewritten, setRewritten] = useState(false)
  const [rereads, setRereads] = useState(0)
  const mounted = useMounted()

  useEffect(
    () =>
      history.subscribe(event => {
        if (event.type === 'reread') {
          setRereads(n => n + 1)
        }
      }),
    [history]
  )

  const read = useCallback(async () => {
    setReading(n => n + 1)
    try {
      return await history.loadPage()
    } finally {
      if (mounted.current) {
        setReading(n => n - 1)
      }
    }
  }, [history, mounted])

  // The view asks again only once its first message changes, so a page that
  // draws nothing is followed by the one above it.
  const loadEarlier = useCallback(() => {
    setFailed(null)
    setRewritten(false)
    const first = () => latest()?.messages[0]?.id
    const until = async () => {
      const was = first()
      for (;;) {
        const page = await read()
        if (!page) {
          // Short of the history's start, what was held was rewritten.
          if (
            mounted.current &&
            history.start() === undefined &&
            (latest()?.start ?? 0) > 0
          ) {
            setRewritten(true)
          }
          return
        }
        if (first() !== was) {
          return
        }
      }
    }
    until().catch(error => {
      if (mounted.current) {
        setFailed(error)
      }
    })
  }, [read, latest, mounted, history])

  useEffect(() => {
    if (!rewritten) {
      return
    }
    const reason = history.rereadFailed()
    if (reason !== undefined) {
      setRewritten(false)
      setFailed(reason)
    } else if (detail && history.holds(detail)) {
      setRewritten(false)
      loadEarlier()
    }
  }, [rewritten, rereads, detail, history, loadEarlier])

  const loadReplyStart = useCallback(
    async (id: string) => {
      for (;;) {
        const now = latest()
        const messages = now?.messages ?? []
        if (!(now?.start ?? 0) || !replyCut(messages, id)) {
          return messages
        }
        if (!(await read())) {
          return latest()?.messages ?? []
        }
      }
    },
    [latest, read]
  )

  const earlierPrompt = useMemo(() => {
    if (!detail || start === 0) {
      return undefined
    }
    const pages = history.pagesAbove(detail)
    if (pages[0]?.prompt) {
      return pages[0].prompt
    }
    // An older machine's pages don't say, and one that may hold a prompt leaves which comes before it unknown.
    const crossed = pages.some(page => page.items.some(i => i.kind === 'user'))
    return crossed ? undefined : detail.earlier?.prompt || undefined
  }, [detail, history, start])

  return {
    onReachStart: paged ? loadEarlier : undefined,
    loadingStart: reading > 0 || rewritten,
    failed,
    retry: loadEarlier,
    earlierPrompt,
    loadReplyStart: paged ? loadReplyStart : undefined,
    findEarlier: paged ? history.findEarlier : undefined,
  }
}
