import { sanitizeLabel } from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { useEffect, useRef } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { ClaudeAccount } from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { providerIssueOf } from './modelPicker'
import { isClaudeModel } from './models'
import { limitItems, useClaudeAccountUsage, useUsageReset } from './usageLimits'

type PlanModel = Pick<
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

/** A connection of the reader's own whose provider reports usage, such as a
 *  Codex or GitHub Copilot subscription. */
export interface PersonalPlan {
  owner: string
  /** The connection's name in the platform's routes. */
  name: string
  /** The platform's provider type, such as `codex`. */
  kind: string
  /** The name the reader gave the connection. */
  displayName: string
  /** The connection's name, led by the product's where it leaves that out. */
  title: string
  /** The model a switch to the plan picks. */
  model: string
  modelName: string
  /** The session runs on this plan. */
  selected: boolean
  /** Why the connection can't serve its models, such as `unauthorized`. */
  issue: string | undefined
}

function planTitle(kind: string, displayName: string): string {
  const product = PRODUCTS[kind] ?? ''
  return displayName.toLowerCase().includes(product.toLowerCase())
    ? displayName
    : `${product} · ${displayName}`
}

const modelSuffix = (id: string) => id.slice(id.indexOf('/') + 1)

/** The reader's own connections that report usage, one plan for each. Each
 *  picks the session's model when it runs on that plan, else a model of the
 *  same name, so a switch keeps the model where it can, else the first offered. */
export function personalPlans(
  models: readonly PlanModel[],
  reader: string,
  current: string | null | undefined,
  issues: readonly ProviderIssue[] = []
): PersonalPlan[] {
  const plans = new Map<string, PersonalPlan>()
  for (const m of models) {
    const { provider_name: name, provider_type: kind = '' } = m
    if (
      !reader ||
      !name ||
      !m.id ||
      m.provider_owner !== reader ||
      !m.supports_usage
    ) {
      continue
    }
    const previous = plans.get(name)
    const keeps =
      !!current &&
      (m.id === current || modelSuffix(m.id) === modelSuffix(current))
    if (previous && (previous.selected || !keeps)) {
      continue
    }
    const displayName = m.provider || name
    plans.set(name, {
      owner: reader,
      name,
      kind,
      displayName,
      title: planTitle(kind, displayName),
      model: m.id,
      // The platform's name for a model repeats the connection's.
      modelName: modelSuffix(m.id),
      selected: m.id === current,
      issue: providerIssueOf(issues, m)?.status,
    })
  }
  return [...plans.values()]
}

/** One of a plan's usage limits, as a row or the composer's chip shows it. */
export interface PwCodePlanLimit {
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

export interface PwCodePlanUsage {
  /** Shown in place of the limits: loading, failed, signed out or none reported. */
  status: string | null
  limits: PwCodePlanLimit[]
  /** The limit nearest running out, of those that last an hour or more: a
   *  shorter one fills and clears while a turn runs. */
  highest: PwCodePlanLimit | null
  /** The provider's name for the subscription, such as plus. */
  tier: string | null
}

function highestOf(limits: PwCodePlanLimit[]): PwCodePlanLimit | null {
  let highest: PwCodePlanLimit | null = null
  for (const limit of limits) {
    if (limit.used !== null && limit.used > (highest?.used ?? -1)) {
      highest = limit
    }
  }
  return highest ?? limits.find(l => l.reading) ?? null
}

function planUsage(
  status: string | null,
  limits: PwCodePlanLimit[],
  tier: string | null = null,
  lasting = limits
): PwCodePlanUsage {
  return {
    status,
    limits: status ? [] : limits,
    highest: status ? null : highestOf(lasting),
    tier,
  }
}

/** A Claude Code account's usage, worded as any other plan's. */
export function useClaudePlanLimits(
  account: ClaudeAccount,
  loaded: boolean
): PwCodePlanUsage {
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
  return planUsage(usage.status, limits, account.plan || null)
}

/** The usage of the Claude Code account a composer runs on, from the
 *  machine's accounts, which a minute's polling reads from the daemon's cache. */
export function useClaudePlanUsage(
  api: Pick<PwCodeApi, 'useClaudeAccounts'>,
  machine: string,
  account: string | null | undefined,
  enabled: boolean
): PwCodePlanUsage & {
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
    ...useClaudePlanLimits(found, catalog.loadedUsage),
    accountLabel: found.displayName || name,
  }
}

function limitName(id: string): string {
  const name = id.replaceAll('_', ' ').replaceAll('-', ' ').trim()
  return name.charAt(0).toUpperCase() + name.slice(1)
}

/** Reads a plan's usage again each time `version` changes. */
function useRevalidate(version: number, revalidate: () => unknown) {
  const last = useRef(version)
  useEffect(() => {
    if (last.current !== version) {
      last.current = version
      void revalidate()
    }
  }, [version, revalidate])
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

/** A connected plan's usage, read again while shown and whenever `refresh`
 *  changes. */
export function useProviderPlanUsage(
  api: Pick<PwCodeApi, 'usePersonalPlanUsage'>,
  plan: PersonalPlan | undefined,
  organization: string,
  refresh = 0
): PwCodePlanUsage {
  const t = usePwCodeTranslations('agents')
  const words = usePwCodeTranslations('agentTranscript')
  const format = useFormatter()
  const reset = useUsageReset()
  const { data, error, isLoading, mutate } = api.usePersonalPlanUsage(
    plan?.owner ?? '',
    plan?.name ?? '',
    !!plan && !plan.issue,
    organization
  )
  useRevalidate(refresh, mutate)
  if (!plan) {
    return planUsage(null, [])
  }
  if (plan.issue) {
    return planUsage(
      plan.issue === 'unauthorized'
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
  const limits = items.map((item, index): PwCodePlanLimit => {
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
      ...(plan.kind === 'github-copilot'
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
  return planUsage(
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

/** The chip under a composer that runs on a personal plan. */
export interface PwCodePlanChip {
  /** On the chip: the account's name, or the one the reader gave the connection. */
  name: string
  /** How much of the limit nearest running out is used; null when unknown. */
  reading: string | null
  /** How near that limit is, for the chip's color. */
  tone: 'normal' | 'warning' | 'danger'
  /** The chip's accessible name and tooltip: the plan, then that limit. */
  label: string
  /** It can open the plans: a Claude Code account needs the machine it is on. */
  available: boolean
}

function chipTone(used: number | null): PwCodePlanChip['tone'] {
  if (used === null) {
    return 'normal'
  }
  return used >= 100 ? 'danger' : used >= 80 ? 'warning' : 'normal'
}

/** The composer's chip for the plan its model runs on: a Claude Code account
 *  or a connection of the reader's own. Null on any other model. */
export function usePlanChip(
  api: Pick<PwCodeApi, 'useClaudeAccounts' | 'usePersonalPlanUsage'>,
  {
    machine,
    model,
    account,
    plans,
    organization,
    claudeReady,
  }: {
    machine: string
    model: string | null | undefined
    account: string | null | undefined
    plans: readonly PersonalPlan[]
    organization: string
    /** Claude Code runs on the machine, so its accounts can be read. */
    claudeReady: boolean
  }
): PwCodePlanChip | null {
  const t = usePwCodeTranslations('agents')
  const claude = isClaudeModel(model)
  const plan = claude ? undefined : plans.find(p => p.selected)
  const claudeUsage = useClaudePlanUsage(
    api,
    machine,
    account,
    claude && claudeReady
  )
  const providerUsage = useProviderPlanUsage(api, plan, organization)
  if (!claude && !plan) {
    return null
  }
  const name = plan ? plan.displayName : claudeUsage.accountLabel
  const title = plan
    ? plan.title
    : t('plans.plan', { provider: CLAUDE_CODE, name })
  const { highest } = plan ? providerUsage : claudeUsage
  const usage = highest
    ? [highest.label, highest.reading, highest.reset]
        .filter(Boolean)
        .join(' · ')
    : ''
  return {
    name,
    reading: highest?.reading || null,
    tone: chipTone(highest?.used ?? null),
    label: usage ? t('plans.chip', { plan: title, usage }) : title,
    available: !!plan || !!machine,
  }
}
