import { applyPalette, GIFEncoder, quantize } from 'gifenc'
import type { Point } from './args'
import type { GifReply, OffscreenRequest, WorkerRequest } from './messages'
import type { Frame, Mark } from './recorder'

// The offscreen document has no access to tabs or the debugger, so the GIF
// encoder, a third-party package, runs here and only on frames that the
// extension took.

chrome.runtime.onMessage.addListener(
  (
    msg: OffscreenRequest | WorkerRequest,
    sender,
    reply: (r: GifReply) => void
  ) => {
    // Only the worker, which has no tab, asks. The popup's requests to the
    // worker also reach this document, and the worker answers them.
    if (sender.tab || sender.id !== chrome.runtime.id) {
      return false
    }
    if (msg.type === 'gif_free') {
      URL.revokeObjectURL(msg.url)
      return false
    }
    if (msg.type !== 'gif') {
      return false
    }
    makeGif(msg.frames).then(
      gif =>
        reply(
          msg.download
            ? {
                url: URL.createObjectURL(
                  new Blob([gif], { type: 'image/gif' })
                ),
              }
            : { gif: base64(gif) }
        ),
      (e: unknown) => reply({ error: String(e) })
    )
    return true
  }
)

/** Each frame shows for a second, and the last for three. */
const frameDelay = 1000
const lastDelay = 3000

async function makeGif(
  frames: readonly Frame[]
): Promise<Uint8Array<ArrayBuffer>> {
  const [first] = frames
  if (!first) {
    throw new Error('The recording has no frames.')
  }
  const canvas = new OffscreenCanvas(first.width, first.height)
  const ctx = canvas.getContext('2d', { willReadFrequently: true })
  if (!ctx) {
    throw new Error("The browser can't draw the GIF's frames.")
  }
  const gif = GIFEncoder()
  for (const [i, frame] of frames.entries()) {
    const image = await createImageBitmap(
      new Blob([bytesOf(frame.image)], { type: 'image/jpeg' })
    )
    // A frame of another size, from a window that changed, fits the first.
    const scale = Math.min(
      canvas.width / frame.width,
      canvas.height / frame.height
    )
    ctx.fillStyle = '#ffffff'
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.drawImage(image, 0, 0, frame.width * scale, frame.height * scale)
    image.close()
    if (frame.mark) {
      drawMark(ctx, frame.mark, scale, canvas.height)
    }
    const { data } = ctx.getImageData(0, 0, canvas.width, canvas.height)
    const palette = quantize(data, 256)
    gif.writeFrame(applyPalette(data, palette), canvas.width, canvas.height, {
      palette,
      delay: i === frames.length - 1 ? lastDelay : frameDelay,
    })
  }
  gif.finish()
  return new Uint8Array(gif.bytes())
}

/** A circle where an action pressed, an arrow for a drag, and a label. */
function drawMark(
  ctx: OffscreenCanvasRenderingContext2D,
  mark: Mark,
  scale: number,
  height: number
): void {
  const at = ([x, y]: Point): Point => [x * scale, y * scale]
  ctx.lineWidth = 4
  if (mark.point && mark.to) {
    drawArrow(ctx, at(mark.point), at(mark.to))
  } else if (mark.point) {
    const [x, y] = at(mark.point)
    ctx.strokeStyle = '#f97316'
    ctx.beginPath()
    ctx.arc(x, y, 16, 0, 2 * Math.PI)
    ctx.stroke()
  }
  ctx.font = '14px system-ui, sans-serif'
  const width = ctx.measureText(mark.label).width + 16
  ctx.fillStyle = 'rgba(0, 0, 0, 0.75)'
  ctx.fillRect(8, height - 36, width, 28)
  ctx.fillStyle = '#ffffff'
  ctx.textBaseline = 'middle'
  ctx.fillText(mark.label, 16, height - 22)
}

function drawArrow(
  ctx: OffscreenCanvasRenderingContext2D,
  [x0, y0]: Point,
  [x1, y1]: Point
): void {
  const angle = Math.atan2(y1 - y0, x1 - x0)
  const head = (side: number): Point => [
    x1 - 14 * Math.cos(angle + side),
    y1 - 14 * Math.sin(angle + side),
  ]
  ctx.strokeStyle = '#dc2626'
  ctx.beginPath()
  ctx.moveTo(x0, y0)
  ctx.lineTo(x1, y1)
  ctx.moveTo(...head(0.45))
  ctx.lineTo(x1, y1)
  ctx.lineTo(...head(-0.45))
  ctx.stroke()
}

function bytesOf(data: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(data), c => c.charCodeAt(0))
}

function base64(bytes: Uint8Array): string {
  let text = ''
  for (let i = 0; i < bytes.length; i += 0x8000) {
    text += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  }
  return btoa(text)
}
