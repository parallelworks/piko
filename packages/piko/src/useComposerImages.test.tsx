// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import agents from '../locales/en/agents.json'
import { fakeApi, type Reply } from '../test/fakeApi'
import {
  describeError,
  intlWrapper,
  png,
  type TestImage,
} from '../test/sessionHost'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeUploadFetch } from './sessionsApi'
import {
  IMAGE_READ_MAX_BYTES,
  nextImageSeq,
  PwCodeImageTooLarge,
  type PwCodeImageType,
  type PwCodeTakenImages,
  takenBackImages,
  useComposerImages,
  withImagePlaceholders,
  withoutAppendedImages,
} from './useComposerImages'
import type { PwCodeImageRef } from './types'

const messages = [
  { content: 'compare [Image #2] with [Image #7]' },
  { content: 'They differ.' },
]
const texts = messages.map(m => m.content)
const saved = { path: '/cache/s1/image-8.png' }

const defaultEncode = async (file: TestImage, mime: PwCodeImageType) => ({
  data: btoa(file.name),
  mime,
})

function render({
  answer = () => ({ body: saved }),
  session = true,
  encode = defaultEncode,
  uploadFetch,
}: {
  answer?: () => Reply | Promise<Reply>
  session?: boolean
  encode?: typeof defaultEncode
  uploadFetch?: PwCodeUploadFetch
} = {}) {
  const fake = fakeApi(answer)
  const api = createPwCodeApi(fake.client, uploadFetch ? { uploadFetch } : {})
  const onError = vi.fn<(text: string) => void>()
  const release = vi.fn<(url: string) => void>()
  const hook = renderHook(
    () =>
      useComposerImages<TestImage>({
        api,
        ...(session ? { machine: 'm1', sessionId: 's1' } : {}),
        messages: session ? messages : [],
        onError,
        describeError,
        encode,
        preview: file => `preview:${file.name}`,
        release,
      }),
    { wrapper: intlWrapper() }
  )
  const posts = () => fake.calls.filter(c => c.method === 'POST')
  return { hook, onError, release, posts }
}

async function take(hook: ReturnType<typeof render>['hook']) {
  let taken: PwCodeTakenImages = { saved: [], settle: () => {} }
  await act(async () => {
    taken = await hook.result.current.take()
  })
  act(() => taken.settle(true))
  return taken.saved
}

/** An answer held until `release` hands it over. */
function held() {
  let give: (reply: Reply) => void = () => {}
  const answer = () =>
    new Promise<Reply>(resolve => {
      give = resolve
    })
  return { answer, give: (reply: Reply) => give(reply) }
}

describe('nextImageSeq', () => {
  it('numbers past every placeholder the session names, and past its own', () => {
    expect(nextImageSeq(texts, 0)).toBe(8)
    expect(nextImageSeq(texts, 9)).toBe(10)
    expect(nextImageSeq(undefined, 0)).toBe(1)
  })

  it('skips a typed number too large to name a saved file', () => {
    expect(nextImageSeq(['see [Image #99999999999999999999]'], 3)).toBe(4)
  })
})

describe('withoutAppendedImages', () => {
  const images: PwCodeImageRef[] = [
    { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
    { placeholder: '[Image #2]', path: '/c/image-2.png', mime: 'image/png' },
  ]

  it('drops the placeholders the send appended', () => {
    expect(withoutAppendedImages('compare [Image #1] [Image #2]', images)).toBe(
      'compare'
    )
    expect(withoutAppendedImages('[Image #1] [Image #2]', images)).toBe('')
  })

  it('keeps one the text names before what it says', () => {
    expect(
      withoutAppendedImages('[Image #1] is newer [Image #2]', images)
    ).toBe('[Image #1] is newer')
  })
})

describe('withImagePlaceholders', () => {
  const images: PwCodeImageRef[] = [
    { placeholder: '[Image #1]', path: '/c/image-1.png', mime: 'image/png' },
    { placeholder: '[Image #2]', path: '/c/image-2.png', mime: 'image/png' },
  ]

  it('names every image the text leaves out, after it', () => {
    expect(withImagePlaceholders('[Image #2] is newer', images)).toBe(
      '[Image #2] is newer [Image #1]'
    )
    expect(withImagePlaceholders('', images)).toBe('[Image #1] [Image #2]')
    expect(withImagePlaceholders('no images', [])).toBe('no images')
  })

  it('is undone by withoutAppendedImages', () => {
    const text = 'compare these'
    expect(
      withoutAppendedImages(withImagePlaceholders(text, images), images)
    ).toBe(text)
  })
})

describe('takenBackImages', () => {
  const ref = (n: number): PwCodeImageRef => ({
    placeholder: `[Image #${n}]`,
    path: `/c/image-${n}.png`,
    mime: 'image/png',
  })
  const preview = (n: number) => ({ mime: 'image/png' as const, data: `p${n}` })

  it('pairs each image with its preview, across messages', () => {
    expect(
      takenBackImages([
        { images: [ref(1)], previews: [preview(1)] },
        {},
        { images: [ref(2), ref(3)], previews: [preview(2), preview(3)] },
      ])
    ).toEqual([
      { ref: ref(1), preview: preview(1) },
      { ref: ref(2), preview: preview(2) },
      { ref: ref(3), preview: preview(3) },
    ])
  })

  it('leaves out an image with no preview to draw it from', () => {
    expect(
      takenBackImages([{ images: [ref(1), ref(2)], previews: [preview(1)] }])
    ).toEqual([{ ref: ref(1), preview: preview(1) }])
  })
})

describe('useComposerImages numbering', () => {
  it('never gives two composers sharing a counter the same number, so neither overwrites the other’s unsent image', async () => {
    const fake = fakeApi(call => ({
      body: {
        path: `/cache/s1/image-${(call.body as { seq: number }).seq}.png`,
      },
    }))
    const api = createPwCodeApi(fake.client)
    const numbering = { current: 0 }
    const composer = (sent: { content: string }[]) =>
      renderHook(
        () =>
          useComposerImages<TestImage>({
            api,
            machine: 'm1',
            sessionId: 's1',
            messages: sent,
            numbering,
            onError: () => {},
            describeError,
            encode: defaultEncode,
            preview: file => `preview:${file.name}`,
          }),
        { wrapper: intlWrapper() }
      )
    const main = composer([{ content: 'see [Image #3]' }])
    const subagent = composer([])
    act(() => main.result.current.add([png()]))
    act(() => subagent.result.current.add([png()]))
    act(() => main.result.current.add([png()]))
    expect(main.result.current.images.map(i => i.placeholder)).toEqual([
      '[Image #4]',
      '[Image #6]',
    ])
    expect(subagent.result.current.images.map(i => i.placeholder)).toEqual([
      '[Image #5]',
    ])
    await waitFor(() =>
      expect(fake.calls.map(c => (c.body as { seq: number }).seq)).toEqual([
        4, 5, 6,
      ])
    )
  })
})

describe('useComposerImages', () => {
  it('saves an image with the session and hands it to the next message', async () => {
    const { hook, posts } = render()
    act(() => hook.result.current.add([png()]))
    expect(hook.result.current.images).toEqual([
      {
        key: '[Image #8]',
        placeholder: '[Image #8]',
        previewUrl: 'preview:shot.png',
        mime: 'image/png',
        saved: false,
      },
    ])
    await waitFor(() => expect(hook.result.current.images[0]?.saved).toBe(true))
    expect(posts()).toMatchObject([
      {
        path: '/api/code/machines/m1/sessions/s1/images',
        body: { seq: 8, mime: 'image/png', data: btoa('shot.png') },
      },
    ])

    expect(await take(hook)).toEqual([
      {
        ref: {
          placeholder: '[Image #8]',
          path: '/cache/s1/image-8.png',
          mime: 'image/png',
        },
        preview: { mime: 'image/png', data: btoa('shot.png') },
      },
    ])
    expect(hook.result.current.images).toEqual([])
  })

  it('keeps images until there is a session, and its references free of the image bytes', async () => {
    const { hook, posts } = render({
      answer: () => ({ body: { path: '/cache/s1/image-1.png' } }),
      session: false,
    })
    act(() => hook.result.current.add([png()]))
    expect(hook.result.current.images[0]?.saved).toBe(true)
    expect(posts()).toEqual([])
    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved?.map(image => image.ref)).toEqual([
      {
        placeholder: '[Image #1]',
        path: '/cache/s1/image-1.png',
        mime: 'image/png',
      },
    ])
  })

  it('says how much of the images has gone once every one has started, all together', async () => {
    const reports: ((sent: number, total: number) => void)[] = []
    const answers: (() => void)[] = []
    const uploadFetch: PwCodeUploadFetch = onSent => () => {
      reports.push(onSent)
      return new Promise<Response>(resolve => {
        answers.push(() =>
          resolve(
            new Response(JSON.stringify(saved), {
              headers: { 'Content-Type': 'application/json' },
            })
          )
        )
      })
    }
    const { hook } = render({ session: false, uploadFetch })
    act(() => hook.result.current.add([png('a.png'), png('b.png')]))
    const onSaving = vi.fn()
    let saving: Promise<unknown> = Promise.resolve()
    act(() => {
      saving = hook.result.current.saveTo('m1', 's1', onSaving)
    })
    await waitFor(() => expect(reports).toHaveLength(2))
    reports[0]?.(100, 400)
    expect(onSaving).not.toHaveBeenCalled()
    reports[1]?.(50, 200)
    expect(onSaving).toHaveBeenLastCalledWith({ sent: 150, total: 600 })
    reports[0]?.(400, 400)
    expect(onSaving).toHaveBeenLastCalledWith({ sent: 450, total: 600 })
    await act(async () => {
      for (const answer of answers) {
        answer()
      }
      await saving
    })
    expect(await saving).toHaveLength(2)
  })

  it('stops the images going up when told to, and says nothing of it', async () => {
    const aborted: AbortSignal[] = []
    const uploadFetch: PwCodeUploadFetch = () => request =>
      new Promise<Response>((_, reject) => {
        aborted.push(request.signal)
        request.signal.addEventListener('abort', () =>
          reject(request.signal.reason)
        )
      })
    const { hook, onError } = render({ session: false, uploadFetch })
    act(() => hook.result.current.add([png('a.png'), png('b.png')]))
    const stop = new AbortController()
    let saving: Promise<unknown> = Promise.resolve()
    act(() => {
      saving = hook.result.current.saveTo('m1', 's1', () => {}, stop.signal)
    })
    await waitFor(() => expect(aborted).toHaveLength(2))
    await act(async () => {
      stop.abort()
      await saving
    })
    expect(await saving).toBeNull()
    expect(aborted.every(signal => signal.aborted)).toBe(true)
    expect(onError).not.toHaveBeenCalled()
    // Still in the composer, for the next start to take.
    expect(hook.result.current.images).toHaveLength(2)
  })

  it('says why an image could not be saved with the new session', async () => {
    const { hook, onError } = render({
      answer: () => ({ status: 409, body: { code: 'agents_session_busy' } }),
      session: false,
    })
    act(() => hook.result.current.add([png()]))
    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved).toBeNull()
    expect(onError).toHaveBeenCalledWith('refused: agents_session_busy')
  })

  it('waits for an image still on its way when the message is sent', async () => {
    const { answer, give } = held()
    const { hook, posts } = render({ answer })
    act(() => hook.result.current.add([png()]))
    await waitFor(() => expect(posts()).toHaveLength(1))
    let taking: Promise<PwCodeTakenImages> = Promise.resolve({
      saved: [],
      settle: () => {},
    })
    act(() => {
      taking = hook.result.current.take()
    })
    expect(hook.result.current.taking).toBe(true)
    await act(async () => {
      give({ body: saved })
      await taking
    })
    expect((await taking).saved.map(i => i.ref.path)).toEqual([saved.path])
    expect(hook.result.current.taking).toBe(false)
  })

  it('puts images back for a message that failed, without saving them again', async () => {
    const { hook, posts, release } = render()
    act(() => hook.result.current.add([png()]))
    await waitFor(() => expect(hook.result.current.images[0]?.saved).toBe(true))
    const before = hook.result.current.images

    let taken: PwCodeTakenImages = { saved: [], settle: () => {} }
    await act(async () => {
      taken = await hook.result.current.take()
    })
    expect(hook.result.current.images).toEqual([])
    act(() => taken.settle(false))
    expect(hook.result.current.images).toEqual(before)
    expect(release).not.toHaveBeenCalled()

    expect((await take(hook)).map(i => i.ref.path)).toEqual([saved.path])
    expect(posts()).toHaveLength(1)
    expect(release).toHaveBeenCalledWith('preview:shot.png')
  })

  it('puts back an image taken mid-upload as saved', async () => {
    const { answer, give } = held()
    const { hook, posts } = render({ answer })
    act(() => hook.result.current.add([png()]))
    expect(hook.result.current.images[0]?.saved).toBe(false)
    let taking: Promise<PwCodeTakenImages> = Promise.resolve({
      saved: [],
      settle: () => {},
    })
    act(() => {
      taking = hook.result.current.take()
    })
    await waitFor(() => expect(posts()).toHaveLength(1))
    give({ body: saved })
    const taken = await taking
    act(() => taken.settle(false))
    expect(hook.result.current.images[0]?.saved).toBe(true)
  })

  it('puts back the images of a message taken back, sending them without saving them again', async () => {
    const { hook, posts } = render()
    const back = {
      ref: {
        placeholder: '[Image #9]',
        path: '/cache/s1/image-9.png',
        mime: 'image/png' as const,
      },
      preview: { mime: 'image/png', data: 'iVBORw0KGgo=' },
    }
    act(() => hook.result.current.restore([back]))
    expect(hook.result.current.images).toEqual([
      {
        key: '[Image #9]',
        placeholder: '[Image #9]',
        previewUrl: 'data:image/png;base64,iVBORw0KGgo=',
        mime: 'image/png',
        saved: true,
      },
    ])
    expect(await take(hook)).toEqual([back])
    expect(posts()).toHaveLength(0)

    act(() => hook.result.current.add([png()]))
    expect(hook.result.current.images[0]?.placeholder).toBe('[Image #10]')
  })

  it('frees the previews of images the composer left behind', async () => {
    const { hook, release } = render()
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(hook.result.current.images[0]?.saved).toBe(true))
    let taken: PwCodeTakenImages = { saved: [], settle: () => {} }
    await act(async () => {
      taken = await hook.result.current.take()
    })
    act(() => hook.result.current.add([png('b.png')]))
    hook.unmount()
    expect(release).toHaveBeenCalledWith('preview:b.png')
    taken.settle(false)
    expect(release).toHaveBeenCalledWith('preview:a.png')
  })

  it('does not put back an image that never saved', async () => {
    const { hook } = render({
      answer: () => {
        throw new Error('refused')
      },
    })
    act(() => hook.result.current.add([png()]))
    let taken: PwCodeTakenImages = { saved: [], settle: () => {} }
    await act(async () => {
      taken = await hook.result.current.take()
    })
    expect(taken.saved).toEqual([])
    act(() => taken.settle(false))
    expect(hook.result.current.images).toEqual([])
  })

  it('refuses what the machine would not take, without sending it', () => {
    const { hook, onError, posts } = render()
    act(() =>
      hook.result.current.add([
        { name: 'shot.bmp', type: 'image/bmp', size: 3 },
        { name: 'big.png', type: 'image/png', size: IMAGE_READ_MAX_BYTES + 1 },
      ])
    )
    expect(onError).toHaveBeenCalledWith(agents.detail.imageUnsupported)
    expect(onError).toHaveBeenCalledWith(agents.detail.imageTooLarge)
    expect(posts()).toEqual([])
    expect(hook.result.current.images).toEqual([])
  })

  it('drops an image the host cannot fit under the cap', async () => {
    const { hook, onError, posts, release } = render({
      encode: async () => {
        throw new PwCodeImageTooLarge()
      },
    })
    act(() => hook.result.current.add([png()]))
    await waitFor(() => {
      expect(onError).toHaveBeenCalledWith(agents.detail.imageTooLarge)
      expect(hook.result.current.images).toEqual([])
    })
    expect(posts()).toEqual([])
    expect(release).toHaveBeenCalledWith('preview:shot.png')
  })

  it('drops an image the machine refused and says why', async () => {
    const { hook, onError } = render({
      answer: () => ({ status: 409, body: { code: 'agents_session_busy' } }),
    })
    act(() => hook.result.current.add([png()]))
    // Taken while the upload is in flight, so take itself must drop what the machine refused.
    expect(await take(hook)).toEqual([])
    expect(onError).toHaveBeenCalledWith('refused: agents_session_busy')
  })

  it('keeps a removed image out of the message', async () => {
    const { hook } = render()
    act(() => hook.result.current.add([png()]))
    act(() => hook.result.current.remove('[Image #8]'))
    expect(hook.result.current.images).toEqual([])
    expect(await take(hook)).toEqual([])
  })
})
