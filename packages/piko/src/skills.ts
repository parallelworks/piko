import { useCallback, useEffect, useMemo, useState } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

type StreamEvent = Schemas['AgentStreamEvent']

/** A skill, or a custom command whose shell trust gates, as /skills lists it. */
type PwCodeSkill = Schemas['AgentSkill']

/** A skill file that failed to load, and why. */
export type PwCodeSkillProblem = Schemas['AgentSkillProblem']

type PwCodeSkillTagId =
  | 'off'
  | 'needsTrust'
  | 'inUse'
  | 'reserved'
  | 'notInvocable'
  | 'modelOnly'
  | 'userOnly'
  | 'hidden'

/** A word on a skill's row; warning marks what keeps it from running. */
interface PwCodeSkillTag {
  id: PwCodeSkillTagId
  label: string
  tone: 'muted' | 'info' | 'warning'
}

/** A labelled fact in a skill's details; mono for what the machine wrote. */
interface PwCodeSkillFact {
  label: string
  value: string
  mono: boolean
}

export interface PwCodeSkillRow {
  name: string
  description: string
  /** On or off as its switch shows it; null for a custom command, which can't be turned off. */
  on: boolean | null
  /** Its change is on its way to the machine. */
  changing: boolean
  switchLabel: string
  tags: PwCodeSkillTag[]
  facts: PwCodeSkillFact[]
  /** Whether its shell and allowed tools may run, and the command that changes it in a terminal. */
  trust: {
    label: string
    text: string
    warning: boolean
    terminal: { label: string; command: string } | null
  } | null
  notes: string[]
  problems: { title: string; items: PwCodeSkillProblem[] } | null
}

export interface PwCodeSkillGroup {
  id: string
  label: string
  rows: PwCodeSkillRow[]
}

interface PwCodeSkillsPanel {
  title: string
  description: string
  /** Nothing read yet. */
  loading: boolean
  /** Why the list couldn't be read. */
  error: unknown
  query: string
  setQuery: (query: string) => void
  searchLabel: string
  groups: PwCodeSkillGroup[]
  /** The skill files no listed skill owns that failed to load. */
  problems: { title: string; items: PwCodeSkillProblem[] } | null
  /** Why the list shows nothing. */
  empty: string | null
  /** The machine's answer to the last change, which says whether it took. */
  note: string | null
  /** Why the machine refused the last change outright. */
  refusal: unknown
  /** Why nothing can change for now. */
  locked: string | null
  reloadLabel: string
  reloading: boolean
  toggle: (name: string) => void
  reload: () => void
}

const SOURCES = ['project', 'user', 'built-in']
const COMMANDS = 'commands'

function groupOf(skill: PwCodeSkill): string {
  return skill.command ? COMMANDS : (skill.source ?? '')
}

function groupRank(id: string): number {
  if (id === COMMANDS) {
    return SOURCES.length + 1
  }
  const known = SOURCES.indexOf(id)
  return known < 0 ? SOURCES.length : known
}

/** A source as the messages name it: their select keys can't hold a hyphen. */
function sourceKey(source: string): string {
  return source === 'built-in' ? 'builtin' : source
}

/** A problem under a skill's own folder belongs to that skill. */
function ownsProblem(skill: PwCodeSkill, problem: PwCodeSkillProblem): boolean {
  const path = skill.path
  if (skill.command || !path) {
    return false
  }
  return (
    problem.path === path ||
    problem.path.startsWith(`${path}/`) ||
    problem.path.startsWith(`${path}\\`)
  )
}

function matches(skill: PwCodeSkill, query: string): boolean {
  const q = query.trim().toLowerCase()
  return (
    !q ||
    skill.name.toLowerCase().includes(q) ||
    (skill.description ?? '').toLowerCase().includes(q)
  )
}

/** Who can run it, or nothing while it's off, as the terminal's row says it. */
function invocability(
  skill: PwCodeSkill
): 'reserved' | 'notInvocable' | 'modelOnly' | 'userOnly' | 'hidden' | null {
  const user = !!skill.userInvocable
  const model = !!skill.modelInvocable
  const over = !!skill.overModelLimit
  if (skill.reserved) {
    return 'reserved'
  }
  if (skill.disabled || skill.command) {
    return null
  }
  if (!user && (!model || over)) {
    return 'notInvocable'
  }
  if (!user) {
    return 'modelOnly'
  }
  if (!model) {
    return 'userOnly'
  }
  return over ? 'hidden' : null
}

function runsBy(skill: PwCodeSkill): 'both' | 'user' | 'model' | 'none' {
  const user = !!skill.userInvocable && !skill.reserved
  const model =
    !!skill.modelInvocable && !skill.overModelLimit && !skill.reserved
  if (user && model) {
    return 'both'
  }
  if (user) {
    return 'user'
  }
  return model ? 'model' : 'none'
}

function trustOf(
  skill: PwCodeSkill,
  t: PwCodeTranslator<'agents'>
): PwCodeSkillRow['trust'] {
  const label = t('skills.fact', { fact: 'trust' })
  switch (skill.trust) {
    case 'required':
      return {
        label,
        text: t('skills.trust', { trust: 'required' }),
        warning: true,
        terminal: {
          label: t('skills.trustInTerminal'),
          command: `/skills trust ${skill.name}`,
        },
      }
    case 'saved':
      return {
        label,
        text: t('skills.trust', { trust: 'saved' }),
        warning: false,
        terminal: {
          label: t('skills.untrustInTerminal'),
          command: `/skills untrust ${skill.name}`,
        },
      }
    case 'implicit':
      return {
        label,
        text: t('skills.trust', {
          trust: skill.source === 'built-in' ? 'builtin' : 'personal',
        }),
        warning: false,
        terminal: null,
      }
    default:
      return null
  }
}

function notesOf(skill: PwCodeSkill, t: PwCodeTranslator<'agents'>): string[] {
  const notes: string[] = []
  if (skill.reserved) {
    notes.push(t('skills.reservedNote'))
  }
  if (skill.overModelLimit) {
    notes.push(
      skill.userInvocable ? t('skills.hiddenNote') : t('skills.hiddenNoName')
    )
  }
  return notes
}

/** A skill's row words, with `disabled` as its switch now shows it. */
function tagsOf(
  skill: PwCodeSkill,
  t: PwCodeTranslator<'agents'>
): PwCodeSkillTag[] {
  const tag = (
    id: PwCodeSkillTagId,
    tone: PwCodeSkillTag['tone']
  ): PwCodeSkillTag => ({ id, tone, label: t('skills.tag', { tag: id }) })
  const tags: PwCodeSkillTag[] = []
  if (skill.disabled) {
    tags.push(tag('off', 'muted'))
  }
  if (skill.trust === 'required') {
    tags.push(tag('needsTrust', 'warning'))
  }
  if (skill.active) {
    tags.push(tag('inUse', 'info'))
  }
  const who = invocability(skill)
  if (who) {
    const blocked = who === 'reserved' || who === 'notInvocable'
    tags.push(tag(who, blocked ? 'warning' : 'muted'))
  }
  return tags
}

/** A skill's details, with `disabled` as its switch now shows it. */
function factsOf(
  skill: PwCodeSkill,
  t: PwCodeTranslator<'agents'>,
  tokens: (count: number) => string
): PwCodeSkillFact[] {
  const fact = (
    label: string,
    value: string,
    mono = false
  ): PwCodeSkillFact => ({
    label: t('skills.fact', { fact: label }),
    value,
    mono,
  })
  const usage = [`/${skill.name}`, skill.argumentHint].filter(Boolean)
  const facts = [fact('usage', usage.join(' '), true)]
  if (skill.command) {
    const source = skill.source ?? ''
    facts.push(
      fact(
        'source',
        t('skills.source', { source: sourceKey(source), name: source })
      )
    )
  }
  if (!skill.disabled) {
    facts.push(fact('runs', t('skills.runs', { who: runsBy(skill) })))
  }
  if (!skill.command) {
    facts.push(fact('context', tokens(skill.tokens ?? 0)))
  }
  if (skill.allowedTools?.length) {
    facts.push(fact('tools', skill.allowedTools.join(', '), true))
  }
  facts.push(
    skill.path
      ? fact('path', skill.path, true)
      : fact('path', t('skills.builtIntoPw'))
  )
  return facts
}

function rowOf(
  skill: PwCodeSkill,
  problems: PwCodeSkillProblem[],
  wanted: Record<string, boolean>,
  t: PwCodeTranslator<'agents'>,
  tokens: (count: number) => string
): PwCodeSkillRow {
  const changing = skill.name in wanted
  const on = skill.command
    ? null
    : changing
      ? !!wanted[skill.name]
      : !skill.disabled
  const shown = { ...skill, disabled: on === false }
  const own = problems.filter(p => ownsProblem(skill, p))
  return {
    name: skill.name,
    description: skill.description ?? '',
    on,
    changing,
    switchLabel: t('skills.switch', { name: skill.name }),
    tags: tagsOf(shown, t),
    facts: factsOf(shown, t, tokens),
    trust: trustOf(skill, t),
    notes: notesOf(skill, t),
    problems:
      own.length > 0 ? { title: t('skills.ownProblems'), items: own } : null,
  }
}

/** The session's skills for a panel that lists them and turns them on or off, as /skills does. */
export function useSkillsPanel(
  api: Pick<PwCodeApi, 'useSessionSkills' | 'runSlashAction'>,
  {
    machine,
    sessionId,
    machineName,
    open,
    running,
    subscribe,
  }: {
    machine: string
    sessionId: string
    machineName: string
    open: boolean
    /** A turn runs in the session; the machine changes no skill until it ends. */
    running: boolean
    /** The session's feed, as `usePwCodeConversation`'s `subscribe` gives it. */
    subscribe: (listener: (event: StreamEvent) => void) => () => void
  }
): PwCodeSkillsPanel {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const { data, error, isLoading, mutate } = api.useSessionSkills(
    machine,
    sessionId,
    open
  )
  const [query, setQuery] = useState('')
  const [wanted, setWanted] = useState<Record<string, boolean>>({})
  const [reloading, setReloading] = useState(false)
  const [note, setNote] = useState<string | null>(null)
  const [refusal, setRefusal] = useState<unknown>(null)

  useEffect(() => {
    if (!open) {
      setQuery('')
      setNote(null)
      setRefusal(null)
    }
  }, [open])

  // A skill another window changed, or the session reloaded, reads again.
  useEffect(
    () =>
      open
        ? subscribe(event => {
            if (event.type === 'skills_changed') {
              void mutate()
            }
          })
        : undefined,
    [open, subscribe, mutate]
  )

  const run = useCallback(
    async (args: string) => {
      setNote(null)
      setRefusal(null)
      const outcome = await api
        .runSlashAction(
          machine,
          sessionId,
          { kind: 'command', name: 'skills', args },
          path => path
        )
        .catch((thrown: unknown) => ({
          kind: 'refused' as const,
          error: thrown,
        }))
      if (outcome.kind === 'refused') {
        setRefusal(outcome.error)
      } else if (outcome.kind === 'output') {
        setNote(outcome.text || null)
      }
      await mutate()
    },
    [api, machine, sessionId, mutate]
  )

  const toggle = useCallback(
    (name: string) => {
      const skill = data?.skills?.find(s => s.name === name)
      if (!skill || skill.command || running || name in wanted) {
        return
      }
      const on = !!skill.disabled
      setWanted(current => ({ ...current, [name]: on }))
      void run(`${on ? 'enable' : 'disable'} ${name}`).finally(() =>
        setWanted(({ [name]: _, ...rest }) => rest)
      )
    },
    [data, running, wanted, run]
  )

  const reload = useCallback(() => {
    if (running || reloading) {
      return
    }
    setReloading(true)
    void run('reload').finally(() => setReloading(false))
  }, [running, reloading, run])

  const groups = useMemo(() => {
    const problems = data?.problems ?? []
    const tokens = (count: number) =>
      count < 20
        ? t('skills.fewTokens')
        : t('skills.tokens', {
            tokens: format.number(
              count < 1000 ? Math.round(count / 10) * 10 : count,
              {
                notation: 'compact',
                maximumFractionDigits: 1,
              }
            ),
          })
    const byId = new Map<string, PwCodeSkillRow[]>()
    for (const skill of data?.skills ?? []) {
      if (!matches(skill, query)) {
        continue
      }
      const id = groupOf(skill)
      const rows = byId.get(id) ?? []
      rows.push(rowOf(skill, problems, wanted, t, tokens))
      byId.set(id, rows)
    }
    return [...byId.entries()]
      .sort(([a], [b]) => groupRank(a) - groupRank(b))
      .map(([id, rows]) => ({
        id,
        label: t('skills.group', { group: sourceKey(id), name: id }),
        rows,
      }))
  }, [data, query, wanted, t, format])

  const loose = (data?.problems ?? []).filter(
    p => !(data?.skills ?? []).some(skill => ownsProblem(skill, p))
  )
  const listed = (data?.skills ?? []).length > 0
  return {
    title: t('skills.title'),
    description: t('skills.description', { machine: machineName }),
    loading: open && !data && isLoading,
    error,
    query,
    setQuery,
    searchLabel: t('skills.search'),
    groups,
    problems:
      loose.length > 0
        ? { title: t('skills.problems', { count: loose.length }), items: loose }
        : null,
    empty: !data
      ? null
      : !listed
        ? t('skills.empty')
        : groups.length === 0
          ? t('skills.noMatch', { query: query.trim() })
          : null,
    note,
    refusal,
    locked: running ? t('skills.locked') : null,
    reloadLabel: t('skills.reload'),
    reloading,
    toggle,
    reload,
  }
}
