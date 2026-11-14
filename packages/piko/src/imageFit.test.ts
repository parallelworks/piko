import { fitImageWith, type PwCodeImageFit } from './imageFit'
import { IMAGE_MAX_BYTES, PwCodeImageTooLarge } from './useComposerImages'

const MiB = 1024 * 1024

/** A host encoder that writes each pass at the next of `sizes`, 1 MiB after them. */
function encoder(sizes: number[] = [], writes?: (type: string) => string) {
  const passes: PwCodeImageFit[] = []
  const write = async (fit: PwCodeImageFit) => {
    passes.push(fit)
    return {
      size: sizes[passes.length - 1] ?? MiB,
      type: writes ? writes(fit.type) : fit.type,
    }
  }
  return { passes, write }
}

describe('fitImageWith', () => {
  it('leaves an image that fits as it is, writing nothing', async () => {
    const { passes, write } = encoder()
    expect(
      await fitImageWith(
        { width: 1280, height: 720, size: 3, type: 'image/png' },
        write
      )
    ).toBeNull()
    expect(passes).toEqual([])
  })

  it('scales a full-page screenshot to the longest side a model takes', async () => {
    const { passes, write } = encoder()
    const fitted = await fitImageWith(
      { width: 1440, height: 12000, size: 3, type: 'image/png' },
      write
    )
    expect(passes).toEqual([{ width: 960, height: 8000, type: 'image/png' }])
    expect(fitted).toEqual({
      image: { size: MiB, type: 'image/png' },
      mime: 'image/png',
    })
  })

  it('shrinks by the bytes over the cap, again while a pass is still over it, writing a GIF as PNG', async () => {
    const { passes, write } = encoder([6 * MiB, 3 * MiB])
    const fitted = await fitImageWith(
      { width: 4000, height: 3000, size: 8 * MiB, type: 'image/gif' },
      write
    )
    expect(passes).toEqual([
      { width: 3162, height: 2371, type: 'image/png' },
      { width: 2886, height: 2165, type: 'image/png' },
    ])
    expect(fitted?.mime).toBe('image/png')
    expect(fitted?.image.size).toBe(3 * MiB)
  })

  it('never asks for a side below one pixel', async () => {
    const { passes, write } = encoder()
    await fitImageWith(
      { width: 40000, height: 2, size: 3, type: 'image/png' },
      write
    )
    expect(passes).toEqual([{ width: 8000, height: 1, type: 'image/png' }])
  })

  it('takes the type the encoder wrote, and PNG for one it cannot name', async () => {
    const webp = encoder([], () => 'image/webp')
    expect(
      (
        await fitImageWith(
          { width: 9000, height: 9000, size: 3, type: 'image/jpeg' },
          webp.write
        )
      )?.mime
    ).toBe('image/webp')

    const unnamed = encoder([], () => '')
    expect(
      (
        await fitImageWith(
          { width: 9000, height: 9000, size: 3, type: 'image/webp' },
          unnamed.write
        )
      )?.mime
    ).toBe('image/png')
  })

  it('gives up after eight passes that stay over the cap', async () => {
    const { passes, write } = encoder(Array(8).fill(IMAGE_MAX_BYTES + 1))
    await expect(
      fitImageWith(
        { width: 4000, height: 3000, size: 8 * MiB, type: 'image/jpeg' },
        write
      )
    ).rejects.toBeInstanceOf(PwCodeImageTooLarge)
    expect(passes).toHaveLength(8)
  })
})
