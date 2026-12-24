// @vitest-environment jsdom
import { act, renderHook, waitFor } from '@testing-library/react'
import agents from '../locales/en/agents.json'
import { type Call, fakeApi, heldAnswers, type Reply } from '../test/fakeApi'
import {
  describeError,
  intlWrapper,
  png,
  type TestImage,
} from '../test/sessionHost'
import { createPwCodeApi } from './createPwCodeApi'
import type { PwCodeUploadFetch, PwCodeUploadProgress } from './sessionsApi'
import {
  IMAGE_READ_MAX_BYTES,
  nextImageSeq,
  PwCodeImageTooLarge,
  type PwCodeImageType,
  type PwCodeOutgoingImages,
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

const defaultEncode = async (
  file: TestImage,
  mime: PwCodeImageType
): Promise<{
  data: string
  mime: PwCodeImageType
  width?: number
  height?: number
}> => ({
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

function heldUploads() {
  const requests: {
    report: PwCodeUploadProgress
    finish: (body: unknown, status?: number) => void
  }[] = []
  const uploadFetch: PwCodeUploadFetch = report => () =>
    new Promise<Response>(resolve => {
      requests.push({
        report,
        finish: (body, status = 200) =>
          resolve(Response.json(body, { status })),
      })
    })
  return { requests, uploadFetch }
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
    const { requests, uploadFetch } = heldUploads()
    const { hook } = render({ session: false, uploadFetch })
    const { uploads } = hook.result.current
    act(() => hook.result.current.add([png('a.png'), png('b.png')]))
    const onSaving = vi.fn()
    let saving: Promise<unknown> = Promise.resolve()
    act(() => {
      saving = hook.result.current.saveTo('m1', 's1', onSaving)
    })
    await waitFor(() => expect(requests).toHaveLength(2))
    requests[0]?.report(100, 400)
    expect(uploads.getSnapshot().get('[Image #1]')).toBe(25)
    expect(onSaving).not.toHaveBeenCalled()
    requests[1]?.report(50, 200)
    expect(onSaving).toHaveBeenLastCalledWith({ sent: 150, total: 600 })
    requests[0]?.report(400, 400)
    expect([...uploads.getSnapshot().values()]).toEqual([100, 25])
    expect(onSaving).toHaveBeenLastCalledWith({ sent: 450, total: 600 })
    await act(async () => {
      for (const request of requests) {
        request.finish(saved)
      }
      await saving
    })
    expect(uploads.getSnapshot().size).toBe(0)
    expect(await saving).toHaveLength(2)
  })

  it('reports each overlapping save but shows only the newest on the thumbnail', async () => {
    const { requests, uploadFetch } = heldUploads()
    const { hook } = render({ session: false, uploadFetch })
    const { uploads } = hook.result.current
    act(() => hook.result.current.add([png()]))
    const first = vi.fn()
    const second = vi.fn()
    let one: Promise<unknown> = Promise.resolve()
    let two: Promise<unknown> = Promise.resolve()
    act(() => {
      one = hook.result.current.saveTo('m1', 's1', first)
      two = hook.result.current.saveTo('m1', 's2', second)
    })
    await waitFor(() => expect(requests).toHaveLength(2))
    requests[1]?.report(1, 4)
    requests[0]?.report(3, 4)
    expect(first).toHaveBeenLastCalledWith({ sent: 3, total: 4 })
    expect(second).toHaveBeenLastCalledWith({ sent: 1, total: 4 })
    await act(async () => {
      requests[0]?.finish(saved)
      await one
    })
    requests[0]?.report(4, 4)
    expect(first).toHaveBeenCalledOnce()
    expect(uploads.getSnapshot().get('[Image #1]')).toBe(25)
    expect(hook.result.current.taking).toBe(true)
    await act(async () => {
      requests[1]?.finish(saved)
      await two
    })
    expect(uploads.getSnapshot().size).toBe(0)
    expect(hook.result.current.taking).toBe(false)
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
    const { uploads } = hook.result.current
    expect(uploads.getSnapshot().size).toBe(2)
    await act(async () => {
      stop.abort()
      expect(uploads.getSnapshot().size).toBe(0)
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

  it('keeps each outgoing preview and its upload through Send, restoring only saved images on failure', async () => {
    const { requests, uploadFetch } = heldUploads()
    const { hook, release } = render({ uploadFetch })
    const { uploads } = hook.result.current
    const empty = uploads.getSnapshot()
    act(() => hook.result.current.add([png(), png()]))
    const outgoing = hook.result.current.images
    expect(hook.result.current.visibleImages).toBe(outgoing)
    await waitFor(() => expect(requests).toHaveLength(2))
    const start = uploads.getSnapshot()
    expect([...start]).toEqual([
      ['[Image #8]', 0],
      ['[Image #9]', 0],
    ])
    expect(empty.size).toBe(0)
    const notify = vi.fn()
    const unsubscribe = uploads.subscribe(notify)
    requests[0]?.report(1, 4)
    const beforeSend = uploads.getSnapshot()
    requests[0]?.report(1, 4)
    requests[0]?.report(0, 0)
    expect(notify).toHaveBeenCalledTimes(1)
    unsubscribe()

    let taking!: Promise<PwCodeTakenImages>
    act(() => {
      taking = hook.result.current.take()
    })
    expect(hook.result.current.images).toEqual([])
    expect(hook.result.current.visibleImages).toEqual(outgoing)
    expect(hook.result.current.uploads).toBe(uploads)
    expect(uploads.getSnapshot()).toBe(beforeSend)
    requests[0]?.report(3, 4)
    requests[1]?.report(11, 10)
    expect([...uploads.getSnapshot().values()]).toEqual([75, 100])
    expect([...beforeSend.values()]).toEqual([25, 0])
    expect(notify).toHaveBeenCalledTimes(1)
    await act(async () =>
      requests[1]?.finish({ code: 'agents_session_busy' }, 409)
    )
    expect(hook.result.current.visibleImages).toEqual([outgoing[0]])
    expect([...uploads.getSnapshot()]).toEqual([['[Image #8]', 75]])
    expect(release).toHaveBeenCalledTimes(1)
    const taken = await act(async () => {
      requests[0]?.finish(saved)
      return taking
    })
    requests[0]?.report(1, 2)
    expect(uploads.getSnapshot().size).toBe(0)
    expect(hook.result.current.visibleImages).toEqual([])
    expect(hook.result.current.taking).toBe(false)
    act(() => taken.settle(false))
    expect(hook.result.current.visibleImages).toBe(hook.result.current.images)
    expect(hook.result.current.images).toEqual([
      { ...outgoing[0], saved: true },
    ])
    expect(uploads.getSnapshot().size).toBe(0)
  })

  it('drops progress on removal and unmount even when the upload finishes later', async () => {
    const { requests, uploadFetch } = heldUploads()
    const { hook } = render({ uploadFetch })
    const { uploads } = hook.result.current
    act(() => hook.result.current.add([png(), png()]))
    await waitFor(() => expect(requests).toHaveLength(2))
    act(() => hook.result.current.remove('[Image #8]'))
    requests[0]?.report(1, 3)
    expect([...uploads.getSnapshot().keys()]).toEqual(['[Image #9]'])
    hook.unmount()
    requests[1]?.report(1, 3)
    expect(uploads.getSnapshot().size).toBe(0)
    for (const request of requests) {
      request.finish(saved)
    }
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
    const taken = await taking
    expect(taken.saved.map(i => i.ref.path)).toEqual([saved.path])
    expect(hook.result.current.taking).toBe(false)
    act(() => taken.settle(true))
    expect(hook.result.current.visibleImages).toEqual([])
  })

  it('hands images still going up to their message, and says when their size is read', async () => {
    let encoded: (size: { width: number; height: number }) => void = () => {}
    const { hook, posts, release } = render({
      encode: (file, mime) =>
        new Promise(resolve => {
          encoded = size => resolve({ data: btoa(file.name), mime, ...size })
        }),
    })
    act(() => hook.result.current.add([png()]))
    let outgoing: PwCodeOutgoingImages | undefined
    act(() => {
      outgoing = hook.result.current.send()
    })
    expect(hook.result.current.images).toEqual([])
    expect(hook.result.current.send()).toBeUndefined()
    expect(outgoing?.images).toMatchObject([{ placeholder: '[Image #8]' }])

    const changed = vi.fn<() => void>()
    outgoing?.watch(changed)
    await act(async () => encoded({ width: 640, height: 480 }))
    expect(changed).toHaveBeenCalled()
    expect(outgoing?.images).toMatchObject([{ width: 640, height: 480 }])
    expect(await outgoing?.saved()).toMatchObject({
      saved: [{ ref: saved, preview: { width: 640, height: 480 } }],
    })
    expect(posts()).toHaveLength(1)
    expect(release).not.toHaveBeenCalled()
    outgoing?.release()
    expect(release).toHaveBeenCalledWith('preview:shot.png')
  })

  it('keeps an image that failed before its message was sent, and sends it up with it', async () => {
    const answers: Reply[] = [
      { status: 502, body: { code: 'agents_unreachable' } },
      { body: saved },
    ]
    const { hook, posts } = render({
      answer: () => answers.shift() ?? { body: saved },
    })
    act(() => hook.result.current.add([png()]))
    expect(hook.result.current.images[0]?.saved).toBe(false)
    await waitFor(() =>
      expect(hook.result.current.images).toMatchObject([{ saved: true }])
    )
    let outgoing: PwCodeOutgoingImages | undefined
    act(() => {
      outgoing = hook.result.current.send()
    })
    expect(outgoing?.images).toMatchObject([{ saved: false }])
    await act(async () => {
      expect(await outgoing?.saved()).toMatchObject({ saved: [{ ref: saved }] })
    })
    expect(posts()).toHaveLength(2)
  })

  it('keeps an image that failed with its message when it is put back, and sends it up with the next', async () => {
    const answers: Reply[] = [
      { status: 409, body: { code: 'agents_session_busy' } },
      { body: saved },
    ]
    const { hook, posts, onError } = render({
      answer: () => answers.shift() ?? { body: saved },
    })
    act(() => hook.result.current.add([png()]))
    let outgoing: PwCodeOutgoingImages | undefined
    act(() => {
      outgoing = hook.result.current.send()
    })
    await act(async () => {
      expect(await outgoing?.saved()).toHaveProperty('error')
    })
    await act(async () => outgoing && hook.result.current.putBack(outgoing))
    // Nothing is going up for it, so a host has nothing to wait on before the next send.
    expect(hook.result.current.images).toMatchObject([
      { placeholder: '[Image #8]', saved: true },
    ])
    expect(posts()).toHaveLength(1)
    expect(onError).not.toHaveBeenCalled()

    act(() => {
      outgoing = hook.result.current.send()
    })
    await act(async () => {
      expect(await outgoing?.saved()).toMatchObject({ saved: [{ ref: saved }] })
    })
    expect(posts()).toHaveLength(2)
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
    const taken = await act(async () => {
      give({ body: saved })
      return taking
    })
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
    const { hook, onError, release } = render({
      answer: () => ({ status: 409, body: { code: 'agents_session_busy' } }),
    })
    act(() => hook.result.current.add([png()]))
    // Taken while the upload is in flight, so take itself must drop what the machine refused.
    expect(await take(hook)).toEqual([])
    expect(release).toHaveBeenCalledTimes(1)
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

describe('uploading ahead of the session', () => {
  const token = '0123456789abcdef0123456789abcdef'
  const ahead = (machine: string) => `/api/code/machines/${machine}/images`
  const saving = '/api/code/machines/m1/sessions/s1/images'
  const savedPath = { path: '/cache/s1/image-1.png' }

  function renderAhead(
    answer: (call: Call) => Reply | Promise<Reply>,
    to: string | undefined = 'm1',
    uploadFetch?: PwCodeUploadFetch
  ) {
    const fake = fakeApi(answer)
    const api = createPwCodeApi(fake.client, uploadFetch ? { uploadFetch } : {})
    const onError = vi.fn<(text: string) => void>()
    const hook = renderHook(
      ({ to, waits }: { to: string | undefined; waits?: boolean }) =>
        useComposerImages<TestImage>({
          api,
          messages: [],
          uploadAheadTo: to,
          uploadAheadWaits: waits,
          onError,
          describeError,
          encode: defaultEncode,
          preview: file => `preview:${file.name}`,
        }),
      {
        wrapper: intlWrapper(),
        initialProps: { to } as { to: string | undefined; waits?: boolean },
      }
    )
    const to_ = (path: string) => fake.calls.filter(c => c.path === path)
    return { ...fake, hook, onError, to: to_ }
  }

  /** Answers a machine's upload ahead, and a session's save, as a machine that keeps them does. */
  const keeps = (call: Call): Reply =>
    call.path.endsWith('/sessions/s1/images')
      ? { body: savedPath }
      : { body: { token } }

  it('ignores stale stage progress and tracks a retry with bytes but not a token claim', async () => {
    const { requests, uploadFetch } = heldUploads()
    const claim = heldAnswers()
    const { hook } = renderAhead(claim.answer, 'm2', uploadFetch)
    const { uploads } = hook.result.current
    const percent = () => uploads.getSnapshot().get('[Image #1]')
    act(() => hook.result.current.add([png()]))
    await waitFor(() => expect(requests).toHaveLength(1))
    requests[0]?.report(1, 4)
    expect(percent()).toBe(25)
    hook.rerender({ to: 'm1' })
    await waitFor(() => expect(requests).toHaveLength(2))
    expect(percent()).toBe(0)
    requests[1]?.report(1, 2)
    requests[0]?.report(3, 4)
    await act(async () => requests[0]?.finish({ token }))
    expect(percent()).toBe(50)

    const onSaving = vi.fn()
    let saving!: Promise<unknown>
    act(() => {
      saving = hook.result.current.saveTo('m1', 's1', onSaving)
    })
    expect(onSaving).toHaveBeenCalledWith({ sent: 1, total: 2 })
    requests[1]?.finish({ token })
    await waitFor(() => expect(claim.held).toHaveLength(1))
    expect(percent()).toBeUndefined()
    claim.release({ status: 422, body: { code: 'agents_image_invalid' } })
    await waitFor(() => expect(requests).toHaveLength(3))
    requests[2]?.report(1, 5)
    requests[1]?.report(2, 2)
    expect(percent()).toBe(20)
    expect(onSaving).toHaveBeenLastCalledWith({ sent: 1, total: 5 })
    await act(async () => {
      requests[2]?.finish(savedPath)
      await saving
    })
    expect(percent()).toBeUndefined()
  })

  // The image goes up while the reader is still writing, not after they send.
  it('sends an image up to the machine as it is added, and saves it with the session by its token', async () => {
    const { hook, to } = renderAhead(keeps)
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(to(ahead('m1'))).toHaveLength(1))
    expect(to(ahead('m1'))[0]?.body).toEqual({
      mime: 'image/png',
      data: btoa('a.png'),
    })
    expect(to(saving)).toEqual([])

    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved).toEqual([
      {
        ref: {
          placeholder: '[Image #1]',
          path: '/cache/s1/image-1.png',
          mime: 'image/png',
        },
        preview: { mime: 'image/png', data: btoa('a.png') },
      },
    ])
    // Named by its token alone: the bytes went up once.
    expect(to(saving).map(c => c.body)).toEqual([
      { seq: 1, mime: 'image/png', staged: token },
    ])
    expect(to(ahead('m1'))).toHaveLength(1)
  })

  it('waits for an image still going up, then saves it by its token', async () => {
    const held = heldAnswers()
    const { hook, to } = renderAhead(call =>
      call.path === ahead('m1') ? held.answer() : keeps(call)
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(held.held).toHaveLength(1))
    let saving_: Promise<unknown> = Promise.resolve()
    act(() => {
      saving_ = hook.result.current.saveTo('m1', 's1')
    })
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 20))
    })
    expect(to(saving)).toEqual([])
    await act(async () => {
      held.release({ body: { token } })
      await saving_
    })
    expect(await saving_).toHaveLength(1)
    expect(to(saving).map(c => c.body)).toEqual([
      { seq: 1, mime: 'image/png', staged: token },
    ])
  })

  // A machine whose owner hasn't allowed starts from the platform refuses it; the send says so, as before.
  it('sends the bytes with the session when the image never got there, saying nothing of that', async () => {
    const { hook, to, onError } = renderAhead(call =>
      call.path === ahead('m1')
        ? { status: 403, body: { code: 'agents_remote_start_off' } }
        : keeps(call)
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(to(ahead('m1'))).toHaveLength(1))
    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved).toHaveLength(1)
    expect(to(saving).map(c => c.body)).toEqual([
      { seq: 1, mime: 'image/png', data: btoa('a.png') },
    ])
    expect(onError).not.toHaveBeenCalled()
  })

  // Past its hour, or pushed out by newer ones, the machine no longer has it.
  it('sends the bytes when the machine no longer has the image', async () => {
    const { hook, to, onError } = renderAhead(call =>
      call.path === saving && (call.body as { staged?: string }).staged
        ? { status: 422, body: { code: 'agents_image_invalid' } }
        : keeps(call)
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(to(ahead('m1'))).toHaveLength(1))
    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved).toHaveLength(1)
    expect(to(saving).map(c => c.body)).toEqual([
      { seq: 1, mime: 'image/png', staged: token },
      { seq: 1, mime: 'image/png', data: btoa('a.png') },
    ])
    expect(onError).not.toHaveBeenCalled()
  })

  it('sends an image up again to a machine picked after, stopping the one before', async () => {
    const { hook, to } = renderAhead(call =>
      call.path === ahead('m1')
        ? new Promise<Reply>((_, reject) =>
            call.signal.addEventListener('abort', () =>
              reject(call.signal.reason)
            )
          )
        : keeps(call)
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(to(ahead('m1'))).toHaveLength(1))
    hook.rerender({ to: 'm2' })
    await waitFor(() => expect(to(ahead('m2'))).toHaveLength(1))
    expect(to(ahead('m1'))[0]?.signal.aborted).toBe(true)

    // A machine that takes nothing ahead sends the bytes at the send.
    hook.rerender({ to: undefined })
    await waitFor(() => expect(to(ahead('m2'))[0]?.signal.aborted).toBe(true))
  })

  it('keeps what is on a machine that goes away, and sends up only the rest once it is back', async () => {
    let up = true
    const sent = (name: string) =>
      to(ahead('m1')).filter(
        call => (call.body as { data: string }).data === btoa(name)
      )
    const { hook, to } = renderAhead(call =>
      up || (call.body as { data?: string }).data === btoa('there.png')
        ? keeps(call)
        : { status: 502, body: { code: 'agents_unreachable' } }
    )
    act(() => hook.result.current.add([png('there.png')]))
    await waitFor(() => expect(sent('there.png')).toHaveLength(1))
    up = false
    act(() => hook.result.current.add([png('cut-off.png')]))
    await waitFor(() => expect(sent('cut-off.png')).toHaveLength(1))

    hook.rerender({ to: 'm1', waits: true })
    act(() => hook.result.current.add([png('added-while-away.png')]))
    expect(hook.result.current.images).toHaveLength(3)
    up = true
    hook.rerender({ to: 'm1', waits: false })
    await waitFor(() => expect(sent('cut-off.png')).toHaveLength(2))
    await waitFor(() => expect(sent('added-while-away.png')).toHaveLength(1))
    expect(to(ahead('m1'))).toHaveLength(4)

    await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(sent('there.png')).toHaveLength(1)
    expect(to(saving).map(c => c.body)).toEqual(
      [1, 2, 3].map(seq => ({ seq, mime: 'image/png', staged: token }))
    )
  })

  it('stops sending up an image taken out', async () => {
    const { hook, to } = renderAhead(
      call =>
        new Promise<Reply>((_, reject) =>
          call.signal.addEventListener('abort', () =>
            reject(call.signal.reason)
          )
        )
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(to(ahead('m1'))).toHaveLength(1))
    act(() => hook.result.current.remove('[Image #1]'))
    await waitFor(() => expect(to(ahead('m1'))[0]?.signal.aborted).toBe(true))
  })

  // A start stopped while its image goes up leaves it going up, so sending again takes it at once.
  it('leaves an image going up when the save waiting for it is stopped, for the next save to take', async () => {
    const held = heldAnswers()
    const { hook, to } = renderAhead(call =>
      call.path === ahead('m1') ? held.answer() : keeps(call)
    )
    act(() => hook.result.current.add([png('a.png')]))
    await waitFor(() => expect(held.held).toHaveLength(1))
    const stop = new AbortController()
    let first: Promise<unknown> = Promise.resolve()
    act(() => {
      first = hook.result.current.saveTo('m1', 's1', undefined, stop.signal)
    })
    await act(async () => {
      stop.abort()
      await first
    })
    expect(await first).toBeNull()
    expect(to(ahead('m1'))[0]?.signal.aborted).toBe(false)

    held.release({ body: { token } })
    const saved = await act(() => hook.result.current.saveTo('m1', 's1'))
    expect(saved).toHaveLength(1)
    expect(to(ahead('m1'))).toHaveLength(1)
    expect(to(saving).map(c => c.body)).toEqual([
      { seq: 1, mime: 'image/png', staged: token },
    ])
  })
})
