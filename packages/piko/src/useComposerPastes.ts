import {
  type ComposerPastes,
  createPasteCards,
  joinPastes,
  type MessagePaste,
  type PasteCard,
  type PasteCards,
  pasteInlineMaxBytes,
} from '@parallelworks/ui/ai/headless'
import { formatBytes } from '@parallelworks/ui/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeChatStrings } from './chatStrings'
import type { PwCodeApi } from './createPwCodeApi'
import type { PwCodeSessionState } from './types'
import { useMounted } from './useMounted'

/** Where a session's large pastes are saved, and the size past which one is.
 *  A live session's own limit stands, and a live session that reports none
 *  predates paste uploads, so its pastes stay text. Before the session is
 *  live, the context window of the model read of it sets the limit once the
 *  platform's models have loaded; until then every paste stays text. */
export function useComposerPastes(
  api: Pick<PwCodeApi, 'uploadPaste'> & {
    /** The package's, or a host's list it already holds. */
    usePlatformModels: () => {
      models: readonly Pick<Schemas['ModelEntry'], 'id' | 'context_window'>[]
    }
  },
  {
    machine,
    sessionId,
    liveState,
    detail,
    describeError,
    restore,
  }: {
    machine: string
    sessionId: string
    /** What the session reported while live, as `usePwCodeConversation` holds it; null before. */
    liveState: Pick<PwCodeSessionState, 'pasteInlineMaxBytes'> | null
    /** The session as `api.useSessionDetail` read it. */
    detail: Pick<Schemas['AgentSessionDetail'], 'model'> | undefined
    /** A failed save in the reader's language. */
    describeError: (error: unknown) => string
    /** `usePwCodeComposer`'s `restoreArchived`: the machine refuses a paste
     *  for an archived session, so it is restored first. */
    restore?: (() => Promise<unknown>) | undefined
  }
): ComposerPastes | undefined {
  const { models } = api.usePlatformModels()
  const contextWindow = models.find(m => m.id === detail?.model)?.context_window
  const listedMax =
    models.length > 0 ? pasteInlineMaxBytes(contextWindow) : undefined
  const supported = !liveState || liveState.pasteInlineMaxBytes !== undefined
  const inlineMaxBytes = liveState ? liveState.pasteInlineMaxBytes : listedMax
  const { uploadPaste } = api
  const upload = useCallback(
    async (text: string) => {
      const refusal = await restore?.()
      if (refusal) {
        return { error: describeError(refusal) }
      }
      return uploadPaste(machine, sessionId, text, describeError)
    },
    [uploadPaste, machine, sessionId, describeError, restore]
  )
  return useMemo(
    () => (supported ? { inlineMaxBytes, upload } : undefined),
    [supported, inlineMaxBytes, upload]
  )
}

/** A send's share of the composer: the message, which names each saved
 *  paste after the text, and the pastes it names. */
export interface PwCodePasteSend {
  text: string
  pastes: MessagePaste[]
  /** Puts the text back before anything typed since, and the cards with it,
   *  after a send that failed. False, putting nothing back, once the composer
   *  is another or gone, so the host can keep the text as that one's draft. */
  putBack: () => boolean
}

export interface PwCodePasteCards {
  /** The pastes waiting as cards, in the order they were pasted. */
  cards: PasteCard[]
  /** A card is still saving or failed to save, which holds the send back
   *  until it saves or is removed. */
  blocking: boolean
  /** Takes a paste: true when it became a card, so the box leaves the text
   *  out. Otherwise the box takes it, its line endings made `\n` as
   *  `normalizeNewlines` makes them. */
  paste: (text: string) => boolean
  remove: (key: string) => void
  /** Empties the box and the cards for a send; null, leaving both, while a
   *  card holds the send back. */
  send: () => PwCodePasteSend | null
}

/** A composer's paste cards, for a host that draws its own composer: a paste
 *  past the limit becomes a card that saves with the session and goes as its
 *  placeholder, and a new limit, such as another model's, moves pastes
 *  between the box and the cards. */
export function usePasteCards({
  pastes,
  input,
  setInput,
  composer,
}: {
  /** As `useComposerPastes` gives them; undefined keeps every paste text. */
  pastes: ComposerPastes | undefined
  /** What the box holds now. */
  input: string
  setInput: (value: string) => void
  /** The composer the cards belong to, such as the session's draft key:
   *  another one starts with none. */
  composer: string
}): PwCodePasteCards {
  const [cards, setCards] = useState<PasteCard[]>([])
  const latest = useRef({
    pastes,
    input,
    setInput,
    composer,
    cards,
    controller: null as PasteCards | null,
  })
  latest.current = { ...latest.current, pastes, input, setInput, composer }
  const cardsFor = (key: string) => {
    const controller: PasteCards = createPasteCards({
      pastes: () => latest.current.pastes,
      input: () => latest.current.input,
      setInput: value => {
        if (latest.current.controller === controller) {
          latest.current.input = value
          latest.current.setInput(value)
        }
      },
      onCardsChange: next => {
        if (latest.current.controller === controller) {
          latest.current.cards = next
          setCards(next)
        }
      },
    })
    return { composer: key, controller }
  }
  // A controller per composer: a save the last one started can't then show
  // here, or stand in for the same text pasted here.
  const [owned, setOwned] = useState(() => cardsFor(composer))
  if (owned.composer !== composer) {
    latest.current.cards = []
    setCards([])
    setOwned(cardsFor(composer))
  }
  const { controller } = owned
  latest.current.controller = controller

  const inlineMax = pastes?.inlineMaxBytes
  useEffect(() => {
    if (inlineMax !== undefined) {
      controller.applyInlineLimit(inlineMax)
    }
  }, [inlineMax, controller])

  const mounted = useMounted()

  const send = useCallback((): PwCodePasteSend | null => {
    const { input: sent, composer: from, cards: taken } = latest.current
    if (taken.some(c => !c.paste)) {
      return null
    }
    const saved = controller.takeCards()
    latest.current.input = ''
    latest.current.setInput('')
    return {
      text: joinPastes(sent, saved),
      pastes: saved,
      putBack: () => {
        if (!mounted.current || latest.current.composer !== from) {
          return false
        }
        const typed = latest.current.input
        const value = [sent, typed].filter(text => text.trim()).join('\n\n')
        latest.current.input = value
        latest.current.setInput(value)
        latest.current.controller?.returnCards(taken)
        return true
      },
    }
  }, [controller, mounted])

  return {
    cards,
    blocking: cards.some(c => !c.paste),
    paste: controller.handleTextPaste,
    remove: controller.removeCard,
    send,
  }
}

/** A paste card's name, and the line under it: why it failed, else that it is
 *  saving, else its lines and size. */
export function pasteCardText(
  card: PasteCard,
  words: PwCodeChatStrings['paste']
): { title: string; detail: string } {
  return {
    title: card.paste?.id ? `paste-${card.paste.id}.txt` : words.title,
    detail:
      card.error ??
      (card.paste
        ? `${words.lines(card.lines)} · ${formatBytes(card.bytes)}`
        : words.saving),
  }
}
