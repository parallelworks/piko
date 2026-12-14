import { sanitizeLabel, sanitizePanelText } from '@parallelworks/ui/ai/headless'
import { useMemo } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

type Hook = Schemas['AgentHook']
type HookEvent = Schemas['AgentHookEvent']

/** A labelled fact about a hook; mono for what the machine wrote. */
interface PwCodeHookFact {
  label: string
  value: string
  mono: boolean
}

export interface PwCodeHookItem {
  /** A summary from the machine, not the full hook definition. */
  body: { label: string; text: string }
  facts: PwCodeHookFact[]
  /** Why it doesn't run yet, for a project hook nobody trusted. */
  untrusted: string | null
}

interface PwCodeHookMatcher {
  /** What it matches; null where the event takes no matcher, whose hooks all run. */
  label: string | null
  hooks: PwCodeHookItem[]
}

/** A word on an event's row; warning marks hooks that don't run. */
interface PwCodeHookTag {
  id: 'count' | 'untrusted' | 'dormant'
  label: string
  tone: 'info' | 'warning' | 'muted'
}

export interface PwCodeHookEventRow {
  name: string
  description: string
  tags: PwCodeHookTag[]
  /** Why piko doesn't fire the event yet. */
  dormant: string | null
  /** The heading over its matchers, when the machine names the field they test. */
  matchersLabel: string | null
  /** Empty for an event with no hooks, which has nothing to open. */
  matchers: PwCodeHookMatcher[]
}

export interface PwCodeHookEventGroup {
  id: 'configured' | 'unconfigured'
  label: string
  /** What to know about the group's events as a whole. */
  note: string | null
  rows: PwCodeHookEventRow[]
}

interface PwCodeHooksPanel {
  title: string
  description: string
  /** Nothing read yet. */
  loading: boolean
  /** Why the hooks couldn't be read. */
  error: unknown
  /** Why no hook runs at all. */
  disabled: string | null
  /** Project hooks that don't run until trusted, and the command that trusts them in a terminal. */
  untrusted: {
    text: string
    terminal: { label: string; command: string }
  } | null
  groups: PwCodeHookEventGroup[]
  activity: { title: string; lines: string[] } | null
  /** Why the list shows nothing. */
  empty: string | null
}

interface Counted {
  event: HookEvent
  total: number
  untrusted: number
}

function counted(event: HookEvent): Counted {
  const hooks = (event.matchers ?? []).flatMap(m => m.hooks ?? [])
  return {
    event,
    total: hooks.length,
    untrusted: hooks.filter(h => h.untrusted).length,
  }
}

function itemOf(
  hook: Hook,
  t: PwCodeTranslator<'agents'>,
  seconds: (count: number) => string
): PwCodeHookItem {
  const type = hook.type ?? ''
  const fact = (label: string, value: string, mono = false) => ({
    label: t('hooks.fact', { fact: label }),
    value: sanitizeLabel(value),
    mono,
  })
  return {
    body: {
      label: t('hooks.body', { type }),
      text: sanitizePanelText(hook.display ?? '', { strict: true }),
    },
    facts: [
      fact('type', type, true),
      fact(
        'timeout',
        hook.timeout ? seconds(hook.timeout) : t('hooks.defaultTimeout')
      ),
      fact('source', hook.source ?? '', true),
    ],
    untrusted: hook.untrusted ? t('hooks.untrustedHook') : null,
  }
}

function rowOf(
  { event, total, untrusted }: Counted,
  t: PwCodeTranslator<'agents'>,
  seconds: (count: number) => string
): PwCodeHookEventRow {
  const tags: PwCodeHookTag[] = []
  if (total > 0) {
    tags.push({
      id: 'count',
      label: t('hooks.count', { count: total }),
      tone: 'info',
    })
  }
  if (untrusted > 0) {
    tags.push({
      id: 'untrusted',
      label: t('hooks.untrustedCount', { count: untrusted }),
      tone: 'warning',
    })
  }
  if (event.dormant) {
    tags.push({ id: 'dormant', label: t('hooks.dormant'), tone: 'muted' })
  }
  const items = (hooks: Hook[] | null | undefined) =>
    (hooks ?? []).map(hook => itemOf(hook, t, seconds))
  const field = event.matcherField
  return {
    name: sanitizeLabel(event.name),
    description: sanitizeLabel(event.description ?? ''),
    tags,
    dormant: event.dormant ? sanitizeLabel(event.dormantNote ?? '') : null,
    matchersLabel: field
      ? t('hooks.matchers', { field: sanitizeLabel(field) })
      : null,
    matchers: matchersOf(event, total, items),
  }
}

// Older machines omit matcherField even for events with matchers. Only these events ignore matchers in hooks.Specs.
const matcherless = new Set([
  'UserPromptSubmit',
  'Stop',
  'PostToolBatch',
  'MessageDisplay',
  'TeammateIdle',
  'TaskCreated',
  'TaskCompleted',
  'CwdChanged',
  'WorktreeCreate',
  'WorktreeRemove',
])

/** An event's hooks under each matcher, or together where it takes none. */
function matchersOf(
  event: HookEvent,
  total: number,
  items: (hooks: Hook[] | null | undefined) => PwCodeHookItem[]
): PwCodeHookMatcher[] {
  const matchers = event.matchers ?? []
  if (event.matcherField || !matcherless.has(event.name)) {
    return matchers.map(m => ({
      label:
        m.matcher === undefined
          ? null
          : sanitizeLabel(m.matcher, { strict: true }),
      hooks: items(m.hooks),
    }))
  }
  if (total === 0) {
    return []
  }
  return [{ label: null, hooks: items(matchers.flatMap(m => m.hooks ?? [])) }]
}

/** The session's hooks for a panel that lists them by event, as /hooks does; trusting them is a terminal's. */
export function useHooksPanel(
  api: Pick<PwCodeApi, 'useSessionHooks'>,
  {
    machine,
    sessionId,
    open,
  }: { machine: string; sessionId: string; open: boolean }
): PwCodeHooksPanel {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const {
    data: read,
    error,
    isLoading,
  } = api.useSessionHooks(machine, sessionId, open)
  const data = open && !isLoading && !error ? read : undefined

  const { groups, anyUntrusted } = useMemo(() => {
    const seconds = (count: number) =>
      format.number(count, {
        style: 'unit',
        unit: 'second',
        unitDisplay: 'narrow',
      })
    const events = (data?.events ?? []).map(counted)
    const sorted = [
      {
        id: 'configured' as const,
        note: null,
        events: events.filter(e => e.total > 0),
      },
      {
        id: 'unconfigured' as const,
        note: t('hooks.howToAdd'),
        events: events.filter(e => e.total === 0),
      },
    ]
    return {
      groups: sorted
        .filter(g => g.events.length > 0)
        .map(
          ({ id, note, events: shown }): PwCodeHookEventGroup => ({
            id,
            label: t('hooks.group', { group: id }),
            note,
            rows: shown.map(e => rowOf(e, t, seconds)),
          })
        ),
      anyUntrusted: events.some(e => e.untrusted > 0),
    }
  }, [data, t, format])

  const activity = data?.activity ?? []
  return {
    title: t('hooks.title'),
    description: t('hooks.description'),
    loading: open && !data && isLoading,
    error,
    disabled: data?.disabled ? t('hooks.disabled') : null,
    untrusted: anyUntrusted
      ? {
          text: t('hooks.untrusted'),
          terminal: {
            label: t('hooks.trustInTerminal'),
            command: '/hooks trust',
          },
        }
      : null,
    groups,
    activity:
      activity.length > 0
        ? {
            title: t('hooks.activity'),
            lines: activity.map(line => sanitizeLabel(line)),
          }
        : null,
    empty:
      data && (data.events ?? []).length === 0 ? t('hooks.unavailable') : null,
  }
}
