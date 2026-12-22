import {
  type BoundSetting,
  DEFAULT_EFFORT,
  EFFORT_LEVELS,
  isEffortLevel,
  sanitizeLabel,
} from '@parallelworks/ui/ai/headless'
import { billsAllocation, type PwCodeAllocationChoice } from './allocations'
import type { Schemas } from './apiClient'
import type { PwCodePaletteOption, PwCodeSlashCommand } from './command'
import type { PwCodeModelPicker } from './modelPicker'

interface CommandMatch extends PwCodePaletteOption {
  current?: boolean
  /** Enter fills this invocation and continues with its next argument. */
  advance?: boolean
}

export interface CommandMatches {
  /** Each name is the full invocation without its slash. */
  matches: CommandMatch[]
  loading: boolean
  /** Enter sends the draft as typed unless the reader moved to a match. */
  submitTyped: boolean
}

export interface PwCodeCommandCompletion extends CommandMatches {
  command: string
  /** Pass a name only after explicit navigation. Tab without a match does nothing. */
  accept: (
    key: 'Tab' | 'Enter',
    movedTo?: string
  ) => { kind: 'fill' | 'submit'; text: string } | undefined
}

type Setting = Pick<BoundSetting, 'value' | 'disabled'>

interface SkillChoices {
  /** The session's skills status, not its palette, which omits disabled skills. */
  data?: Schemas['AgentSkills'] | undefined
  isLoading?: boolean
  disabled?: boolean
  /** Only a local host can change standing grants. Off by default. */
  allowTrust?: boolean
}

interface CommandSources {
  /** Only commands offered here take inline arguments. */
  commands: readonly PwCodeSlashCommand[] | null | undefined
  picker?: Pick<PwCodeModelPicker, 'completeCommand'>
  settings?: { model?: Setting; effort?: Setting; allocation?: Setting }
  /** `useModelAllocations` for the current model, undefined while loading. */
  allocations?: readonly PwCodeAllocationChoice[] | undefined
  skills?: SkillChoices
}

export function commandDraft(input: string) {
  const parts = /^\/([a-z]+)[ \t](.*)$/.exec(input)
  const command = parts?.[1]
  return command ? { command, args: parts[2]?.trimStart() ?? '' } : undefined
}

interface ArgumentChoice extends Omit<CommandMatch, 'name'> {
  value: string
}

function matchesArgument(
  prefix: string,
  { value, description }: ArgumentChoice,
  query: string
) {
  const lower = value.toLowerCase()
  if (prefix === 'skills') {
    return lower.startsWith(query)
  }
  return (
    lower.includes(query) ||
    (prefix === 'model' && description?.toLowerCase().includes(query))
  )
}

export function argumentMatches(
  prefix: string,
  args: string,
  choices: readonly ArgumentChoice[],
  { exact = args.trim(), loading = false, preserveTyped = false } = {}
): CommandMatches | undefined {
  const typed = args.trim()
  const query = typed.toLowerCase()
  const matches: CommandMatch[] = []
  for (const choice of choices) {
    if (!matchesArgument(prefix, choice, query)) {
      continue
    }
    const { value, ...fields } = choice
    // Never insert a different name than the one shown.
    if (!value || value.trim() !== value || sanitizeLabel(value) !== value) {
      continue
    }
    // Tab already filled the last argument and left a space after it.
    if (!fields.advance && value === typed && /[ \t]$/.test(args)) {
      return undefined
    }
    if (fields.description) {
      fields.description = sanitizeLabel(fields.description)
    }
    const match = { name: `${prefix} ${value}`, ...fields }
    if (value === exact) {
      matches.unshift(match)
    } else {
      matches.push(match)
    }
  }
  return {
    matches,
    loading,
    submitTyped: !typed || !matches.length || preserveTyped,
  }
}

function currentEffort(value: Setting['value']) {
  const level = value?.trim().toLowerCase() ?? ''
  if (level === 'none' || level === 'minimal') {
    return 'low'
  }
  return isEffortLevel(level) ? level : DEFAULT_EFFORT
}

function skillMatches(args: string, skills: SkillChoices) {
  const verbs = ['reload', 'enable', 'disable']
  if (skills.allowTrust) {
    verbs.push('trust', 'untrust')
  }
  const end = args.search(/[ \t]/)
  if (end < 0) {
    return argumentMatches(
      'skills',
      args,
      verbs.map(value => ({ value, advance: value !== 'reload' }))
    )
  }
  const verb = args.slice(0, end)
  if (verb === 'reload' || !verbs.includes(verb)) {
    return undefined
  }
  const choices = (skills.data?.skills ?? [])
    .filter(skill => {
      switch (verb) {
        case 'enable':
          return !skill.command && skill.disabled
        case 'disable':
          return !skill.command && !skill.disabled
        case 'trust':
          return skill.trust === 'required'
        case 'untrust':
          return skill.trust === 'saved'
        default:
          return false
      }
    })
    .map(skill => ({ value: skill.name, description: skill.description }))
  // Never turn a partial name into a change, even with a single match.
  return argumentMatches(`skills ${verb}`, args.slice(verb.length), choices, {
    loading: !!skills.isLoading,
    preserveTyped: true,
  })
}

function commandMatches(
  input: string,
  command: string,
  args: string,
  { picker, settings, allocations, skills }: CommandSources
): CommandMatches | undefined {
  switch (command) {
    case 'model':
      return picker?.completeCommand(input)
    case 'effort': {
      if (!settings?.effort || settings.effort.disabled) {
        return undefined
      }
      const current = currentEffort(settings.effort.value)
      return argumentMatches(
        command,
        args,
        EFFORT_LEVELS.map(value => ({ value, current: value === current }))
      )
    }
    case 'allocation': {
      if (
        !settings?.allocation ||
        settings.allocation.disabled ||
        !billsAllocation(settings.model?.value)
      ) {
        return undefined
      }
      const current = settings.allocation.value
      const choices = (allocations ?? [])
        .filter(choice => !choice.disabled)
        .map(({ value, description }) => ({
          value,
          description,
          current: value === current,
        }))
      return argumentMatches(command, args, choices, {
        loading: !allocations,
        preserveTyped: true,
      })
    }
    case 'skills':
      return skills && !skills.disabled ? skillMatches(args, skills) : undefined
    default:
      return undefined
  }
}

/** Inline arguments at the end of a single-line draft, from the lists already at hand. */
export function completeCommand(
  input: string,
  sources: CommandSources
): PwCodeCommandCompletion | undefined {
  const draft = commandDraft(input)
  if (!draft || !sources.commands?.some(c => c.name === draft.command)) {
    return undefined
  }
  const { command, args } = draft
  const result = commandMatches(input, command, args, sources)
  if (!result) {
    return undefined
  }
  return {
    command,
    ...result,
    accept: (key, movedTo) => {
      const match =
        movedTo === undefined
          ? result.matches[0]
          : result.matches.find(m => m.name === movedTo)
      if (
        key === 'Enter' &&
        (!match || (movedTo === undefined && result.submitTyped))
      ) {
        return { kind: 'submit', text: input }
      }
      if (!match) {
        return undefined
      }
      return key === 'Tab' || match.advance
        ? { kind: 'fill', text: `/${match.name} ` }
        : { kind: 'submit', text: `/${match.name}` }
    },
  }
}
