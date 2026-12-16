import { boolInput, choiceInput, type Point, stringInput } from './args'
import { cdp } from './debugger'
import type { GifReply, OffscreenRequest } from './messages'
import { viewOf } from './page'
import type { ToolUseMessage } from './protocol'

/** What an action did, which a recording draws on its frame. */
export interface Mark {
  label: string
  point?: Point
  to?: Point
}

/** An action's result: its text, and its mark for a recording. */
export class Acted {
  constructor(
    readonly text: string,
    readonly mark: Mark
  ) {}
}

/** One frame of a recording: a JPEG of the view, with its mark in its pixels. */
export interface Frame {
  image: string
  width: number
  height: number
  mark?: Mark
}

interface Recording {
  on: boolean
  frames: Frame[]
  dropped: number
}

/** The most frames that a recording keeps, so that its GIF stays small. */
const maxFrames = 100

/** The widest that a frame is, in pixels. */
const frameWidth = 800

// The helper reads at most 64 MiB from the extension.
const maxGifChars = 48 << 20

/** Each session's recording, in memory only. */
export class Recorder {
  private readonly recordings = new Map<string, Recording>()

  start(session: string): void {
    this.of(session).on = true
  }

  stop(session: string): void {
    this.of(session).on = false
  }

  /** Drops the frames, and ends the recording. */
  clear(session: string): void {
    this.recordings.delete(session)
  }

  recording(session: string): boolean {
    return this.recordings.get(session)?.on ?? false
  }

  /** Keeps frame, unless the recording is full. */
  add(session: string, frame: Frame): void {
    const recording = this.of(session)
    if (recording.frames.length >= maxFrames) {
      recording.dropped++
      return
    }
    recording.frames.push(frame)
  }

  frames(session: string): Readonly<Recording> {
    return this.of(session)
  }

  private of(session: string): Recording {
    let recording = this.recordings.get(session)
    if (!recording) {
      recording = { on: false, frames: [], dropped: 0 }
      this.recordings.set(session, recording)
    }
    return recording
  }
}

/** A small JPEG of the tab's view, with mark scaled to it. */
export async function captureFrame(tabId: number, mark?: Mark): Promise<Frame> {
  // A tab in the background may not paint.
  await chrome.tabs.update(tabId, { active: true })
  const view = await viewOf(tabId)
  const scale = Math.min(1, frameWidth / view.width)
  const { data } = await cdp<{ data: string }>(
    tabId,
    'Page.captureScreenshot',
    {
      format: 'jpeg',
      quality: 70,
      clip: {
        x: view.pageX,
        y: view.pageY,
        width: view.width,
        height: view.height,
        scale: scale / view.deviceScale,
      },
    }
  )
  const at = (p: Point): Point => [p[0] * scale, p[1] * scale]
  return {
    image: data,
    width: Math.round(view.width * scale),
    height: Math.round(view.height * scale),
    ...(mark && {
      mark: {
        label: mark.label,
        ...(mark.point && { point: at(mark.point) }),
        ...(mark.to && { to: at(mark.to) }),
      },
    }),
  }
}

/** BrowserRecord: starts, stops, exports or clears the session's recording. */
export async function record(
  msg: ToolUseMessage,
  recorder: Recorder
): Promise<unknown> {
  const action = choiceInput(msg, 'action', [
    'start',
    'stop',
    'export',
    'clear',
  ])
  switch (action) {
    case 'start':
      recorder.start(msg.session)
      return 'Recording: each action and screenshot adds a frame.'
    case 'stop':
      recorder.stop(msg.session)
      return `Stopped recording, with ${recorder.frames(msg.session).frames.length} frames.`
    case 'clear':
      recorder.clear(msg.session)
      return 'Dropped the recording and its frames.'
    case 'export':
      return exportGif(msg, recorder.frames(msg.session))
  }
}

async function exportGif(
  msg: ToolUseMessage,
  { frames, dropped }: Readonly<Recording>
): Promise<unknown> {
  const [first] = frames
  if (!first) {
    throw new Error(
      'The recording has no frames. Start it, then act or take a screenshot.'
    )
  }
  const download = boolInput(msg, 'download')
  await openOffscreen()
  const reply: GifReply = await chrome.runtime.sendMessage({
    type: 'gif',
    frames,
    download,
  } satisfies OffscreenRequest)
  if ('error' in reply) {
    throw new Error(`piko couldn't make the GIF: ${reply.error}`)
  }
  const kept = dropped
    ? `, without the last ${dropped}: a recording keeps ${maxFrames}`
    : ''
  const text = `Made a GIF of ${frames.length} frames, ${first.width}×${first.height}${kept}.`
  if ('gif' in reply) {
    if (reply.gif.length > maxGifChars) {
      throw new Error(
        'The GIF is too large to send to piko. Download it, or clear the recording and record fewer steps.'
      )
    }
    return { gif: reply.gif, text }
  }
  // Only the offscreen document's own GIF, never another address.
  if (!reply.url.startsWith(`blob:${location.origin}/`)) {
    throw new Error("piko couldn't make the GIF.")
  }
  const filename = stringInput(msg, 'filename')
  const id = await chrome.downloads.download({
    url: reply.url,
    filename,
    conflictAction: 'uniquify',
  })
  freeWhenDone(id, reply.url)
  return `${text} The browser downloads it as ${filename}.`
}

let opening: Promise<void> | undefined

/** Opens the document that makes GIFs, unless it is open. */
async function openOffscreen(): Promise<void> {
  const open = await chrome.runtime.getContexts({
    contextTypes: [chrome.runtime.ContextType.OFFSCREEN_DOCUMENT],
  })
  if (open.length > 0) {
    return
  }
  opening ??= chrome.offscreen
    .createDocument({
      url: 'offscreen.html',
      reasons: [chrome.offscreen.Reason.BLOBS],
      justification: "Makes the GIF of a session's recording.",
    })
    .finally(() => {
      opening = undefined
    })
  await opening
}

/** Frees a downloaded GIF in the offscreen document when its download ends. */
function freeWhenDone(id: number, url: string): void {
  const ended = (delta: chrome.downloads.DownloadDelta) => {
    const state = delta.state?.current
    if (delta.id !== id || (state !== 'complete' && state !== 'interrupted')) {
      return
    }
    chrome.downloads.onChanged.removeListener(ended)
    // A closed offscreen document freed its GIFs already.
    void chrome.runtime
      .sendMessage({ type: 'gif_free', url } satisfies OffscreenRequest)
      .catch(() => {})
  }
  chrome.downloads.onChanged.addListener(ended)
}
