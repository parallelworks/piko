// @vitest-environment jsdom
import {
  type ComposerPastes,
  PASTE_CARD_MIN_BYTES,
  pasteInlineMaxBytes,
  type PasteUploadResult,
} from '@parallelworks/ui/ai/headless'
import { act, renderHook, waitFor } from '@testing-library/react'
import { type ReactNode, useState } from 'react'
import { SWRConfig } from 'swr'
import agentTranscript from '../locales/en/agentTranscript.json'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import type { Schemas } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'
import {
  pasteCardText,
  useComposerPastes,
  usePasteCards,
} from './useComposerPastes'

const listed = '/api/openai/v1/models'
const texts = '/api/code/machines/m1/sessions/s1/texts'

const model = (id: string, contextWindow?: number) => ({
  id,
  object: 'model',
  created: 0,
  owned_by: 'org',
  tool_calling_mode: 'native' as const,
  ...(contextWindow ? { context_window: contextWindow } : {}),
})

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig
      value={{
        provider: () => new Map(),
        shouldRetryOnError: false,
        dedupingInterval: 0,
      }}
    >
      {children}
    </SWRConfig>
  )
}

describe('useComposerPastes', () => {
  const describeError = (error: unknown) =>
    `refused: ${(error as { code?: string }).code}`

  function render(answer: (call: Call) => Reply | Promise<Reply>) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client)
    const hook = renderHook(
      (over: Partial<Parameters<typeof useComposerPastes>[1]>) =>
        useComposerPastes(api, {
          machine: 'm1',
          sessionId: 's1',
          liveState: null,
          detail: { model: 'zai/glm-5' },
          describeError,
          ...over,
        }),
      { wrapper, initialProps: {} }
    )
    return { ...fake, ...hook }
  }

  const models = (list: ReturnType<typeof model>[]) => (call: Call) =>
    call.path === listed
      ? { body: { object: 'list', data: list } }
      : { status: 404 }

  it("keeps pastes text until the models load, then takes the model's window", async () => {
    const answers = heldAnswers()
    const { result } = render(call =>
      call.path === listed ? answers.answer() : { status: 404 }
    )
    expect(result.current).toMatchObject({ inlineMaxBytes: undefined })
    await waitFor(() => expect(answers.held).toHaveLength(1))
    act(() =>
      answers.release({
        body: { object: 'list', data: [model('zai/glm-5', 8000)] },
      })
    )
    await waitFor(() =>
      expect(result.current?.inlineMaxBytes).toBe(pasteInlineMaxBytes(8000))
    )
  })

  it("takes the session's model from what was read of it until it is live", async () => {
    const { result, rerender } = render(
      models([model('zai/glm-5', 8000), model('org:openai/gpt-5', 400_000)])
    )
    await waitFor(() =>
      expect(result.current?.inlineMaxBytes).toBe(pasteInlineMaxBytes(8000))
    )
    rerender({ detail: { model: 'org:openai/gpt-5' } })
    expect(result.current?.inlineMaxBytes).toBe(pasteInlineMaxBytes(400_000))
    rerender({ detail: undefined })
    expect(result.current?.inlineMaxBytes).toBe(pasteInlineMaxBytes(undefined))
  })

  it('takes the default for a model the list does not name', async () => {
    const { result } = render(models([model('org:openai/gpt-5', 400_000)]))
    await waitFor(() =>
      expect(result.current?.inlineMaxBytes).toBe(
        pasteInlineMaxBytes(undefined)
      )
    )
  })

  it("follows a live session's own limit over the list's", async () => {
    const { result, rerender } = render(models([model('zai/glm-5', 8000)]))
    await waitFor(() =>
      expect(result.current?.inlineMaxBytes).toBe(pasteInlineMaxBytes(8000))
    )
    rerender({ liveState: { pasteInlineMaxBytes: 4096 } })
    expect(result.current?.inlineMaxBytes).toBe(4096)
  })

  it('keeps pastes in the message for a live session that reports no limit', async () => {
    const { result, rerender } = render(models([model('zai/glm-5', 8000)]))
    await waitFor(() => expect(result.current?.inlineMaxBytes).toBeDefined())
    rerender({ liveState: {} })
    expect(result.current).toBeUndefined()
  })

  it('hands the composer the same target while nothing it reads changes', async () => {
    const { result, rerender } = render(models([model('zai/glm-5', 8000)]))
    await waitFor(() => expect(result.current?.inlineMaxBytes).toBeDefined())
    const first = result.current
    rerender({})
    expect(result.current).toBe(first)
  })

  it('saves a paste with the session, and says why one was refused', async () => {
    const saved = { id: 3, placeholder: '[Pasted text #3 +2 lines]' }
    let reply: Reply = { status: 201, body: saved }
    const { result, calls } = render(call =>
      call.path === texts ? reply : models([])(call)
    )
    await expect(result.current?.upload('a\nb\nc')).resolves.toEqual({
      paste: saved,
    })
    expect(calls.find(c => c.path === texts)).toMatchObject({
      method: 'POST',
      body: { data: btoa('a\nb\nc') },
    })
    reply = { status: 413, body: { code: 'too_large' } }
    await expect(result.current?.upload('x')).resolves.toEqual({
      error: 'refused: too_large',
    })
    reply = { status: 404 }
    await expect(result.current?.upload('x')).resolves.toEqual({
      unsupported: true,
    })
  })

  // The machine refuses a paste for an archived session.
  it('has the session restored before a paste saves with it, and says why it could not be', async () => {
    const saved = { id: 3, placeholder: '[Pasted text #3 +2 lines]' }
    const { result, rerender, calls } = render(call =>
      call.path === texts ? { status: 201, body: saved } : models([])(call)
    )
    const restore = vi.fn(async (): Promise<unknown> => null)
    rerender({ restore })
    await expect(result.current?.upload('a\nb\nc')).resolves.toEqual({
      paste: saved,
    })
    expect(restore).toHaveBeenCalledTimes(1)

    restore.mockResolvedValue({ code: 'agents_unreachable' })
    await expect(result.current?.upload('x')).resolves.toEqual({
      error: 'refused: agents_unreachable',
    })
    expect(calls.filter(c => c.path === texts)).toHaveLength(1)
  })
})

const big = (mark: string) => `${mark}\n${'x'.repeat(PASTE_CARD_MIN_BYTES)}`

function target(
  inlineMaxBytes: number | undefined,
  upload: (text: string) => Promise<PasteUploadResult>
): ComposerPastes {
  return { inlineMaxBytes, upload }
}

const savedAs = (id: number): Schemas['AgentPasteSaved'] => ({
  id,
  placeholder: `[Pasted text #${id}]`,
  lines: 2,
  bytes: 1002,
})

/** A host's composer: its box, and the cards beside it. */
function renderComposer(
  initial: { pastes: ComposerPastes | undefined; composer?: string },
  typed = ''
) {
  return renderHook(
    ({ pastes, composer = 'draft:s1' }) => {
      const [input, setInput] = useState(typed)
      return {
        input,
        setInput,
        ...usePasteCards({ pastes, input, setInput, composer }),
      }
    },
    { initialProps: initial }
  )
}

describe('usePasteCards', () => {
  it('leaves a paste within the limit in the box, and saves a larger one as a card', async () => {
    const upload = vi.fn(async (_: string) => ({ paste: savedAs(1) }))
    const { result } = renderComposer({ pastes: target(2000, upload) })
    expect(result.current.paste('small')).toBe(false)
    expect(upload).not.toHaveBeenCalled()

    const text = `a\r\n${'x'.repeat(2500)}`
    act(() => {
      expect(result.current.paste(text)).toBe(true)
    })
    expect(result.current.cards).toMatchObject([{ lines: 2 }])
    expect(result.current.blocking).toBe(true)
    expect(upload).toHaveBeenCalledWith(`a\n${'x'.repeat(2500)}`)
    await waitFor(() =>
      expect(result.current.cards).toMatchObject([{ paste: savedAs(1) }])
    )
    expect(result.current.blocking).toBe(false)
  })

  it('keeps every paste text without a target', () => {
    const { result } = renderComposer({ pastes: undefined })
    expect(result.current.paste(big('a'))).toBe(false)
    expect(result.current.cards).toEqual([])
  })

  it('holds the send back while a card failed, until it is removed', async () => {
    const { result } = renderComposer({
      pastes: target(10, async () => ({ error: 'Too large to save' })),
    })
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() =>
      expect(result.current.cards).toMatchObject([
        { error: 'Too large to save' },
      ])
    )
    expect(result.current.blocking).toBe(true)
    act(() => result.current.remove(result.current.cards[0]?.key ?? ''))
    expect(result.current.cards).toEqual([])
    expect(result.current.blocking).toBe(false)
  })

  it('puts a paste back in the box when the session cannot save it', async () => {
    const { result } = renderComposer(
      { pastes: target(10, async () => ({ unsupported: true as const })) },
      'look at this'
    )
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() =>
      expect(result.current.input).toBe(`look at this\n\n${big('a')}`)
    )
    expect(result.current.cards).toEqual([])
  })

  it('sends the text with a placeholder for each saved paste, and empties the composer', async () => {
    const { result } = renderComposer(
      { pastes: target(10, async () => ({ paste: savedAs(4) })) },
      'review this'
    )
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() => expect(result.current.blocking).toBe(false))
    let sent: ReturnType<typeof result.current.send> | undefined
    act(() => {
      sent = result.current.send()
    })
    expect(sent).toMatchObject({
      text: 'review this\n\n[Pasted text #4]',
      pastes: [savedAs(4)],
    })
    expect(result.current.input).toBe('')
    expect(result.current.cards).toEqual([])
  })

  it('puts a failed send back before what was typed since, with its cards, saving nothing again', async () => {
    const upload = vi.fn(async (_: string) => ({ paste: savedAs(4) }))
    const { result } = renderComposer(
      { pastes: target(10, upload) },
      'review this'
    )
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() => expect(result.current.blocking).toBe(false))
    let sent: ReturnType<typeof result.current.send> | undefined
    act(() => {
      sent = result.current.send()
    })
    act(() => result.current.setInput('and this'))
    act(() => {
      expect(sent?.putBack()).toBe(true)
    })
    expect(result.current.input).toBe('review this\n\nand this')
    expect(result.current.cards).toMatchObject([{ paste: savedAs(4) }])
    act(() => {
      result.current.paste(big('a'))
    })
    expect(result.current.cards).toMatchObject([
      { paste: savedAs(4) },
      { paste: savedAs(4) },
    ])
    expect(upload).toHaveBeenCalledTimes(1)
  })

  it("drops a composer's cards for another, and puts nothing back there", async () => {
    const { result, rerender } = renderComposer({
      pastes: target(10, async () => ({ paste: savedAs(4) })),
    })
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() => expect(result.current.blocking).toBe(false))
    let sent: ReturnType<typeof result.current.send> | undefined
    act(() => {
      sent = result.current.send()
    })
    act(() => {
      result.current.paste(big('b'))
    })
    rerender({
      pastes: target(10, async () => ({ paste: savedAs(5) })),
      composer: 'draft:s2',
    })
    expect(result.current.cards).toEqual([])
    act(() => {
      expect(sent?.putBack()).toBe(false)
    })
    expect(result.current.cards).toEqual([])
    expect(result.current.input).toBe('')
  })

  it('holds a send back while a card saves, leaving the box and the card', async () => {
    const { result } = renderComposer(
      { pastes: target(10, () => new Promise<PasteUploadResult>(() => {})) },
      'review this'
    )
    act(() => {
      result.current.paste(big('a'))
    })
    let sent: ReturnType<typeof result.current.send> | undefined
    act(() => {
      sent = result.current.send()
    })
    expect(sent).toBeNull()
    expect(result.current.input).toBe('review this')
    expect(result.current.cards).toHaveLength(1)
  })

  /** A host keeping a draft for each composer, as it switches between them. */
  function renderDrafts(initial: { pastes: ComposerPastes; composer: string }) {
    return renderHook(
      ({ pastes, composer }) => {
        const [drafts, setDrafts] = useState<Record<string, string>>({})
        const input = drafts[composer] ?? ''
        const setInput = (value: string) =>
          setDrafts(d => ({ ...d, [composer]: value }))
        return {
          drafts,
          ...usePasteCards({ pastes, input, setInput, composer }),
        }
      },
      { initialProps: initial }
    )
  }

  it("keeps a composer's cards out of the next one's box when its limit is higher", async () => {
    const upload = async () => ({ paste: savedAs(4) })
    const { result, rerender } = renderDrafts({
      pastes: target(10, upload),
      composer: 'draft:s1',
    })
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() => expect(result.current.blocking).toBe(false))
    rerender({ pastes: target(100_000, upload), composer: 'draft:s2' })
    expect(result.current.cards).toEqual([])
    expect(result.current.drafts).toEqual({})
  })

  it('neither shows nor reuses a save the last composer started, once it lands', async () => {
    let land: (result: PasteUploadResult) => void = () => {}
    const first = (_: string) =>
      new Promise<PasteUploadResult>(resolve => {
        land = resolve
      })
    const second = vi.fn(async (_: string) => ({ paste: savedAs(1) }))
    const { result, rerender } = renderDrafts({
      pastes: target(10, first),
      composer: 'draft:s1',
    })
    act(() => {
      result.current.paste(big('a'))
    })
    rerender({ pastes: target(10, second), composer: 'draft:s2' })
    await act(async () => land({ paste: savedAs(4) }))
    expect(result.current.cards).toEqual([])
    act(() => {
      result.current.paste(big('a'))
    })
    await waitFor(() =>
      expect(result.current.cards).toMatchObject([{ paste: savedAs(1) }])
    )
    expect(second).toHaveBeenCalledTimes(1)
  })

  it("moves pastes between the box and the cards for another model's limit", async () => {
    let id = 0
    const upload = vi.fn(async (_: string) => {
      id += 1
      return { paste: savedAs(id) }
    })
    const { result, rerender } = renderComposer({
      pastes: target(100_000, upload),
    })
    const text = big('a')
    act(() => {
      expect(result.current.paste(text)).toBe(false)
      result.current.setInput(text)
    })
    rerender({ pastes: target(10, upload) })
    await waitFor(() =>
      expect(result.current.cards).toMatchObject([{ paste: savedAs(1) }])
    )
    expect(result.current.input).toBe('')
    rerender({ pastes: target(100_000, upload) })
    expect(result.current.cards).toEqual([])
    expect(result.current.input).toBe(text)
  })
})

describe('pasteCardText', () => {
  const words = {
    title: agentTranscript.paste.title,
    lines: (count: number) => `${count} lines`,
    saving: 'Saving',
    remove: 'Remove paste',
  }
  const card = { key: 'paste-1', text: 'a\nb', lines: 2, bytes: 2048 }

  it('says a card is saving until it is saved, and why it failed', () => {
    expect(pasteCardText(card, words)).toEqual({
      title: agentTranscript.paste.title,
      detail: 'Saving',
    })
    expect(pasteCardText({ ...card, error: 'Too large' }, words)).toEqual({
      title: agentTranscript.paste.title,
      detail: 'Too large',
    })
  })

  it('names a saved card by its file, with its lines and size', () => {
    expect(
      pasteCardText({ ...card, paste: { ...savedAs(7) } }, words)
    ).toMatchObject({ title: 'paste-7.txt', detail: '2 lines · 2 KB' })
  })
})
