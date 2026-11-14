import { useCallback, useEffect, useRef, useState } from 'react'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'
import type { PwCodeImage, PwCodeImageRef } from './types'
import { IMAGE_PLACEHOLDER } from './wording'

export type PwCodeImageType = PwCodeImageRef['mime']

export const IMAGE_TYPES: readonly PwCodeImageType[] = [
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
]

// pw code's terminal pastes an image within these, scaling a larger one down to fit.
export const IMAGE_MAX_BYTES = 5 * 1024 * 1024
export const IMAGE_MAX_SIDE = 8000
/** The terminal refuses to read an image file past this, rather than decode it. */
export const IMAGE_READ_MAX_BYTES = 25 * 1024 * 1024

/** Thrown by a host's `encode` for an image it cannot fit within `IMAGE_MAX_BYTES`. */
export class PwCodeImageTooLarge extends Error {}

/** An image a reader picked, as the host holds it: its type and size are read before anything else. */
export interface PwCodeImageFile {
  readonly type: string
  readonly size: number
}

export interface PwCodeComposerImage {
  key: string
  placeholder: string
  previewUrl: string
  saved: boolean
}

/** The ref goes to the machine; the preview stays with the reader, so it never rides in a request. */
export interface PwCodeSavedImage {
  ref: PwCodeImageRef
  preview: PwCodeImage
}

export interface PwCodeTakenImages {
  saved: PwCodeSavedImage[]
  settle: (sent: boolean) => void
}

/** Numbers past every placeholder the texts name, as the terminal does. */
export function nextImageSeq(
  texts: Iterable<string | null | undefined> | undefined,
  after: number
): number {
  let seq = after
  for (const text of texts ?? []) {
    for (const match of text?.matchAll(IMAGE_PLACEHOLDER) ?? []) {
      // A typed number too big to be exact would make every later seq one the machine refuses.
      const n = Number(match[1])
      if (Number.isSafeInteger(n)) {
        seq = Math.max(seq, n)
      }
    }
  }
  return seq + 1
}

/** The send appends the placeholders of images its text left out; a message
 *  taken back gives them back as images, so they leave its text. */
export function withoutAppendedImages(
  text: string,
  images: readonly PwCodeImageRef[] | undefined
): string {
  let rest = text
  for (const { placeholder } of (images ?? []).toReversed()) {
    if (rest === placeholder) {
      rest = ''
    } else if (rest.endsWith(` ${placeholder}`)) {
      rest = rest.slice(0, -placeholder.length - 1)
    }
  }
  return rest
}

/** Images stay with the reader until there is a session to save them with. */
export function useComposerImages<F extends PwCodeImageFile>({
  api,
  machine,
  sessionId,
  messages,
  onError,
  describeError,
  encode,
  preview,
  release,
}: {
  api: Pick<PwCodeApi, 'saveImage'>
  machine?: string | undefined
  sessionId?: string | undefined
  /** The live transcript: the fetched history misses what the terminal sent since. */
  messages: readonly { content?: string | null | undefined }[] | undefined
  onError: (text: string) => void
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
  /** Base64 of the image fitted within `IMAGE_MAX_BYTES` and `IMAGE_MAX_SIDE`,
   *  in the type it was written in. Throws `PwCodeImageTooLarge` for one that
   *  will not fit. */
  encode: (
    file: F,
    type: PwCodeImageType
  ) => Promise<{ data: string; mime: PwCodeImageType }>
  /** A URL the host draws the image from until `release` frees it. */
  preview: (file: F) => string
  release?: ((url: string) => void) | undefined
}): {
  images: PwCodeComposerImage[]
  /** Whether a message is waiting on images still being saved. */
  taking: boolean
  add: (files: readonly F[]) => void
  remove: (key: string) => void
  /** Empties the composer and resolves to the saved images; settling with false puts them back. */
  take: () => Promise<PwCodeTakenImages>
  /** Puts back the images a message taken back was sent with, already saved with the session. */
  restore: (saved: readonly PwCodeSavedImage[]) => void
  /** Saves the images added before there was a session; null once one failed, which `onError` was told. */
  saveTo: (
    machine: string,
    sessionId: string
  ) => Promise<PwCodeImageRef[] | null>
} {
  const t = usePwCodeTranslations('agents')
  const [images, setImages] = useState<PwCodeComposerImage[]>([])
  const [taking, setTaking] = useState(false)
  const imagesRef = useRef(images)
  imagesRef.current = images
  const messagesRef = useRef(messages)
  messagesRef.current = messages
  const host = useRef({ api, describeError, encode, preview, release })
  host.current = { api, describeError, encode, preview, release }
  const lastSeq = useRef(0)
  const uploads = useRef(new Map<string, Promise<PwCodeSavedImage | null>>())
  const staged = useRef(
    new Map<string, { file: F; seq: number; mime: PwCodeImageType }>()
  )

  const releasePreview = useCallback((url: string) => {
    host.current.release?.(url)
  }, [])

  const upload = useCallback(
    async (
      machine: string,
      sessionId: string,
      placeholder: string,
      file: F,
      seq: number,
      mime: PwCodeImageType
    ): Promise<PwCodeSavedImage> => {
      const encoded = await host.current.encode(file, mime)
      const { data, error } = await host.current.api.saveImage(
        machine,
        sessionId,
        { seq, mime: encoded.mime, data: encoded.data }
      )
      if (error || !data) {
        throw error
      }
      return {
        ref: { placeholder, path: data.path, mime: encoded.mime },
        preview: { mime: encoded.mime, data: encoded.data },
      }
    },
    []
  )

  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      for (const image of imagesRef.current) {
        releasePreview(image.previewUrl)
      }
    }
  }, [releasePreview])

  /** True when the image was still waiting to go with a message. */
  const discard = useCallback(
    (image: PwCodeComposerImage) => {
      releasePreview(image.previewUrl)
      setImages(current => current.filter(i => i.key !== image.key))
      staged.current.delete(image.key)
      return uploads.current.delete(image.key)
    },
    [releasePreview]
  )

  const reportError = useCallback(
    (error: unknown) =>
      onError(
        error instanceof PwCodeImageTooLarge
          ? t('detail.imageTooLarge')
          : host.current.describeError(error)
      ),
    [onError, t]
  )

  const add = useCallback(
    (files: readonly F[]) => {
      for (const file of files) {
        const mime = IMAGE_TYPES.find(type => type === file.type)
        if (!mime) {
          onError(t('detail.imageUnsupported'))
          continue
        }
        if (file.size > IMAGE_READ_MAX_BYTES) {
          onError(t('detail.imageTooLarge'))
          continue
        }
        const seq = nextImageSeq(
          messagesRef.current?.map(m => m.content),
          lastSeq.current
        )
        lastSeq.current = seq
        const placeholder = `[Image #${seq}]`
        const image: PwCodeComposerImage = {
          key: placeholder,
          placeholder,
          previewUrl: host.current.preview(file),
          saved: !sessionId,
        }
        setImages(current => [...current, image])
        if (!machine || !sessionId) {
          staged.current.set(image.key, { file, seq, mime })
          continue
        }
        uploads.current.set(
          image.key,
          upload(machine, sessionId, placeholder, file, seq, mime).then(
            saved => {
              setImages(current =>
                current.map(i =>
                  i.key === image.key ? { ...i, saved: true } : i
                )
              )
              return saved
            },
            (error: unknown) => {
              if (discard(image)) {
                reportError(error)
              }
              return null
            }
          )
        )
      }
    },
    [discard, machine, onError, reportError, sessionId, t, upload]
  )

  const saveTo = useCallback(
    async (
      machine: string,
      sessionId: string
    ): Promise<PwCodeImageRef[] | null> => {
      setTaking(true)
      try {
        const results = await Promise.allSettled(
          Array.from(staged.current, ([placeholder, pending]) =>
            upload(
              machine,
              sessionId,
              placeholder,
              pending.file,
              pending.seq,
              pending.mime
            )
          )
        )
        const refs: PwCodeImageRef[] = []
        for (const result of results) {
          if (result.status === 'rejected') {
            reportError(result.reason)
            return null
          }
          refs.push(result.value.ref)
        }
        return refs
      } finally {
        setTaking(false)
      }
    },
    [reportError, upload]
  )

  const remove = useCallback(
    (key: string) => {
      const image = imagesRef.current.find(i => i.key === key)
      if (image) {
        discard(image)
      }
    },
    [discard]
  )

  const take = useCallback(async (): Promise<PwCodeTakenImages> => {
    const taken = imagesRef.current
    if (taken.length === 0) {
      return { saved: [], settle: () => {} }
    }
    setImages([])
    setTaking(true)
    const results = await Promise.all(
      taken.map(i => uploads.current.get(i.key))
    )
    setTaking(false)
    return {
      saved: results.filter(
        (image): image is PwCodeSavedImage =>
          image !== null && image !== undefined
      ),
      settle: sent => {
        if (!sent && mounted.current) {
          setImages(current => [
            ...taken
              .filter((_, index) => results[index])
              .map(image => ({ ...image, saved: true })),
            ...current,
          ])
          return
        }
        for (const image of taken) {
          releasePreview(image.previewUrl)
          uploads.current.delete(image.key)
        }
      },
    }
  }, [releasePreview])

  const restore = useCallback((saved: readonly PwCodeSavedImage[]) => {
    if (saved.length === 0) {
      return
    }
    lastSeq.current =
      nextImageSeq(
        saved.map(s => s.ref.placeholder),
        lastSeq.current
      ) - 1
    const restored = saved.map(image => {
      const { placeholder } = image.ref
      uploads.current.set(placeholder, Promise.resolve(image))
      return {
        key: placeholder,
        placeholder,
        previewUrl: `data:${image.preview.mime};base64,${image.preview.data}`,
        saved: true,
      }
    })
    setImages(current => [...restored, ...current])
  }, [])

  return { images, taking, add, remove, take, restore, saveTo }
}
