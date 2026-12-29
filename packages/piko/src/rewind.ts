import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type { PwCodePasteView } from './types'
import type { PwCodeConversation } from './useConversation'

type Checkpoint = Schemas['RewindCheckpoint']
type Mode = Schemas['AgentRewindBody']['mode']
/** `typed` is the prompt with labels for its `pastes`, from a platform that
 *  passes them on; `prompt` holds their text. */
type Rewound = Schemas['AgentRewindResult'] & {
  typed?: string
  pastes?: PwCodePasteView[] | null
}

export function useRewindKey(enabled: boolean, open: () => void) {
  const [armed, arm] = useState(false)
  useEffect(() => {
    if (!armed) {
      return
    }
    if (!enabled) {
      arm(false)
      return
    }
    const timer = setTimeout(() => arm(false), 2000)
    return () => clearTimeout(timer)
  }, [armed, enabled])
  return {
    armed: enabled && armed,
    reset: () => arm(false),
    escape: () => {
      if (enabled && armed) {
        open()
      }
      arm(enabled && !armed)
    },
  }
}

function switchMode(files: boolean): Exclude<Mode, 'code'> {
  return files ? 'code_and_conversation' : 'conversation'
}

function modes(point: Checkpoint): [Mode, ...Mode[]] {
  if (point.timeline) {
    return [switchMode(point.hasChanges)]
  }
  if (point.summarized) {
    return ['code']
  }
  return point.hasChanges
    ? ['conversation', 'code_and_conversation', 'code']
    : ['conversation']
}

function picker(
  t: PwCodeTranslator<'agents'>,
  points: Checkpoint[] = [],
  point?: Checkpoint
) {
  const prompts = points.filter(cp => !cp.timeline)
  const timelines = points.filter(cp => cp.timeline)
  const groups = [
    { value: 'prompts' as const, label: t('rewind.prompts'), points: prompts },
    {
      value: 'timelines' as const,
      label: t('rewind.timelines'),
      points: timelines,
    },
  ].filter(group => group.points.length)
  const title = () => {
    if (point) {
      return point.timeline ? t('rewind.switch') : t('rewind.options')
    }
    if (timelines.length) {
      return prompts.length ? t('rewind.open') : t('rewind.timelines')
    }
    return t('rewind.title')
  }
  return {
    groups,
    title: title(),
    description:
      !point && prompts.length && !timelines.length
        ? t('rewind.choose')
        : undefined,
    label: (cp: Checkpoint) =>
      cp.prompt ||
      (cp.timeline ? t('rewind.emptyTimeline') : t('rewind.untitled')),
    modeLabel: (cp: Checkpoint) => {
      if (cp.timeline) {
        return t(`rewind.${switchMode(cp.hasChanges)}`)
      }
      return cp.summarized ? t('rewind.code') : undefined
    },
  }
}

// An older pw, or a platform that predates the preview, still restores every file or refuses.
const unpreviewed = new Set<string | undefined>([
  'agents_rewind_preview_unsupported',
  'not_found',
])

function filesNote(
  t: PwCodeTranslator<'agents'>,
  changed: number,
  skipped: number
) {
  if (changed) {
    return undefined
  }
  return skipped ? t('rewind.filesRefused') : t('rewind.filesUnchanged')
}

function filesPreview(
  t: PwCodeTranslator<'agents'>,
  mode: Mode,
  preview?: Schemas['AgentRewindFiles']
) {
  const changes = preview?.changes.files ?? []
  const skipped = preview?.skipped ?? []
  const refused = !changes.length && !!skipped.length
  return {
    revision: preview?.revision,
    changes,
    changesTitle: t('rewind.filesToRestore', { count: changes.length }),
    skipped: skipped.map(file => ({
      path: file.path,
      reason: t('rewind.skipReason', { reason: file.reason }),
    })),
    skippedTitle: t('rewind.filesToSkip', { count: skipped.length }),
    skippedBody: refused
      ? undefined
      : t('rewind.filesToSkipBody', { count: skipped.length }),
    note: preview && filesNote(t, changes.length, skipped.length),
    ready:
      !!preview && (!!changes.length || (mode !== 'code' && !skipped.length)),
  }
}

/** The files the chosen rewind restores and leaves alone, or undefined for one that leaves every file. */
function useFiles(
  t: PwCodeTranslator<'agents'>,
  api: Pick<PwCodeApi, 'useRewindPreview'>,
  machine: string,
  sessionId: string,
  choice: { point: Checkpoint; mode: Mode } | null
) {
  const shown = choice && choice.mode !== 'conversation' ? choice : null
  const read = api.useRewindPreview(machine, sessionId, shown?.point.id ?? null)
  if (!shown) {
    return undefined
  }
  const loading = read.isValidating
  const error = loading ? undefined : read.error
  const unseen = !!error && unpreviewed.has(error.code)
  const view = filesPreview(
    t,
    shown.mode,
    loading || error ? undefined : read.data
  )
  const warning = shown.point.timeline
    ? t('rewind.switchWarning')
    : t('rewind.warning')
  return {
    ...view,
    loading,
    error: unseen ? undefined : error,
    retry: () => void read.mutate(),
    warning: unseen || view.changes.length ? warning : undefined,
    ready: unseen || view.ready,
  }
}

export function useRewind({
  api,
  machine,
  sessionId,
  open = true,
  available,
  conversation,
  notify,
  undo,
  onClose,
}: {
  api: Pick<PwCodeApi, 'useCheckpoints' | 'useRewindPreview' | 'rewindSession'>
  machine: string
  sessionId: string
  open?: boolean
  available: boolean
  conversation: Pick<PwCodeConversation, 'restorePrompt' | 'refetch'>
  notify: (message: string) => void
  undo?: {
    offer: (message: string, run: () => void) => () => void
    onError: (error: unknown) => void
  }
  onClose: () => void
}) {
  const t = usePwCodeTranslations('agents')
  const [choice, choose] = useState<{ point: Checkpoint; mode: Mode } | null>(
    null
  )
  const [tab, setTab] = useState<'prompts' | 'timelines'>('prompts')
  const [error, fail] = useState<unknown>()
  const [saving, save] = useState(false)
  const pending = useRef<Schemas['AgentRewindBody'] | null>(null)
  const dismiss = useRef<(() => void) | null>(null)
  const active = useRef<{ machine: string; sessionId: string } | null>(null)
  const read = api.useCheckpoints(
    machine,
    sessionId,
    open && available && (!saving || !!choice)
  )

  const files = useFiles(
    t,
    api,
    machine,
    sessionId,
    open && available ? choice : null
  )

  // An answer or toast from a previous idle session cannot act on this one.
  useLayoutEffect(() => {
    active.current = available ? { machine, sessionId } : null
    choose(null)
    setTab('prompts')
    fail(undefined)
    save(false)
    return () => {
      active.current = null
      pending.current = null
      dismiss.current?.()
      dismiss.current = null
    }
  }, [machine, sessionId, available])
  useLayoutEffect(() => {
    if (open) {
      dismiss.current?.()
      dismiss.current = null
    } else {
      choose(null)
      setTab('prompts')
      fail(undefined)
    }
  }, [open])

  const point = choice?.point
  const options = point ? modes(point) : []
  const select = (point: Checkpoint | null) => {
    fail(undefined)
    choose(point ? { point, mode: modes(point)[0] } : null)
  }
  const apply = async (
    body: Schemas['AgentRewindBody'],
    done: (result: Schemas['AgentRewindResult']) => void,
    refused: (reason: unknown) => void
  ) => {
    if (
      pending.current ||
      active.current?.machine !== machine ||
      active.current.sessionId !== sessionId
    ) {
      return
    }
    pending.current = body
    save(true)
    fail(undefined)
    const result = await api
      .rewindSession(machine, sessionId, body)
      .catch((error: unknown) => ({ error, data: undefined }))
    if (pending.current !== body) {
      return
    }
    pending.current = null
    save(false)
    if (!result.data) {
      refused(result.error)
      return
    }
    if (result.data.mode !== 'code') {
      void conversation.refetch()
    }
    done(result.data)
  }
  const restored = ({
    mode,
    filesRestored,
    filesSkipped: skipped = 0,
    undoId,
    undoMode = switchMode(filesRestored > 0),
    prompt,
    typed,
    pastes,
  }: Rewound) => {
    if (!point?.timeline && mode !== 'code' && (typed || prompt)) {
      conversation.restorePrompt(
        typed ? { text: typed, pastes: pastes ?? undefined } : prompt
      )
    }
    const message = () => {
      if (point?.timeline) {
        return skipped
          ? t('rewind.switchedSome', { skipped })
          : t('rewind.switched')
      }
      if (mode !== 'code' && !filesRestored) {
        return t('rewind.rewound')
      }
      return skipped
        ? t('rewind.restoredSome', { count: filesRestored, skipped })
        : t('rewind.restored', { count: filesRestored })
    }
    if (undo && undoId) {
      const close = undo.offer(message(), () => {
        if (dismiss.current !== close) {
          return
        }
        dismiss.current = null
        void apply(
          { checkpointId: undoId, mode: undoMode },
          () => notify(t('rewind.undone')),
          undo.onError
        )
      })
      dismiss.current = close
    } else if (point?.timeline || mode !== 'conversation') {
      notify(message())
    }
    onClose()
  }
  const ready = !files || files.ready
  const restore = async () => {
    if (open && choice && ready) {
      const revision = files?.revision
      await apply(
        {
          checkpointId: choice.point.id,
          mode: choice.mode,
          ...(revision ? { revision } : {}),
        },
        restored,
        error => {
          fail(error)
          if (
            (error as { code?: unknown } | null | undefined)?.code ===
            'agents_rewind_files_changed'
          ) {
            files?.retry()
          }
        }
      )
    }
  }
  const view = picker(t, read.data, point)
  return {
    ...view,
    points: read.data,
    tab: view.groups.length === 1 ? view.groups[0]?.value : tab,
    setTab,
    loading: read.isValidating,
    readError: read.error,
    retry: () => void read.mutate(),
    select,
    point,
    modes: options,
    mode: choice?.mode,
    setMode: (value: string) => {
      const mode = options.find(m => m === value)
      if (point && mode) {
        fail(undefined)
        choose({ point, mode })
      }
    },
    files,
    ready,
    restore,
    saving,
    error,
  }
}
