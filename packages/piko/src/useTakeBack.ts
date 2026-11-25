import {
  type ComposerRecall,
  createTakeBack,
  type TakeBack,
  type TakeBackBox,
} from '@parallelworks/ui/ai/headless'
import { useEffect, useRef, useState } from 'react'

/** Takes back into a composer the host draws itself, as `@parallelworks/ui/ai`'s
 *  composer does: one `createTakeBack` for the composer's life, which reads the
 *  latest `recall` and `box` as each take starts. */
export function usePwCodeTakeBack(
  recall: ComposerRecall | undefined,
  box: TakeBackBox
): TakeBack {
  const latest = useRef({ recall, box })
  latest.current = { recall, box }
  const [takeBack] = useState(() =>
    createTakeBack({
      recall: () => latest.current.recall,
      box: () => latest.current.box,
    })
  )
  return takeBack
}

/** Takes a message a turn gave back into the composer as it comes back, as
 *  the terminal puts one in its box, not only on ↑. */
export function usePwCodeTakeHandedBack(
  take: (options?: { ifEmpty?: boolean }) => Promise<boolean>,
  composer: {
    handedBack: number
    handedBackShown: boolean
    dropShownHandedBack: () => void
  },
  {
    shown = true,
    holdsImages = false,
  }: {
    /** False while the composer is not drawn; what came back waits for it. */
    shown?: boolean | undefined
    /** The host holds images beside a box whose `ifEmpty` cannot see them. */
    holdsImages?: boolean | undefined
  } = {}
): void {
  const latest = useRef({ take, composer, holdsImages })
  latest.current = { take, composer, holdsImages }
  const handedBack = shown ? composer.handedBack : 0
  useEffect(() => {
    if (handedBack === 0) {
      return
    }
    // A failed turn's message is still drawn where it was sent, so like the
    // terminal it fills only an empty box, and is let go otherwise; what else
    // waits comes back as the count drops.
    const {
      take,
      composer: { handedBackShown, dropShownHandedBack },
      holdsImages,
    } = latest.current
    if (handedBackShown && holdsImages) {
      dropShownHandedBack()
      return
    }
    void take(handedBackShown ? { ifEmpty: true } : undefined).then(took => {
      if (!took && handedBackShown) {
        dropShownHandedBack()
      }
    })
  }, [handedBack])
}
