import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type { PwCodeConversation } from './useConversation'

type Checkpoint = Schemas['RewindCheckpoint']
type Mode = Schemas['AgentRewindBody']['mode']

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

function switchMode(files: boolean): Mode {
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
  api: Pick<PwCodeApi, 'useCheckpoints' | 'rewindSession'>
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
    undoId,
    prompt,
  }: Schemas['AgentRewindResult']) => {
    if (!point?.timeline && mode !== 'code' && prompt) {
      conversation.restorePrompt(prompt)
    }
    const message = point?.timeline
      ? t('rewind.switched')
      : mode === 'conversation'
        ? t('rewind.rewound')
        : t('rewind.restored', { count: filesRestored })
    if (undo && undoId) {
      const close = undo.offer(message, () => {
        if (dismiss.current !== close) {
          return
        }
        dismiss.current = null
        void apply(
          { checkpointId: undoId, mode: switchMode(filesRestored > 0) },
          () => notify(t('rewind.undone')),
          undo.onError
        )
      })
      dismiss.current = close
    } else if (point?.timeline || mode !== 'conversation') {
      notify(message)
    }
    onClose()
  }
  const restore = async () => {
    if (open && choice) {
      await apply(
        { checkpointId: choice.point.id, mode: choice.mode },
        restored,
        fail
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
    restore,
    saving,
    error,
  }
}
