import { useCallback, useEffect, useRef, useState } from 'react'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'
import type { PwCodeImage, PwCodeImageRef } from './types'
import { useMounted } from './useMounted'
import type { PwCodeTakenBack } from './useTranscript'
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
  /** The type of the image `previewUrl` draws. */
  mime: string
  saved: boolean
}

/** How much of the images being saved has gone to the machine, in bytes. */
export interface PwCodeImagesSaving {
  sent: number
  total: number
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

/** The text, then each image's placeholder it does not name already, so the
 *  model is told about every image sent. */
export function withImagePlaceholders(
  text: string,
  images: readonly Pick<PwCodeImageRef, 'placeholder'>[]
): string {
  return [
    text,
    ...images
      .map(image => image.placeholder)
      .filter(placeholder => !text.includes(placeholder)),
  ]
    .filter(Boolean)
    .join(' ')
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

/** The images messages taken back were sent with, each with its preview, to put back in the composer. */
export function takenBackImages(
  taken: readonly {
    images?: readonly PwCodeImageRef[] | undefined
    previews?: readonly PwCodeImage[] | undefined
  }[]
): PwCodeSavedImage[] {
  return taken.flatMap(({ images = [], previews = [] }) =>
    images.flatMap((ref, i) => {
      const preview = previews[i]
      return preview ? [{ ref, preview }] : []
    })
  )
}

/** The part of `useComposerImages` a composer's send and take-back use. */
export interface PwCodeMessageImages {
  take: () => Promise<PwCodeTakenImages>
  restore: (saved: readonly PwCodeSavedImage[]) => void
  taking: boolean
}

/** Takes the images waiting for a message, and its text naming each. */
export async function takeMessageImages(
  text: string,
  take: PwCodeMessageImages['take'] | undefined
): Promise<{
  text: string
  images: PwCodeImageRef[]
  previews: PwCodeImage[]
  settle: (sent: boolean) => void
}> {
  const { saved, settle } = take
    ? await take()
    : { saved: [], settle: () => {} }
  const images = saved.map(i => i.ref)
  return {
    text: withImagePlaceholders(text, images),
    images,
    previews: saved.map(i => i.preview),
    settle,
  }
}

/** A composer's take-back with images: each message's text loses the
 *  placeholders its send appended, and its images go back in the composer,
 *  except those of a message still drawn where it was sent, which wait until
 *  the composer says it placed that message (`placed`), since it can let the
 *  message go for what was typed meanwhile. */
export function useTakeBackImages(
  restore: PwCodeMessageImages['restore'] | undefined
): {
  back: (
    taken: readonly PwCodeTakenBack[]
  ) => Pick<PwCodeTakenBack, 'text' | 'pastes' | 'shown'>[]
  placed: (messages: readonly object[]) => void
} {
  const held = useRef(new WeakMap<object, PwCodeSavedImage[]>())
  const back = useCallback(
    (taken: readonly PwCodeTakenBack[]) => {
      const messages = taken.map(m => {
        const message = {
          text: withoutAppendedImages(m.text, m.images),
          pastes: m.pastes,
          shown: m.shown,
        }
        if (m.shown) {
          held.current.set(message, takenBackImages([m]))
        }
        return message
      })
      restore?.(takenBackImages(taken.filter(m => !m.shown)))
      return messages
    },
    [restore]
  )
  const placed = useCallback(
    (messages: readonly object[]) =>
      restore?.(messages.flatMap(m => held.current.get(m) ?? [])),
    [restore]
  )
  return { back, placed }
}

/** Images stay with the reader until there is a session to save them with. */
export function useComposerImages<F extends PwCodeImageFile>({
  api,
  machine,
  sessionId,
  messages,
  after,
  numbering,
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
  /** The highest number the history before `messages` gives an image, for a
   *  transcript read from its end. */
  after?: number | undefined
  /** The last number given, shared by every composer on one session: each
   *  image is saved as its number, so two composers giving the same one would
   *  overwrite an image the other has yet to send. */
  numbering?: { current: number } | undefined
  onError: (text: string) => void
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
  /** Base64 of the image fitted within `IMAGE_MAX_BYTES` and `IMAGE_MAX_SIDE`,
   *  in the type it was written in, and, where the host can hand it over, the
   *  image as written, which uploads a third smaller than the base64. Throws
   *  `PwCodeImageTooLarge` for one that will not fit. */
  encode: (
    file: F,
    type: PwCodeImageType
  ) => Promise<{ data: string; mime: PwCodeImageType; file?: Blob | undefined }>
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
  /** Saves the images added before there was a session, telling `onSaving`
   *  how much has gone as it goes where the host can say; null once one
   *  failed, which `onError` was told, or once `signal` stopped them, which
   *  says nothing. */
  saveTo: (
    machine: string,
    sessionId: string,
    onSaving?: (saving: PwCodeImagesSaving) => void,
    signal?: AbortSignal
  ) => Promise<PwCodeSavedImage[] | null>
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
  const ownSeq = useRef(0)
  const lastSeq = numbering ?? ownSeq
  // Shared, so the other composers on the session number past it too.
  useEffect(() => {
    if (after !== undefined && lastSeq.current < after) {
      lastSeq.current = after
    }
  }, [after, lastSeq])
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
      mime: PwCodeImageType,
      onSent?: (sent: number, total: number) => void,
      signal?: AbortSignal
    ): Promise<PwCodeSavedImage> => {
      const encoded = await host.current.encode(file, mime)
      // Stopped while it was being written, so none of it goes up.
      signal?.throwIfAborted()
      const { data, error } = await host.current.api.saveImage(
        machine,
        sessionId,
        {
          seq,
          mime: encoded.mime,
          data: encoded.data,
          file: encoded.file,
        },
        onSent,
        signal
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

  const mounted = useMounted()
  useEffect(() => {
    return () => {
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
          mime,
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
    [discard, lastSeq, machine, onError, reportError, sessionId, t, upload]
  )

  const saveTo = useCallback(
    async (
      machine: string,
      sessionId: string,
      onSaving?: (saving: PwCodeImagesSaving) => void,
      signal?: AbortSignal
    ): Promise<PwCodeSavedImage[] | null> => {
      setTaking(true)
      const pending = Array.from(staged.current)
      // Said once every image has started, so the total never grows under the reader.
      const sending = new Map<string, { sent: number; total: number }>()
      const sent = (placeholder: string) => (bytes: number, total: number) => {
        sending.set(placeholder, { sent: bytes, total })
        if (sending.size === pending.length) {
          let saving = { sent: 0, total: 0 }
          for (const one of sending.values()) {
            saving = {
              sent: saving.sent + one.sent,
              total: saving.total + one.total,
            }
          }
          onSaving?.(saving)
        }
      }
      try {
        const results = await Promise.allSettled(
          pending.map(([placeholder, image]) =>
            upload(
              machine,
              sessionId,
              placeholder,
              image.file,
              image.seq,
              image.mime,
              onSaving && sent(placeholder),
              signal
            )
          )
        )
        const saved: PwCodeSavedImage[] = []
        for (const result of results) {
          if (result.status === 'rejected') {
            // A save the reader stopped is not a failure to tell them about.
            if (!signal?.aborted) {
              reportError(result.reason)
            }
            return null
          }
          saved.push(result.value)
        }
        return saved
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
  }, [mounted, releasePreview])

  const restore = useCallback(
    (saved: readonly PwCodeSavedImage[]) => {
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
          mime: image.preview.mime,
          saved: true,
        }
      })
      setImages(current => [...restored, ...current])
    },
    [lastSeq]
  )

  return { images, taking, add, remove, take, restore, saveTo }
}
