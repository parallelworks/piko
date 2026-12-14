import { useEffect, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { usePwCodeTranslations } from './messages'
import type { PwCodeConversation } from './useConversation'
import { useMounted } from './useMounted'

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

function modes(point: Checkpoint): Mode[] {
  if (point.summarized) {
    return ['code']
  }
  return point.hasChanges
    ? ['conversation', 'code_and_conversation', 'code']
    : ['conversation']
}

export function useRewind({
  api,
  machine,
  sessionId,
  available,
  conversation,
  notify,
  onClose,
}: {
  api: Pick<PwCodeApi, 'useCheckpoints' | 'rewindSession'>
  machine: string
  sessionId: string
  available: boolean
  conversation: Pick<PwCodeConversation, 'restorePrompt' | 'refetch'>
  notify: (message: string) => void
  onClose: () => void
}) {
  const t = usePwCodeTranslations('agents')
  const mounted = useMounted()
  const read = api.useCheckpoints(machine, sessionId, available)
  const [choice, choose] = useState<{ point: Checkpoint; mode: Mode } | null>(
    null
  )
  const [error, fail] = useState<unknown>()
  const [saving, save] = useState(false)
  const pending = useRef(false)
  const point = choice?.point
  const options = point ? modes(point) : []
  const select = (point: Checkpoint | null) => {
    fail(undefined)
    choose(
      point ? { point, mode: point.summarized ? 'code' : 'conversation' } : null
    )
  }
  const restore = async () => {
    if (!choice || pending.current || !available) {
      return
    }
    pending.current = true
    save(true)
    fail(undefined)
    try {
      const result = await api.rewindSession(machine, sessionId, {
        checkpointId: choice.point.id,
        mode: choice.mode,
      })
      if (result.error) {
        fail(result.error)
        return
      }
      if (!mounted.current) {
        return
      }
      const { prompt, mode, filesRestored } = result.data
      if (mode !== 'code') {
        conversation.restorePrompt(prompt)
        void conversation.refetch()
      }
      if (mode !== 'conversation') {
        notify(t('rewind.restored', { count: filesRestored }))
      }
      onClose()
    } catch (error) {
      fail(error)
    } finally {
      pending.current = false
      save(false)
    }
  }
  return {
    points: read.data,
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
