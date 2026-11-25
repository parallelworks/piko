import { formatDuration, useClock } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useEffect, useRef, useState } from 'react'
import { type useFormatter, useLocale } from 'use-intl'
import type { PwCodeResult, Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type { PwCodeGoalStatus } from './types'

/** A session's goal as /goal answers with it: the condition and the run so far. */
export type PwCodeGoal = Schemas['AgentGoalResult']

/** What a reader can ask of a standing goal. */
export type PwCodeGoalAction = 'edit' | 'pause' | 'resume' | 'clear'

/** A goal's state as a dot: unlit while paused, pulsing while a check is in flight. */
export interface PwCodeGoalMark {
  tone: 'info'
  off: boolean
  pulse: boolean
}

export function goalMark(
  status: PwCodeGoalStatus | null | undefined
): PwCodeGoalMark {
  return { tone: 'info', off: !status?.active, pulse: !!status?.checking }
}

const SECOND = 1000
const MINUTE = 60_000

/** A goal's working time: to the second on the `panel`, and on the `chip` to
 *  the second for its first minute and to the minute after, so the chip sits
 *  still while the panel's clock runs. */
export function goalElapsed(
  ms: number,
  clock: 'chip' | 'panel',
  locale: string
): string {
  const unit = clock === 'chip' && ms >= MINUTE ? MINUTE : SECOND
  return formatDuration(Math.floor(ms / unit) * unit, locale)
}

/** The goal's working time as `clock` shows it, kept running between the
 *  machine's snapshots while the goal is active: from the snapshot as of when
 *  the caller mounted, when a new one came, or when the goal resumed. */
export function useGoalElapsed(
  status: PwCodeGoalStatus,
  clock: 'chip' | 'panel'
): string {
  const locale = useLocale()
  const ms = status.elapsedMs ?? 0
  const active = !!status.active
  const [base, setBase] = useState(() => ({
    ms,
    active,
    at: DateTime.now().toMillis(),
  }))
  // A resumed goal usually reports the time it paused at, and counting from
  // that snapshot's arrival would add the pause.
  if (base.ms !== ms || base.active !== active) {
    setBase({ ms, active, at: DateTime.now().toMillis() })
  }
  return useClock(
    now =>
      goalElapsed(
        active ? base.ms + Math.max(now - base.at, 0) : base.ms,
        clock,
        locale
      ),
    active
  )
}

/** What follows a goal's state, each set apart: its working time, then the
 *  turns checked and the tokens spent once there are any. */
export function goalFacts(
  elapsed: string,
  goal: Pick<PwCodeGoal, 'turns' | 'tokens'>,
  t: PwCodeTranslator<'agents'>,
  format: Pick<ReturnType<typeof useFormatter>, 'number'>
): string[] {
  const facts = [elapsed]
  if (goal.turns) {
    facts.push(t('detail.goalPanel.turns', { count: goal.turns }))
  }
  if (goal.tokens) {
    facts.push(
      t('detail.goalPanel.tokens', {
        tokens: format.number(goal.tokens, {
          notation: 'compact',
          maximumFractionDigits: 1,
        }),
      })
    )
  }
  return facts
}

export interface PwCodeSessionGoal {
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
  /** `loading` until the first read answers, `none` without a condition,
   *  `editing` while a draft is open, else `goal`. */
  view: 'loading' | 'none' | 'editing' | 'goal'
  /** The line `loading` shows, and `none` once a read found no goal. */
  note: string | null
  /** Nothing can be asked: the session takes no commands, or an action runs. */
  busy: boolean
  /** The run's state, ahead of its facts. */
  state: PwCodeGoalMark & { text: string }
  /** Why the last check found the goal unmet, under its heading. */
  lastCheck: { title: string; reason: string } | null
  /** Said while the goal is paused. */
  pausedNote: string | null
  /** Pause while the goal is active, resume while it is paused. */
  toggle: { action: 'pause' | 'resume'; label: string }
  /** The condition being rewritten; null while not editing. It outlives the
   *  panel closing. */
  draft: string | null
  /** Null leaves editing. */
  setDraft: (draft: string | null) => void
  /** Opens a draft on the condition as it stands. */
  startEdit: () => void
  /** A draft is open and blank. */
  empty: boolean
  /** The draft says what the condition says, spacing around it aside. */
  unchanged: boolean
  canSave: boolean
  saving: boolean
  /** Saves the draft when it can be, leaving editing once the machine takes it. */
  save: () => Promise<boolean>
}

type PanelWords = Pick<
  PwCodeSessionGoal,
  'note' | 'state' | 'lastCheck' | 'pausedNote' | 'toggle'
>

function panelWords(
  goal: PwCodeGoal | null,
  status: PwCodeGoalStatus | null | undefined,
  loading: boolean,
  t: PwCodeTranslator<'agents'>
): PanelWords {
  const active = !!status?.active
  return {
    note: loading
      ? t('detail.goalPanel.loading')
      : goal && !goal.condition
        ? t('detail.goalPanel.none')
        : null,
    state: {
      ...goalMark(status),
      text: status?.checking
        ? t('detail.goalPanel.checking')
        : active
          ? t('detail.goalPanel.active')
          : t('detail.goalPanel.paused'),
    },
    lastCheck: goal?.reason
      ? { title: t('detail.goalPanel.lastCheck'), reason: goal.reason }
      : null,
    pausedNote: active ? null : t('detail.goalPanel.pausedNote'),
    toggle: active
      ? { action: 'pause', label: t('detail.goalPanel.pause') }
      : { action: 'resume', label: t('detail.goalPanel.resume') },
  }
}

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
    locked = false,
  }: {
    open: boolean
    status: PwCodeGoalStatus | null | undefined
    /** The session takes no commands, such as while its machine is unreachable. */
    locked?: boolean
  }
): PwCodeSessionGoal {
  const t = usePwCodeTranslations('agents')
  const [goal, setGoal] = useState<PwCodeGoal | null>(null)
  const [reading, setReading] = useState(false)
  const [pending, setPending] = useState<PwCodeGoalAction | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [draft, setDraft] = useState<string | null>(null)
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

  const edit = (text: string) => {
    const condition = text.trim()
    return condition ? act('edit', `edit ${condition}`) : Promise.resolve(false)
  }

  const loading = reading && !goal
  const condition = goal?.condition ?? ''
  const busy = locked || pending !== null
  const empty = draft !== null && !draft.trim()
  const unchanged = draft !== null && draft.trim() === condition.trim()
  const canSave = draft !== null && !busy && !empty && !unchanged

  return {
    goal,
    loading,
    pending,
    error,
    edit,
    pause: () => act('pause', 'pause'),
    resume: () => act('resume', 'resume'),
    clear: () => act('clear', 'clear'),
    view: loading
      ? 'loading'
      : !condition
        ? 'none'
        : draft !== null
          ? 'editing'
          : 'goal',
    busy,
    ...panelWords(goal, status, loading, t),
    draft,
    setDraft,
    startEdit: () => setDraft(condition),
    empty,
    unchanged,
    canSave,
    saving: pending === 'edit',
    save: async () => {
      if (draft === null || !canSave) {
        return false
      }
      const saved = await edit(draft)
      if (saved) {
        setDraft(null)
      }
      return saved
    },
  }
}
