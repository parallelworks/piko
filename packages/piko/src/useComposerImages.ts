import { useCallback, useEffect, useRef, useState } from 'react'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'
import type { PwCodeUploadProgress } from './sessionsApi'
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
  /** Nothing is going up for it now: it is saved, or, before there is a
   *  session or once it failed to go up, it goes with the next message. */
  saved: boolean
  /** Its size in pixels, once the host has read it, which holds its place in a message. */
  width?: number | undefined
  height?: number | undefined
}

/** Upload percentages (0–100) by image key, only while the image's bytes are going up. */
export interface PwCodeImageUploads {
  subscribe: (notify: () => void) => () => void
  getSnapshot: () => ReadonlyMap<string, number>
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

type ImageResult = { saved: PwCodeSavedImage } | { error: unknown }

/** An image going up to its session, whichever composer or message holds it meanwhile. */
interface ImageUpload {
  image: PwCodeComposerImage
  /** How the last try went, or is going. */
  result: Promise<ImageResult>
  failed: boolean
  retry: () => void
  /** Told once its size is read, which holds its place in a message. */
  onSized?: () => void
}

/** Images that left the composer with their message, which shows them while they go up. */
export interface PwCodeOutgoingImages {
  images: readonly PwCodeComposerImage[]
  /** Resolves once every image is saved, or to why one was not. */
  saved: () => Promise<{ saved: PwCodeSavedImage[] } | { error: unknown }>
  /** Sends up again those that were not saved. */
  retry: () => void
  /** Calls back when `images` changes, as when a size is read. */
  watch: (changed: () => void) => void
  /** Frees the previews once the message no longer draws from them. */
  release: () => void
  uploads: readonly ImageUpload[]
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
  images: readonly Pick<PwCodeImageRef, 'placeholder'>[] | undefined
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
  send: () => PwCodeOutgoingImages | undefined
  putBack: (outgoing: PwCodeOutgoingImages) => void
  restore: (saved: readonly PwCodeSavedImage[]) => void
  taking: boolean
}

function outgoingImages(
  uploads: readonly ImageUpload[],
  release: (url: string) => void
): PwCodeOutgoingImages {
  return {
    get images() {
      return uploads.map(u => u.image)
    },
    uploads,
    watch(changed) {
      for (const upload of uploads) {
        upload.onSized = changed
      }
    },
    async saved() {
      const results = await Promise.all(uploads.map(u => u.result))
      const saved: PwCodeSavedImage[] = []
      for (const result of results) {
        if ('error' in result) {
          return result
        }
        saved.push(result.saved)
      }
      return { saved }
    },
    retry() {
      for (const upload of uploads) {
        if (upload.failed) {
          upload.retry()
        }
      }
    },
    release() {
      for (const { image } of uploads) {
        release(image.previewUrl)
      }
    },
  }
}

/** A composer's take-back with images: each message's text loses the
 *  placeholders its send appended, and its images go back in the composer,
 *  except those of a message still drawn where it was sent, which wait until
 *  the composer says it placed that message (`placed`), since it can let the
 *  message go for what was typed meanwhile. */
export function useTakeBackImages(
  images: Pick<PwCodeMessageImages, 'putBack' | 'restore'> | undefined
): {
  back: (
    taken: readonly PwCodeTakenBack[]
  ) => Pick<PwCodeTakenBack, 'text' | 'pastes' | 'shown'>[]
  placed: (messages: readonly object[]) => void
} {
  const restore = images?.restore
  const putBack = images?.putBack
  const held = useRef(new WeakMap<object, PwCodeSavedImage[]>())
  const back = useCallback(
    (taken: readonly PwCodeTakenBack[]) => {
      const messages = taken.map(m => {
        const message = {
          text: withoutAppendedImages(m.text, m.outgoing?.images ?? m.images),
          pastes: m.pastes,
          shown: m.shown,
        }
        if (m.shown) {
          held.current.set(message, takenBackImages([m]))
        }
        return message
      })
      // Each goes in ahead of what is there, so the last goes first.
      for (const m of taken.toReversed()) {
        if (m.outgoing) {
          putBack?.(m.outgoing)
        } else if (!m.shown) {
          restore?.(takenBackImages([m]))
        }
      }
      return messages
    },
    [putBack, restore]
  )
  const placed = useCallback(
    (messages: readonly object[]) =>
      restore?.(messages.flatMap(m => held.current.get(m) ?? [])),
    [restore]
  )
  return { back, placed }
}

/** Rejects once `signal` stops, for a wait to race what it waits for against. */
const stopped = (signal: AbortSignal) =>
  new Promise<never>((_, reject) => {
    signal.throwIfAborted()
    signal.addEventListener('abort', () => reject(signal.reason), {
      once: true,
    })
  })

function createImageUploads() {
  const listeners = new Set<() => void>()
  let percentages = new Map<string, number>()
  const uploads: PwCodeImageUploads = {
    subscribe(notify) {
      listeners.add(notify)
      return () => {
        listeners.delete(notify)
      }
    },
    getSnapshot: () => percentages,
  }

  function update(key: string, percent: number | undefined) {
    if (percentages.get(key) === percent) {
      return
    }
    percentages = new Map(percentages)
    if (percent === undefined) {
      percentages.delete(key)
    } else {
      percentages.set(key, percent)
    }
    for (const notify of listeners) {
      notify()
    }
  }

  // Reserve the key before encoding, but show progress only once the bytes start going up.
  const active = new Map<string, () => void>()
  function track(
    key: string,
    signal?: AbortSignal,
    onSent?: PwCodeUploadProgress
  ) {
    // Overlapping saves each report bytes, but only the newest owns the thumbnail.
    let finished = false
    const finish = () => {
      finished = true
      signal?.removeEventListener('abort', finish)
      if (active.get(key) === finish) {
        active.delete(key)
        update(key, undefined)
      }
    }
    active.set(key, finish)
    signal?.addEventListener('abort', finish)
    update(key, undefined)
    const start = (): PwCodeUploadProgress => {
      if (active.get(key) === finish) {
        update(key, 0)
      }
      return (sent, total) => {
        if (finished) {
          return
        }
        if (
          active.get(key) === finish &&
          Number.isFinite(sent) &&
          Number.isFinite(total) &&
          total > 0
        ) {
          update(key, Math.max(0, Math.min(100, (100 * sent) / total)))
        }
        onSent?.(sent, total)
      }
    }
    return { start, finish }
  }

  return {
    uploads,
    track,
    remove: (key: string) => active.get(key)?.(),
    clear() {
      for (const finish of active.values()) {
        finish()
      }
    },
  }
}

/** An image going up to the machine a session will start on, before there is the session. */
interface UploadAhead {
  machine: string
  stop: AbortController
  /** It never got there, so it goes up again once the machine is back. */
  failed: boolean
  /** How much of it has gone, as the upload last said. */
  sent: { sent: number; total: number } | null
  listeners: Set<(sent: number, total: number) => void>
  /** The token the machine named it by, and the image as written; null once it failed or was stopped. */
  done: Promise<{
    token: string
    data: string
    mime: PwCodeImageType
  } | null>
}

/** Images stay with the reader until there is a session to save them with,
 *  or go up ahead of it to the machine it will start on. */
export function useComposerImages<F extends PwCodeImageFile>({
  api,
  machine,
  sessionId,
  messages,
  after,
  numbering,
  uploadAheadTo,
  uploadAheadWaits = false,
  onError,
  describeError,
  encode,
  preview,
  release,
}: {
  api: Pick<PwCodeApi, 'saveImage' | 'stageImage'>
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
  /** Before there is a session: the machine it will start on, where its
   *  listing says `stagedImages`. Each image goes up there as it is added,
   *  while the reader is still writing, and again if the machine changes. */
  uploadAheadTo?: string | undefined
  /** That machine is away: images wait for it here, those already there stay,
   *  and once it is back only the rest go up. */
  uploadAheadWaits?: boolean | undefined
  onError: (text: string) => void
  /** Words a refusal or failure for the reader. */
  describeError: (error: unknown) => string
  /** Base64 of the image fitted within `IMAGE_MAX_BYTES` and `IMAGE_MAX_SIDE`,
   *  in the type it was written in, and, where the host can hand it over, the
   *  image as written, which uploads a third smaller than the base64, and its
   *  size, which holds its place in a message. Throws `PwCodeImageTooLarge`
   *  for one that will not fit. */
  encode: (
    file: F,
    type: PwCodeImageType
  ) => Promise<{
    data: string
    mime: PwCodeImageType
    file?: Blob | undefined
    width?: number | undefined
    height?: number | undefined
  }>
  /** A URL the host draws the image from until `release` frees it. */
  preview: (file: F) => string
  release?: ((url: string) => void) | undefined
}): {
  images: PwCodeComposerImage[]
  /** The draft, or the images taken from it while `take` waits for them to save. */
  visibleImages: readonly PwCodeComposerImage[]
  uploads: PwCodeImageUploads
  /** Whether a message is waiting on images still being saved. */
  taking: boolean
  add: (files: readonly F[]) => void
  remove: (key: string) => void
  /** Empties the composer and resolves to the saved images; settling with false puts them back. */
  take: () => Promise<PwCodeTakenImages>
  /** Empties the composer into the message that takes its images, going up or
   *  saved; undefined when it held none. */
  send: () => PwCodeOutgoingImages | undefined
  /** Puts back the images of a message that never went, each as far as it had got; one that failed goes up again with the next message. */
  putBack: (outgoing: PwCodeOutgoingImages) => void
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
  const [retained, setRetained] = useState<PwCodeComposerImage[] | null>(null)
  const [saving, setSaving] = useState(0)
  const [progress] = useState(createImageUploads)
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
  const uploads = useRef(new Map<string, ImageUpload>())
  const staged = useRef(
    new Map<string, { file: F; seq: number; mime: PwCodeImageType }>()
  )
  const ahead = useRef(new Map<string, UploadAhead>())

  /** Starts the image up to `to`, for `saveTo` to name by its token. A failure
   *  says nothing: the image goes up with its bytes when the message is sent. */
  const sendAhead = useCallback(
    (
      key: string,
      image: { file: F; mime: PwCodeImageType },
      to: string
    ): UploadAhead => {
      const job: UploadAhead = {
        machine: to,
        stop: new AbortController(),
        failed: false,
        sent: null,
        listeners: new Set(),
        done: Promise.resolve(null),
      }
      const onSent = (sent: number, total: number) => {
        job.sent = { sent, total }
        for (const listener of job.listeners) {
          listener(sent, total)
        }
      }
      const upload = progress.track(key, job.stop.signal, onSent)
      job.done = (async () => {
        try {
          const encoded = await host.current.encode(image.file, image.mime)
          job.stop.signal.throwIfAborted()
          const { data, error } = await host.current.api.stageImage(
            to,
            { mime: encoded.mime, data: encoded.data, file: encoded.file },
            upload.start(),
            job.stop.signal
          )
          if (error || !data) {
            job.failed = true
            return null
          }
          return { token: data.token, data: encoded.data, mime: encoded.mime }
        } catch {
          job.failed = true
          return null
        } finally {
          upload.finish()
        }
      })()
      return job
    },
    [progress]
  )

  const stopAhead = useCallback((key: string) => {
    ahead.current.get(key)?.stop.abort()
    ahead.current.delete(key)
  }, [])

  /** Keeps an image until there is a session to save it with, sending it ahead where it can be. */
  const hold = useCallback(
    (key: string, image: { file: F; seq: number; mime: PwCodeImageType }) => {
      staged.current.set(key, image)
      if (uploadAheadTo && !uploadAheadWaits) {
        ahead.current.set(key, sendAhead(key, image, uploadAheadTo))
      }
    },
    [sendAhead, uploadAheadTo, uploadAheadWaits]
  )

  // Each image waiting goes up to the machine picked now, and stops going up to one picked before.
  useEffect(() => {
    for (const [key, image] of staged.current) {
      const job = ahead.current.get(key)
      const there = job?.machine === uploadAheadTo
      if (!there) {
        stopAhead(key)
      }
      if (uploadAheadTo && !uploadAheadWaits && (!there || job?.failed)) {
        ahead.current.set(key, sendAhead(key, image, uploadAheadTo))
      }
    }
  }, [uploadAheadTo, uploadAheadWaits, sendAhead, stopAhead])

  useEffect(() => {
    const jobs = ahead.current
    return () => {
      for (const job of jobs.values()) {
        job.stop.abort()
      }
    }
  }, [])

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
      onSent?: PwCodeUploadProgress,
      signal?: AbortSignal,
      ahead?: UploadAhead,
      onSized?: (size: { width: number; height: number }) => void
    ): Promise<PwCodeSavedImage> => {
      signal?.throwIfAborted()
      // A late fallback for the previous machine must not replace the new upload.
      const transfer = ahead?.stop.signal.aborted
        ? undefined
        : progress.track(placeholder, signal, onSent)
      try {
        const encoded = await host.current.encode(file, mime)
        const { width, height } = encoded
        const size = width && height ? { width, height } : undefined
        if (size) {
          onSized?.(size)
        }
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
          transfer?.start() ?? onSent,
          signal
        )
        if (error || !data) {
          throw error
        }
        return {
          ref: { placeholder, path: data.path, mime: encoded.mime },
          preview: { mime: encoded.mime, data: encoded.data, ...size },
        }
      } finally {
        transfer?.finish()
      }
    },
    [progress]
  )

  const mounted = useMounted()
  useEffect(() => {
    return () => {
      progress.clear()
      for (const image of imagesRef.current) {
        releasePreview(image.previewUrl)
      }
    }
  }, [progress, releasePreview])

  /** True when the image was still waiting to go with a message. */
  const discard = useCallback(
    (image: PwCodeComposerImage) => {
      releasePreview(image.previewUrl)
      const without = (current: PwCodeComposerImage[]) =>
        current.filter(i => i.key !== image.key)
      setImages(without)
      setRetained(current => current && without(current))
      staged.current.delete(image.key)
      stopAhead(image.key)
      progress.remove(image.key)
      return uploads.current.delete(image.key)
    },
    [progress, releasePreview, stopAhead]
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

  const changeImage = useCallback(
    (key: string, change: Partial<PwCodeComposerImage>) => {
      const changed = (current: PwCodeComposerImage[]) =>
        current.map(i => (i.key === key ? { ...i, ...change } : i))
      setImages(changed)
      setRetained(current => current && changed(current))
    },
    []
  )

  /** Shows how an image's upload goes for as long as this composer holds it. */
  const follow = useCallback(
    (going: ImageUpload) => {
      const { key, saved } = going.image
      uploads.current.set(key, going)
      if (saved) {
        return
      }
      void going.result.then(result => {
        if (uploads.current.get(key) !== going) {
          return
        }
        // One that failed stays, rather than leave its message to go without it.
        if ('error' in result && result.error instanceof PwCodeImageTooLarge) {
          discard(going.image)
          reportError(result.error)
        } else {
          changeImage(key, { saved: true })
        }
      })
    },
    [changeImage, discard, reportError]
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
          hold(image.key, { file, seq, mime })
          continue
        }
        const start = (): Promise<ImageResult> =>
          upload(
            machine,
            sessionId,
            placeholder,
            file,
            seq,
            mime,
            undefined,
            undefined,
            undefined,
            size => {
              going.image = { ...going.image, ...size }
              changeImage(image.key, size)
              going.onSized?.()
            }
          ).then(
            saved => {
              going.image = { ...going.image, saved: true }
              return { saved }
            },
            (error: unknown) => {
              going.failed = true
              going.image = { ...going.image, saved: true }
              return { error }
            }
          )
        const going: ImageUpload = {
          image,
          result: Promise.resolve({ error: null }),
          failed: false,
          retry: () => {
            going.failed = false
            going.image = { ...going.image, saved: false }
            going.result = start()
          },
        }
        going.retry()
        follow(going)
      }
    },
    [changeImage, follow, hold, lastSeq, machine, onError, sessionId, t, upload]
  )

  /** Saves an image that went up ahead to `machine` by its token, once it is
   *  there; null when it never got there, or the machine no longer has it,
   *  for its bytes to go instead. */
  const saveAhead = useCallback(
    async (
      job: UploadAhead,
      machine: string,
      sessionId: string,
      placeholder: string,
      seq: number,
      onSent?: (sent: number, total: number) => void,
      signal?: AbortSignal
    ): Promise<PwCodeSavedImage | null> => {
      if (onSent) {
        job.listeners.add(onSent)
        if (job.sent) {
          onSent(job.sent.sent, job.sent.total)
        }
      }
      try {
        // A start stopped meanwhile leaves the image going up, for the next start to take.
        const up = await (signal
          ? Promise.race([job.done, stopped(signal)])
          : job.done)
        if (!up) {
          return null
        }
        const { data } = await host.current.api.saveImage(
          machine,
          sessionId,
          { seq, mime: up.mime, staged: up.token },
          undefined,
          signal
        )
        return data
          ? {
              ref: { placeholder, path: data.path, mime: up.mime },
              preview: { mime: up.mime, data: up.data },
            }
          : null
      } finally {
        if (onSent) {
          job.listeners.delete(onSent)
        }
      }
    },
    []
  )

  const saveTo = useCallback(
    async (
      machine: string,
      sessionId: string,
      onSaving?: (saving: PwCodeImagesSaving) => void,
      signal?: AbortSignal
    ): Promise<PwCodeSavedImage[] | null> => {
      setSaving(count => count + 1)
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
          pending.map(async ([placeholder, image]) => {
            const onSent = onSaving && sent(placeholder)
            const job = ahead.current.get(placeholder)
            const saved =
              job?.machine === machine
                ? await saveAhead(
                    job,
                    machine,
                    sessionId,
                    placeholder,
                    image.seq,
                    onSent,
                    signal
                  )
                : null
            return (
              saved ??
              upload(
                machine,
                sessionId,
                placeholder,
                image.file,
                image.seq,
                image.mime,
                onSent,
                signal,
                job
              )
            )
          })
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
        setSaving(count => count - 1)
      }
    },
    [reportError, saveAhead, upload]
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
    setRetained(taken)
    const jobs = taken.map(i => uploads.current.get(i.key))
    for (const job of jobs) {
      if (job?.failed) {
        job.retry()
      }
    }
    const results = await Promise.all(
      jobs.map(async job => {
        const result = await job?.result
        if (!job || !result) {
          return null
        }
        if ('saved' in result) {
          return result.saved
        }
        if (uploads.current.get(job.image.key) === job) {
          discard(job.image)
          reportError(result.error)
        }
        return null
      })
    )
    setRetained(null)
    return {
      saved: results.filter(image => image !== null),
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
        for (const [index, image] of taken.entries()) {
          // A failed save already discarded its preview.
          if (results[index] === null) {
            continue
          }
          releasePreview(image.previewUrl)
          // Recall can already have restored the same placeholder under a new job.
          if (uploads.current.get(image.key) === jobs[index]) {
            uploads.current.delete(image.key)
          }
        }
      },
    }
  }, [discard, mounted, releasePreview, reportError])

  const send = useCallback((): PwCodeOutgoingImages | undefined => {
    const going = imagesRef.current.flatMap(
      image => uploads.current.get(image.key) ?? []
    )
    if (going.length === 0) {
      return undefined
    }
    for (const upload of going) {
      uploads.current.delete(upload.image.key)
      if (upload.failed) {
        upload.retry()
      }
    }
    // Read again before the next render, as by a second send, it holds nothing.
    imagesRef.current = []
    setImages([])
    return outgoingImages(going, releasePreview)
  }, [releasePreview])

  const putBackUploads = useCallback(
    (going: readonly ImageUpload[]) => {
      if (going.length === 0) {
        return
      }
      const back = going.map(u => u.image)
      lastSeq.current =
        nextImageSeq(
          back.map(i => i.placeholder),
          lastSeq.current
        ) - 1
      setImages(current => [...back, ...current])
      for (const upload of going) {
        follow(upload)
      }
    },
    [follow, lastSeq]
  )

  const putBack = useCallback(
    (outgoing: PwCodeOutgoingImages) => {
      if (!mounted.current) {
        outgoing.release()
        return
      }
      putBackUploads(outgoing.uploads)
    },
    [mounted, putBackUploads]
  )

  const restore = useCallback(
    (saved: readonly PwCodeSavedImage[]) =>
      putBackUploads(
        saved.map(image => {
          const { placeholder } = image.ref
          const { width, height, mime, data } = image.preview
          return {
            image: {
              key: placeholder,
              placeholder,
              previewUrl: `data:${mime};base64,${data}`,
              mime,
              saved: true,
              width,
              height,
            },
            result: Promise.resolve({ saved: image }),
            failed: false,
            retry: () => {},
          }
        })
      ),
    [putBackUploads]
  )

  return {
    images,
    visibleImages: retained ?? images,
    uploads: progress.uploads,
    taking: retained !== null || saving > 0,
    add,
    remove,
    take,
    send,
    putBack,
    restore,
    saveTo,
  }
}
