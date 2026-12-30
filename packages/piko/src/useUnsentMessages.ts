import { useEffect, useMemo } from 'react'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type { PwCodeReturnReason } from './returnedMessages'
import type { ChatMessage } from '@parallelworks/ui/ai/headless'
import { PwCodeImageTooLarge } from './useComposerImages'
import type { PwCodeUnsentMessage } from './useTranscript'

/** What a message that has not gone says under it. */
export interface PwCodeUnsentStatus {
  state: 'uploading' | 'failed'
  text: string
}

/** The upload a message in the conversation waits on, for the activity line. */
export interface PwCodeUploadActivity {
  startedAt: string
  word: string
}

// One map while there are none, so rows memoized on it are not drawn again.
const NONE: ReadonlyMap<string, PwCodeUnsentStatus> = new Map()

function failedUpload(
  error: unknown,
  describeError: (error: unknown) => string,
  t: PwCodeTranslator<'agents'>
): string {
  return error instanceof PwCodeImageTooLarge
    ? t('detail.imageTooLarge')
    : describeError(error)
}

/** Says why a message came back to the composer from a view that has closed. */
export function returnReason(
  reason: PwCodeReturnReason,
  describeError: (error: unknown) => string,
  t: PwCodeTranslator<'agents'>
): string {
  return 'text' in reason
    ? reason.text
    : t('detail.imagesNotUploaded', {
        count: reason.images,
        reason: failedUpload(reason.error, describeError, t),
      })
}

/** Words the messages drawn before they went. A host that can't show one that
 *  failed gets it back in its composer instead, and is told why. */
export function useUnsentMessages({
  unsent,
  queued,
  showsUnsent,
  handBack,
  describeError,
  warn,
}: {
  unsent: readonly PwCodeUnsentMessage[]
  queued: readonly Pick<ChatMessage, 'id'>[]
  showsUnsent: boolean
  handBack: () => void
  describeError: (error: unknown) => string
  warn: (text: string) => void
}): {
  /** By message id. One going up from the conversation itself is left to the activity line. */
  statuses: ReadonlyMap<string, PwCodeUnsentStatus>
  uploading: PwCodeUploadActivity | null
} {
  const t = usePwCodeTranslations('agents')
  const { statuses, uploading, failure } = useMemo(() => {
    const waiting = new Set(queued.map(m => m.id))
    const statuses = new Map<string, PwCodeUnsentStatus>()
    let uploading: PwCodeUploadActivity | null = null
    let failure: string | undefined
    for (const { id, images, since, failure: failed, lost } of unsent) {
      if (lost) {
        statuses.set(id, { state: 'failed', text: lost })
        continue
      }
      if (failed) {
        const reason = failedUpload(failed.error, describeError, t)
        failure ??= reason
        statuses.set(id, {
          state: 'failed',
          text: t('detail.imagesNotUploaded', { count: images, reason }),
        })
        continue
      }
      const word = t('start.progressSaving', { count: images })
      if (waiting.has(id)) {
        statuses.set(id, { state: 'uploading', text: word })
      } else {
        uploading ??= { startedAt: since, word }
      }
    }
    return { statuses: statuses.size > 0 ? statuses : NONE, uploading, failure }
  }, [unsent, queued, describeError, t])

  const refused = showsUnsent ? undefined : failure
  useEffect(() => {
    if (refused !== undefined) {
      warn(refused)
      handBack()
    }
  }, [refused, handBack, warn])

  return { statuses, uploading }
}
