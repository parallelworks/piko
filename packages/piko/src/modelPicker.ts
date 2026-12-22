import type { BoundSetting } from '@parallelworks/ui/ai/headless'
import type { Schemas } from './apiClient'
import { billsAllocation } from './allocations'
import type { PwCodePaletteOption } from './command'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  modelLabel,
  shorthandPrefix,
  useAntigravityCatalog,
  useModelCatalog,
} from './models'

type PlatformModel = Pick<
  Schemas['ModelEntry'],
  'id' | 'name' | 'provider' | 'provider_name' | 'provider_owner' | 'manual'
> &
  Partial<Pick<Schemas['ModelEntry'], 'tool_calling_mode'>>
type ProviderIssue = Pick<
  Schemas['ProviderIssue'],
  'provider_name' | 'provider_owner' | 'status'
>

/** The platform's models as a model picker reads them. */
export interface PwCodePlatformModelList {
  models: readonly PlatformModel[]
  providerIssues: readonly ProviderIssue[]
  isLoading: boolean
  /** Set when the list failed to load. */
  error: unknown
  /** Asks for the list again. */
  refresh: () => void
}

export interface PwCodeModelChoice {
  value: string
  label: string
  /** Under the label, so a long name's truncation can't hide it. */
  description?: string | undefined
  disabled?: boolean
  chatOnly?: boolean
}

export interface PwCodeModelGroup {
  label: string
  description?: string | undefined
  items: PwCodeModelChoice[]
}

/** A model picker's entries: its groups, then the choice that reads the
 *  lists again. */
export type PwCodeModelEntry = PwCodeModelGroup | PwCodeModelChoice

/** The issue that keeps a model's connection from serving it, if any. */
export function providerIssueOf<I extends ProviderIssue>(
  issues: readonly I[],
  model: Pick<PlatformModel, 'provider_name' | 'provider_owner'>
): I | undefined {
  if (!model.provider_name) {
    return undefined
  }
  return issues.find(
    issue =>
      issue.provider_name === model.provider_name &&
      (issue.provider_owner ?? '') === (model.provider_owner ?? '')
  )
}

type PickerWords = PwCodeTranslator<'agentTranscript'>

function groupDescription(
  model: PlatformModel,
  issue: ProviderIssue | undefined,
  reader: string,
  t: PickerWords
): string | undefined {
  const owner = model.provider_owner
  const shared =
    owner && owner !== 'org' && owner !== reader
      ? t('modelPicker.sharedBy', { owner })
      : ''
  const problem = issue
    ? issue.status === 'unauthorized'
      ? t('providerIssue.keyRejected')
      : t('providerIssue.unreachable')
    : ''
  return [shared, problem].filter(Boolean).join(' · ') || undefined
}

/** The platform's models grouped by provider, the id's prefix. A connection
 *  that cannot serve its models leaves them listed, disabled, and its group
 *  says why; models another user shares name them, and a model its owner
 *  added by name says so, since nothing checked that the provider serves it. */
export function modelGroups(
  models: readonly PlatformModel[],
  issues: readonly ProviderIssue[],
  reader: string,
  t: PickerWords
): PwCodeModelGroup[] {
  const groups = new Map<string, PwCodeModelGroup>()
  for (const model of models) {
    const key = model.id.split('/')[0] ?? model.provider ?? ''
    const issue = providerIssueOf(issues, model)
    let group = groups.get(key)
    if (!group) {
      group = {
        label: model.provider || key,
        description: groupDescription(model, issue, reader, t),
        items: [],
      }
      groups.set(key, group)
    }
    group.items = [
      ...group.items,
      {
        value: model.id,
        label: modelLabel(model.id, model.name),
        ...(model.manual && { description: t('modelPicker.addedByName') }),
        ...(model.tool_calling_mode === 'none' && { chatOnly: true }),
        disabled: !!issue,
      },
    ]
  }
  return [...groups.values()]
}

/** Why the platform offers no model: still loading, failed, or none. */
export function platformModelStatus(
  list: Pick<PwCodePlatformModelList, 'isLoading' | 'error'>,
  t: PickerWords
): string {
  if (list.error) {
    return t('modelPicker.failed')
  }
  return list.isLoading ? t('modelPicker.loading') : t('modelPicker.none')
}

const ACCOUNTS_CHOICE = 'claude-code-accounts'
const REFRESH_CHOICE = 'refresh'

interface ModelCompletion {
  /** Each name is the full invocation without its slash, for the palette to insert. */
  matches: PwCodePaletteOption[]
  loading: boolean
  /** Enter sends the draft as typed unless the reader moved to a match. */
  submitTyped: boolean
}

function matchesModel(
  { value, label, disabled }: PwCodeModelChoice,
  query: string
): boolean {
  return (
    !disabled &&
    value !== ACCOUNTS_CHOICE &&
    (value.toLowerCase().includes(query) || label.toLowerCase().includes(query))
  )
}

function completeModelCommand(
  input: string,
  groups: readonly PwCodeModelGroup[],
  loading: boolean,
  shorthandOf: string | undefined,
  toolsDisabled: boolean
): ModelCompletion | undefined {
  const typed = /^\/model[ \t]([^\r\n]*)$/.exec(input)?.[1]?.trim()
  if (typed === undefined) {
    return undefined
  }
  const query = typed.toLowerCase()
  const matches: PwCodePaletteOption[] = []
  const shorthand = !!shorthandOf && !/[\s/]/.test(typed)
  const exactID = shorthand ? `${shorthandOf}${typed}` : typed
  for (const group of groups) {
    for (const item of group.items) {
      if ((item.chatOnly && !toolsDisabled) || !matchesModel(item, query)) {
        continue
      }
      // Tab has already filled the ID and left a space after it.
      if (item.value === typed && /[ \t]$/.test(input)) {
        return undefined
      }
      const match = { name: `model ${item.value}`, description: item.label }
      if (item.value === exactID) {
        matches.unshift(match)
      } else {
        matches.push(match)
      }
    }
  }
  // Qualified IDs, and Claude and Antigravity shorthand, can be valid even if unlisted.
  const submitTyped =
    !typed || shorthand || typed.includes('/') || !matches.length
  return { matches, loading, submitTyped }
}

export interface PwCodeModelPicker {
  entries: PwCodeModelEntry[]
  /** Inline choices for a `/model ` draft; undefined outside an active query. */
  completeCommand: (input: string) => ModelCompletion | undefined
  /** The chosen model's name, or what asks for one. */
  label: string
  /** Call as the picker or its inline choices open to request the machine's Claude and Antigravity models. */
  opened: () => void
  /** Picks a choice from `entries`. */
  pick: (value: string) => void
  /** The allocation the model bills, remembered with it as it is picked;
   *  null for a model that bills none, such as a Claude one. */
  allocation: BoundSetting | null
}

/** One picker for the platform's models and the machine's Claude and
 *  Antigravity ones. A model picked is remembered with the allocation it
 *  bills; the Claude accounts choice opens them instead, and the refresh
 *  choice reads every list again. Which model and allocation stand before a
 *  pick is the host's. */
export function useModelPicker(
  api: Pick<PwCodeApi, 'useClaudeModels' | 'useAntigravityModels'>,
  {
    machine,
    sessionId,
    claudeReady,
    canStart,
    account,
    open,
    model,
    toolsDisabled = false,
    allocation,
    platform,
    reader,
    names,
    errorMessage,
    remember,
    onAccounts,
  }: {
    machine: string
    sessionId?: string | undefined
    /** Claude Code is installed on the machine and its owner allows it. */
    claudeReady: boolean
    /** A session can start on the machine. */
    canStart: boolean
    account: string | undefined
    /** The picker is showing. */
    open: boolean
    model: BoundSetting
    toolsDisabled?: boolean | undefined
    allocation: BoundSetting
    /** The host's list, such as its chat's, or `usePlatformDefaults`'s `list`. */
    platform: PwCodePlatformModelList
    /** The reader's username, whose own shared models name no one. */
    reader: string
    /** Names the session gives its models, over the lists' own. */
    names?: Readonly<Record<string, string>> | undefined
    /** A failed request in the reader's language. */
    errorMessage: (error: unknown) => string
    remember: (model: string, allocation: string | null | undefined) => void
    /** Opens the machine's Claude Code accounts. */
    onAccounts: () => void
  }
): PwCodeModelPicker {
  const t = usePwCodeTranslations('agents')
  const words = usePwCodeTranslations('agentTranscript')
  const catalog = useModelCatalog(api, {
    machine,
    sessionId,
    claudeReady,
    canStart,
    model: model.value,
    account,
    open,
  })
  const antigravity = useAntigravityCatalog(api, {
    machine,
    canStart,
    model: model.value,
    open,
  })
  const groups = modelGroups(
    platform.models,
    platform.providerIssues,
    reader,
    words
  )
  if (platform.models.length === 0) {
    groups.push({
      label: t('claude.platformModels'),
      description: platformModelStatus(platform, words),
      items: [],
    })
  }
  const claudeModels = catalog.models
  if (claudeReady) {
    groups.push({
      label: t('claude.models'),
      description: catalog.error
        ? errorMessage(catalog.error)
        : catalog.isLoading
          ? t('claude.loadingModels')
          : undefined,
      items: [
        ...claudeModels.map(entry => ({
          value: entry.id,
          label: modelLabel(entry.id, entry.name),
        })),
        { value: ACCOUNTS_CHOICE, label: t('claude.accounts') },
      ],
    })
  }
  // A machine without the Antigravity CLI lists none, so the group shows only once it lists models or fails.
  if (antigravity.models.length > 0 || antigravity.error) {
    groups.push({
      label: t('antigravity.models'),
      description: antigravity.error
        ? errorMessage(antigravity.error)
        : antigravity.isLoading
          ? t('antigravity.loadingModels')
          : undefined,
      items: antigravity.models.map(entry => ({
        value: entry.id,
        label: modelLabel(entry.id, entry.name),
      })),
    })
  }
  const id = model.value ?? ''
  const listed =
    platform.models.find(m => m.id === model.value) ??
    claudeModels.find(m => m.id === model.value) ??
    antigravity.models.find(m => m.id === model.value)
  return {
    entries: [
      ...groups,
      { value: REFRESH_CHOICE, label: t('claude.refreshModels') },
    ],
    completeCommand: input =>
      model.disabled
        ? undefined
        : completeModelCommand(
            input,
            groups,
            platform.isLoading || catalog.isLoading || antigravity.isLoading,
            shorthandPrefix(model.value),
            toolsDisabled
          ),
    label:
      modelLabel(id, names?.[id] ?? listed?.name) ||
      words('modelPicker.select'),
    opened: () => {
      catalog.request()
      antigravity.request()
    },
    pick: value => {
      if (value === ACCOUNTS_CHOICE) {
        onAccounts()
      } else if (value === REFRESH_CHOICE) {
        catalog.refresh()
        antigravity.refresh()
        platform.refresh()
      } else if (value) {
        remember(value, allocation.value)
        model.onChange(value)
      }
    },
    allocation: !billsAllocation(model.value)
      ? null
      : {
          ...allocation,
          onChange: next => {
            if (model.value) {
              remember(model.value, next)
            }
            allocation.onChange(next)
          },
        },
  }
}
