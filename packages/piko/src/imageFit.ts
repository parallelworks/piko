import {
  IMAGE_MAX_BYTES,
  IMAGE_MAX_SIDE,
  IMAGE_TYPES,
  PwCodeImageTooLarge,
  type PwCodeImageType,
} from './useComposerImages'

/** The size and type a host writes an image at, scaled from the one it decoded. */
export interface PwCodeImageFit {
  width: number
  height: number
  type: PwCodeImageType
}

const MAX_PASSES = 8

/** Scales an image down until it fits the terminal's paste limits, as
 *  clipimage.Fit does, through the host's `write`, which draws the decoded
 *  image at a fit and resolves to what it wrote. Resolves to null for an image
 *  that fits as it is, and throws `PwCodeImageTooLarge` for one no pass fits. */
export async function fitImageWith<W extends { size: number; type: string }>(
  image: {
    width: number
    height: number
    size: number
    type: PwCodeImageType
  },
  write: (fit: PwCodeImageFit) => Promise<W>
): Promise<{ image: W; mime: PwCodeImageType } | null> {
  const { width, height } = image
  let scale = Math.min(
    1,
    IMAGE_MAX_SIDE / width,
    IMAGE_MAX_SIDE / height,
    Math.sqrt(IMAGE_MAX_BYTES / image.size)
  )
  if (scale === 1) {
    return null
  }
  // Canvases and most native encoders can't write GIF.
  const type = image.type === 'image/gif' ? 'image/png' : image.type
  // Size doesn't shrink in step with pixels, so it is checked again after each pass.
  for (let pass = 0; pass < MAX_PASSES; pass++) {
    const written = await write({
      width: Math.max(1, Math.floor(width * scale)),
      height: Math.max(1, Math.floor(height * scale)),
      type,
    })
    if (written.size <= IMAGE_MAX_BYTES) {
      return {
        image: written,
        // An encoder that can't write the type asked for writes PNG.
        mime: IMAGE_TYPES.find(t => t === written.type) ?? 'image/png',
      }
    }
    scale *= Math.sqrt(IMAGE_MAX_BYTES / written.size)
  }
  throw new PwCodeImageTooLarge()
}
