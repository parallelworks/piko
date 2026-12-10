import { fakeApi } from '../test/fakeApi'
import { createPwCodeApi } from './createPwCodeApi'

describe('saveImage', () => {
  const body = { seq: 1, mime: 'image/png' as const, data: btoa('png') }

  // A browser's fetch says nothing of a body as it goes, so the host lends one that does.
  it("saves through the host's upload fetch when asked how much has gone", async () => {
    const fake = fakeApi(() => ({
      body: { path: '/cache/s1/image-1.png' },
    }))
    const { client, calls } = fake
    const sent: [number, number][] = []
    const uploadFetch = vi.fn(
      (onSent: (sent: number, total: number) => void) =>
        async (request: Request) => {
          onSent(4, 4)
          return fake.fetch(request)
        }
    )
    const api = createPwCodeApi(client, { uploadFetch })
    const saved = await api.saveImage('m1', 's1', body, (bytes, total) =>
      sent.push([bytes, total])
    )
    expect(saved.data).toEqual({ path: '/cache/s1/image-1.png' })
    expect(sent).toEqual([[4, 4]])
    expect(calls.map(c => c.path)).toEqual([
      '/api/code/machines/m1/sessions/s1/images',
    ])

    await api.saveImage('m1', 's1', body)
    expect(uploadFetch).toHaveBeenCalledTimes(1)
    expect(calls).toHaveLength(2)
  })

  const imageFiles = '/api/code/machines/m1/sessions/s1/image-files'
  const images = '/api/code/machines/m1/sessions/s1/images'
  const png = new Blob([new Uint8Array([137, 80, 78, 71])])

  // Base64 in JSON is a third larger than the image, which is most of a start's wait.
  it('sends an image the host hands over as a file in a form, typed as it was saved', async () => {
    const { client, calls } = fakeApi(() => ({
      body: { path: '/cache/s1/image-1.png' },
    }))
    const api = createPwCodeApi(client)
    const saved = await api.saveImage('m1', 's1', { ...body, file: png })
    expect(saved.data).toEqual({ path: '/cache/s1/image-1.png' })
    expect(calls.map(c => c.path)).toEqual([imageFiles])
    const form = calls[0]?.body as FormData
    expect(form.get('seq')).toBe('1')
    const file = form.get('file') as File
    expect(file.type).toBe('image/png')
    expect(new Uint8Array(await file.arrayBuffer())).toEqual(
      new Uint8Array([137, 80, 78, 71])
    )
  })

  it('saves as JSON on a platform without the form route, and stops asking it', async () => {
    const { client, calls } = fakeApi(call =>
      call.path === imageFiles
        ? { status: 404 }
        : { body: { path: '/cache/s1/image-1.png' } }
    )
    const api = createPwCodeApi(client)
    const saved = await api.saveImage('m1', 's1', { ...body, file: png })
    expect(saved.data).toEqual({ path: '/cache/s1/image-1.png' })
    await api.saveImage('m1', 's1', { ...body, seq: 2, file: png })
    expect(calls.map(c => c.path)).toEqual([imageFiles, images, images])
    expect(calls[1]?.body).toEqual(body)
  })

  // A 404 with a code is the route's own, such as a machine it can't find.
  it.each([
    [422, 'agents_image_too_large'],
    [404, 'not_found'],
  ])(
    'hands back what the platform refused (%i %s), without saving the image again',
    async (status, code) => {
      const { client, calls } = fakeApi(() => ({
        status,
        body: { error: true, code, message: 'refused' },
      }))
      const api = createPwCodeApi(client)
      const refused = await api.saveImage('m1', 's1', { ...body, file: png })
      expect(refused.error).toMatchObject({ code })
      await api.saveImage('m1', 's1', { ...body, seq: 2, file: png })
      expect(calls.map(c => c.path)).toEqual([imageFiles, imageFiles])
    }
  )
})
