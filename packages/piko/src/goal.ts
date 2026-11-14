import { useEffect, useRef, useState } from 'react'
import type { PwCodeResult, Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import type { PwCodeGoalStatus } from './types'

/** A session's goal as /goal answers with it: the condition and the run so far. */
export type PwCodeGoal = Schemas['AgentGoalResult']

/** What a reader can ask of a standing goal. */
export type PwCodeGoalAction = 'edit' | 'pause' | 'resume' | 'clear'

type Answer = PwCodeResult<PwCodeGoal> | { data?: never; error: unknown }

/** The session's goal for a panel that shows it. It is read when `open` turns
 *  on, and again whenever the loop moves while it stays open, so the checks
 *  and the last reason follow the loop; each action answers with the goal as
 *  it left it, and joins the conversation as typing it would. One action runs
 *  at a time. */
export function useSessionGoal(
  api: Pick<PwCodeApi, 'runGoal'>,
  machine: string,
  sessionId: string,
  {
    open,
    status,
  }: { open: boolean; status: PwCodeGoalStatus | null | undefined }
): {
  goal: PwCodeGoal | null
  /** Nothing read yet. */
  loading: boolean
  pending: PwCodeGoalAction | null
  /** Why the last read or action failed: the machine's refusal, or what was thrown. */
  error: unknown
  /** Rewrites the condition, keeping the run's progress. */
  edit: (condition: string) => Promise<boolean>
  pause: () => Promise<boolean>
  resume: () => Promise<boolean>
  clear: () => Promise<boolean>
} {
  const [goal, setGoal] = useState<PwCodeGoal | null>(null)
  const [reading, setReading] = useState(false)
  const [pending, setPending] = useState<PwCodeGoalAction | null>(null)
  const [error, setError] = useState<unknown>(null)
  // The newest request's answer wins, so a read in flight never undoes an action.
  const latest = useRef(0)
  const acting = useRef(false)

  const request = async (args: string): Promise<boolean> => {
    const n = ++latest.current
    const { data, error }: Answer = await api
      .runGoal(machine, sessionId, args)
      .catch((thrown: unknown) => ({ error: thrown }))
    if (n !== latest.current) {
      return !!data
    }
    setReading(false)
    if (!data) {
      setError(error)
      return false
    }
    setError(null)
    setGoal(data)
    return true
  }

  const active = !!status?.active
  const paused = !!status?.paused
  const checking = !!status?.checking
  // biome-ignore lint/correctness/useExhaustiveDependencies: the loop's state is what calls for a fresh read
  useEffect(() => {
    if (!open) {
      return
    }
    setReading(true)
    void request('edit')
  }, [open, machine, sessionId, active, paused, checking])

  const act = async (action: PwCodeGoalAction, args: string) => {
    if (acting.current) {
      return false
    }
    acting.current = true
    setPending(action)
    setError(null)
    try {
      return await request(args)
    } finally {
      acting.current = false
      setPending(null)
    }
  }

  return {
    goal,
    loading: reading && !goal,
    pending,
    error,
    edit: condition => {
      const text = condition.trim()
      return text ? act('edit', `edit ${text}`) : Promise.resolve(false)
    },
    pause: () => act('pause', 'pause'),
    resume: () => act('resume', 'resume'),
    clear: () => act('clear', 'clear'),
  }
}
