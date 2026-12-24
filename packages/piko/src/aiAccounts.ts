import { isOrgModel, sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { ClaudeAccount } from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { providerIssueOf } from './modelPicker'
import { isClaudeModel } from './models'
import { limitItems, useClaudeAccountUsage, useUsageReset } from './usageLimits'

type ConnectionModel = Pick<
  Schemas['ModelEntry'],
  | 'id'
  | 'provider'
  | 'provider_name'
  | 'provider_owner'
  | 'provider_type'
  | 'supports_usage'
>
type ProviderIssue = Pick<
  Schemas['ProviderIssue'],
  'provider_name' | 'provider_owner' | 'status'
>

/** The products a connection's own name may leave out. A provider without one
 *  here goes by the connection's name alone. */
const PRODUCTS: Readonly<Record<string, string>> = {
  codex: 'Codex',
  'github-copilot': 'GitHub Copilot',
  zai: 'Z.ai Coding Plan',
}

export const CLAUDE_CODE = 'Claude Code'

/** A connection of the reader's own, or one their organization shares, whose
 *  provider reports usage, such as a Codex or GitHub Copilot subscription. */
export interface AiConnection {
  /** The reader's username; null for one their organization shares, whose
   *  models bill an allocation. */
  owner: string | null
  /** The connection's name in the platform's routes. */
  name: string
  /** The platform's provider type, such as `codex`. */
  kind: string
  /** The name the connection was given. */
  displayName: string
  /** The connection's name, led by the product's where it leaves that out. */
  title: string
  /** The model a switch to the connection picks. */
  model: string
  modelName: string
  /** The session runs on this connection. */
  selected: boolean
  /** Why the connection can't serve its models, such as `unauthorized`. */
  issue: string | undefined
}

function connectionTitle(kind: string, displayName: string): string {
  const product = PRODUCTS[kind] ?? ''
  return displayName.toLowerCase().includes(product.toLowerCase())
    ? displayName
    : `${product} · ${displayName}`
}

const modelSuffix = (id: string) => id.slice(id.indexOf('/') + 1)

/** The connections that report usage: the reader's own, then those their
 *  organization shares. Each picks the session's model when it runs on that
 *  connection, else a model of the same name, so a switch keeps the model
 *  where it can, else the first offered. */
export function aiConnections(
  models: readonly ConnectionModel[],
  reader: string,
  current: string | null | undefined,
  issues: readonly ProviderIssue[] = []
): AiConnection[] {
  const connections = new Map<string, AiConnection>()
  for (const m of models) {
    const { provider_name: name, provider_type: kind = '' } = m
    const shared = !m.provider_owner && isOrgModel(m.id)
    if (
      !reader ||
      !name ||
      !m.id ||
      !(shared || m.provider_owner === reader) ||
      !m.supports_usage
    ) {
      continue
    }
    // The reader and their organization can each have one by the same name.
    const key = `${shared ? 'org' : 'own'}:${name}`
    const previous = connections.get(key)
    const keeps =
      !!current &&
      (m.id === current || modelSuffix(m.id) === modelSuffix(current))
    if (previous && (previous.selected || !keeps)) {
      continue
    }
    const displayName = m.provider || name
    connections.set(key, {
      owner: shared ? null : reader,
      name,
      kind,
      displayName,
      title: connectionTitle(kind, displayName),
      model: m.id,
      // The platform's name for a model repeats the connection's.
      modelName: modelSuffix(m.id),
      selected: m.id === current,
      issue: providerIssueOf(issues, m)?.status,
    })
  }
  const all = [...connections.values()]
  return [
    ...all.filter(c => c.owner !== null),
    ...all.filter(c => c.owner === null),
  ]
}

/** One of an account's usage limits, as a row or the composer's chip shows it. */
export interface PwCodeAiAccountLimit {
  id: string
  /** Its name, such as "5-hour limit". */
  label: string
  /** How much is used, such as "42%" or "120 of 300"; empty when unreported. */
  reading: string
  /** The percent used, for a meter; null when the limit isn't a share. */
  used: number | null
  /** When it resets, short enough for a narrow cell. */
  reset: string | null
  /** When it resets, in full. */
  resetTitle: string | null
}

export interface PwCodeAiAccountUsage {
  /** Shown in place of the limits: loading, failed, signed out or none reported. */
  status: string | null
  limits: PwCodeAiAccountLimit[]
  /** The limit nearest running out, of those that last an hour or more: a
   *  shorter one fills and clears while a turn runs. */
  highest: PwCodeAiAccountLimit | null
  /** The provider's name for the subscription, such as plus. */
  tier: string | null
}

function highestOf(
  limits: PwCodeAiAccountLimit[]
): PwCodeAiAccountLimit | null {
  let highest: PwCodeAiAccountLimit | null = null
  for (const limit of limits) {
    if (limit.used !== null && limit.used > (highest?.used ?? -1)) {
      highest = limit
    }
  }
  return highest ?? limits.find(l => l.reading) ?? null
}

function accountUsage(
  status: string | null,
  limits: PwCodeAiAccountLimit[],
  tier: string | null = null,
  lasting = limits
): PwCodeAiAccountUsage {
  return {
    status,
    limits: status ? [] : limits,
    highest: status ? null : highestOf(lasting),
    tier,
  }
}

/** A Claude Code account's usage, worded as a connection's is. */
export function useClaudeAccountLimits(
  account: ClaudeAccount,
  loaded: boolean
): PwCodeAiAccountUsage {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const usage = useClaudeAccountUsage(account, loaded)
  const limits = usage.limits.map(limit => {
    const used =
      typeof limit.used === 'number'
        ? Math.min(100, Math.max(0, limit.used))
        : null
    return {
      id: limit.window,
      label:
        limit.window === 'week'
          ? t('statusPanel.limit', { unit: 'week', count: '' })
          : t('statusPanel.limit', { unit: 'hour', count: format.number(5) }),
      reading:
        used === null
          ? ''
          : format.number(used / 100, {
              style: 'percent',
              maximumFractionDigits: 1,
            }),
      used,
      reset: limit.reset?.shortCountdown ?? null,
      resetTitle: limit.reset?.at ?? null,
    }
  })
  return accountUsage(usage.status, limits, account.plan || null)
}

/** The usage of the Claude Code account a composer runs on, from the
 *  machine's accounts, which a minute's polling reads from the daemon's cache. */
function useMachineClaudeLimits(
  api: Pick<PwCodeApi, 'useClaudeAccounts'>,
  machine: string,
  account: string | null | undefined,
  enabled: boolean
): PwCodeAiAccountUsage & {
  /** The account's name, as the reader renamed it. */
  accountLabel: string
} {
  // The machine's accounts rather than the session's: reading those can take the session in.
  const catalog = api.useClaudeAccounts(
    machine,
    undefined,
    enabled && !!machine,
    false,
    true
  )
  const name = account || 'default'
  const found = catalog.accounts.find(a => a.name === name) ?? { name }
  return {
    ...useClaudeAccountLimits(found, catalog.loadedUsage),
    accountLabel: found.displayName || name,
  }
}

function limitName(id: string): string {
  const name = id.replaceAll('_', ' ').replaceAll('-', ' ').trim()
  return name.charAt(0).toUpperCase() + name.slice(1)
}

type Formatter = ReturnType<typeof useFormatter>
type Reset = { reset: string | null; resetTitle: string | null }

// Copilot gives the calendar day a quota renews, sent as noon UTC, not an instant.
function calendarReset(
  at: string | undefined,
  format: Formatter,
  t: PwCodeTranslator<'agents'>
): Reset {
  const day = at ? DateTime.fromISO(at, { zone: 'utc' }) : null
  if (!day?.isValid) {
    return { reset: null, resetTitle: null }
  }
  const date = format.dateTime(day.toJSDate(), {
    timeZone: 'UTC',
    month: 'short',
    day: 'numeric',
  })
  return { reset: date, resetTitle: t('claude.resets', { time: date }) }
}

const isLasting = (limit: { windowMinutes?: number } | undefined) =>
  !limit?.windowMinutes || limit.windowMinutes >= 60

/** A connection's usage, read again while shown. */
export function useAiConnectionLimits(
  api: Pick<PwCodeApi, 'useAiConnectionUsage'>,
  connection: AiConnection | undefined,
  organization: string
): PwCodeAiAccountUsage {
  const t = usePwCodeTranslations('agents')
  const words = usePwCodeTranslations('agentTranscript')
  const format = useFormatter()
  const reset = useUsageReset()
  const { data, error, isLoading } = api.useAiConnectionUsage(
    connection ? connection.owner : '',
    connection?.name ?? '',
    !!connection && !connection.issue,
    organization
  )
  if (!connection) {
    return accountUsage(null, [])
  }
  if (connection.issue) {
    return accountUsage(
      connection.issue === 'unauthorized'
        ? words('providerIssue.keyRejected')
        : words('providerIssue.unreachable'),
      []
    )
  }
  const reported = data?.limits ?? []
  const items = limitItems(
    reported.map(({ unit, ...l }) =>
      unit ? l : { ...l, name: limitName(l.id) }
    ),
    { t, format, reset }
  )
  const limits = items.map((item, index): PwCodeAiAccountLimit => {
    const { resetsAt: at, unit } = reported[index] ?? {}
    const when = reset(at)
    return {
      id: item.id,
      // What it counts comes first, as a narrow cell cuts the end: a provider can limit requests and tokens alike.
      label: unit
        ? t('statusPanel.qualifiedLimit', {
            limit: sanitizeLabel(limitName(unit)),
            qualifier: item.label,
          })
        : item.label,
      reading: item.value,
      used: item.used,
      ...(connection.kind === 'github-copilot'
        ? calendarReset(at, format, t)
        : {
            reset: when?.shortCountdown ?? null,
            resetTitle: when?.at ?? null,
          }),
    }
  })
  const status =
    error || !organization
      ? t('claude.usageUnavailable')
      : usageStatus(!isLoading && !!data, limits.length, t)
  return accountUsage(
    status,
    limits,
    data?.plan || null,
    limits.filter((_, index) => isLasting(reported[index]))
  )
}

function usageStatus(
  loaded: boolean,
  reported: number,
  t: PwCodeTranslator<'agents'>
): string | null {
  if (!loaded) {
    return t('claude.loadingUsage')
  }
  return reported === 0 ? t('statusPanel.noneReported') : null
}

/** The chip under a composer that runs on one of the AI accounts. */
export interface PwCodeAiAccountChip {
  /** On the chip: the account's name, or the one the connection was given. */
  name: string
  /** How much of the limit nearest running out is used; null when unknown. */
  reading: string | null
  /** How near that limit is, for the chip's color. */
  tone: 'normal' | 'warning' | 'danger'
  /** The chip's accessible name and tooltip: the account, then that limit. */
  label: string
  /** It can open the accounts: a Claude Code account needs the machine it is on. */
  available: boolean
}

function chipTone(used: number | null): PwCodeAiAccountChip['tone'] {
  if (used === null) {
    return 'normal'
  }
  return used >= 100 ? 'danger' : used >= 80 ? 'warning' : 'normal'
}

/** The composer's chip for the account its model runs on: a Claude Code account
 *  or a connection that reports usage, the reader's own or their organization's.
 *  Null on any other model. */
export function useAiAccountChip(
  api: Pick<PwCodeApi, 'useClaudeAccounts' | 'useAiConnectionUsage'>,
  {
    machine,
    model,
    account,
    connections,
    organization,
    claudeReady,
  }: {
    machine: string
    model: string | null | undefined
    account: string | null | undefined
    connections: readonly AiConnection[]
    organization: string
    /** Claude Code runs on the machine, so its accounts can be read. */
    claudeReady: boolean
  }
): PwCodeAiAccountChip | null {
  const t = usePwCodeTranslations('agents')
  const claude = isClaudeModel(model)
  const connection = claude ? undefined : connections.find(c => c.selected)
  const claudeUsage = useMachineClaudeLimits(
    api,
    machine,
    account,
    claude && claudeReady
  )
  const connectionUsage = useAiConnectionLimits(api, connection, organization)
  if (!claude && !connection) {
    return null
  }
  const name = connection ? connection.displayName : claudeUsage.accountLabel
  const title = connection
    ? connection.title
    : t('aiAccounts.account', { provider: CLAUDE_CODE, name })
  const { highest } = connection ? connectionUsage : claudeUsage
  const usage = highest
    ? [highest.label, highest.reading, highest.reset]
        .filter(Boolean)
        .join(' · ')
    : ''
  return {
    name,
    reading: highest?.reading || null,
    tone: chipTone(highest?.used ?? null),
    label: usage ? t('aiAccounts.chip', { account: title, usage }) : title,
    available: !!connection || !!machine,
  }
}
