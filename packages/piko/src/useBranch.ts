import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import { invocationName, untypedCommand } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'
import type { PwCodeConversation } from './useConversation'
import { useMounted } from './useMounted'
import type { PwCodeTakenBack } from './useTranscript'

/** Navigates to the copy a branch made. The copy's conversation takes what the branch left for its
 *  composer from this API, so the copy opens in the same app. */
export type OnBranched = (copy: Schemas['AgentSessionForked']) => void

function isBranch(typed: string) {
  return invocationName(typed) === 'branch'
}

/** The draft with each file attached to the session named in the copy's own folder, where the branch keeps it. */
function inCopy(text: string, session: string, copy: string) {
  const id = session.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return text.replace(
    new RegExp(`(code-files[/\\\\])${id}(?=[/\\\\]file-\\d+-)`, 'g'),
    (_, folder: string) => folder + copy
  )
}

export function useBranch({
  conversation: { session, transcript, showError, warn, refetch },
  forkSession,
  holdDraft,
  onBranched,
  ready,
  supported,
}: {
  conversation: Pick<
    PwCodeConversation,
    'session' | 'transcript' | 'showError' | 'warn' | 'refetch'
  >
  forkSession: ReturnType<PwCodeApi['useSessionMutations']>['forkSession']
  holdDraft: PwCodeApi['holdBranchDraft']
  onBranched: OnBranched | undefined
  ready: boolean
  supported: boolean
}) {
  const t = usePwCodeTranslations('agents')
  const mounted = useMounted()
  const pending = useRef(false)
  const [busy, setBusy] = useState(false)
  const current = useRef(onBranched)
  current.current = onBranched
  const enabled = !!onBranched && supported
  const messages = transcript?.messages
  const last = messages?.at(-1)
  // Frames don't carry absolute history positions, including for a reply joined mid-turn.
  const needsRead =
    !!transcript?.turnEndSeq || (last && last.historyIndex === undefined)
  const cursor = needsRead && ready && enabled ? transcript?.cursor : undefined
  const requested = useRef<number | undefined>(undefined)
  useEffect(() => {
    if (cursor !== undefined && cursor !== requested.current) {
      requested.current = cursor
      void refetch()
    }
  }, [cursor, refetch])

  const expectedTotal = transcript?.historyTotal
  const historyRevision = transcript?.historyRevision
  const available = enabled && ready && !needsRead
  const points = useMemo(() => {
    if (
      !available ||
      !messages ||
      expectedTotal === undefined ||
      !historyRevision
    ) {
      return undefined
    }
    const index = new Map<
      string,
      {
        body: Schemas['AgentBranchBody']
        draft?: PwCodeTakenBack
      }
    >()
    for (const message of messages) {
      const { id, role, historyIndex, content, pastes } = message
      if (
        historyIndex === undefined ||
        (role !== 'user' && role !== 'assistant')
      ) {
        continue
      }
      const body = {
        historyIndex,
        kind: role,
        expectedTotal,
        historyRevision,
      } as const
      index.set(
        id,
        role === 'user'
          ? {
              body,
              draft: {
                // The word keeps the composer from running it.
                text: untypedCommand(message)
                  ? `Message: ${content}`
                  : (content ?? ''),
                pastes: pastes ?? undefined,
              },
            }
          : { body }
      )
    }
    return index
  }, [available, messages, expectedTotal, historyRevision])
  const branch = useCallback(
    async (id?: string) => {
      if (pending.current) {
        return false
      }
      if (!enabled) {
        warn(t('detail.branchUnsupported'))
        return false
      }
      if (!session || !ready) {
        warn(t('detail.branchBusy'))
        return false
      }
      const point = id !== undefined ? points?.get(id) : undefined
      if (id !== undefined && !point) {
        return false
      }
      pending.current = true
      setBusy(true)
      try {
        const { forked, refusal } = await forkSession(
          session,
          point?.body ?? 'latest'
        )
        if (!mounted.current || !current.current) {
          return !!forked
        }
        if (!forked) {
          showError(refusal)
          if (point) {
            void refetch()
          }
          return false
        }
        const { draftImages, ...copy } = forked
        const draft = point?.draft && {
          ...point.draft,
          text: inCopy(point.draft.text, session.id, copy.id),
        }
        if (draft) {
          holdDraft(
            copy.id,
            draftImages?.length
              ? {
                  ...draft,
                  images: draftImages.map(({ placeholder, path, mime }) => ({
                    placeholder,
                    path,
                    mime,
                  })),
                  previews: draftImages.map(({ previewMime, preview }) => ({
                    mime: previewMime,
                    data: preview,
                  })),
                }
              : draft
          )
        }
        current.current(copy)
        return true
      } catch (error) {
        if (mounted.current) {
          showError(error)
        }
        return false
      } finally {
        pending.current = false
        if (mounted.current) {
          setBusy(false)
        }
      }
    },
    [
      enabled,
      forkSession,
      holdDraft,
      mounted,
      points,
      ready,
      refetch,
      session,
      showError,
      t,
      warn,
    ]
  )
  // Through a ref: branch changes as the listing does, and each new actionFor redraws every message.
  const branchNow = useRef(branch)
  branchNow.current = branch
  const actionFor = useCallback(
    (id: string) => {
      const point = points?.get(id)
      return (
        point && {
          label:
            point.body.kind === 'user'
              ? t('detail.branchUser')
              : t('detail.branchAssistant'),
          disabled: busy,
          onClick: () => void branchNow.current(id),
        }
      )
    },
    [points, busy, t]
  )
  return onBranched
    ? {
        enabled,
        matches: isBranch,
        branch,
        busy,
        /** The branch a message offers, for the host to draw among its actions. */
        actionFor,
      }
    : undefined
}
