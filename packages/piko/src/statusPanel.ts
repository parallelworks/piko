import {
  isEffortLevel,
  isNamedPermissionMode,
  sanitizeLabel,
  sanitizePanelText,
} from '@parallelworks/ui/ai/headless'
import { useClock } from '@parallelworks/ui/headless'
import { DateTime } from 'luxon'
import { useCallback, useMemo, useState } from 'react'
import useSWR, { unstable_serialize, useSWRConfig } from 'swr'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import { useUsageReset } from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import type { PwCodePanelTab } from './panels'
import { isoMillis } from './session'

type CommandOutput = Schemas['AgentCommandOutput']
type SessionUsage = Schemas['SessionUsage']

interface Answer {
  command: string
  answer: CommandOutput | null
  error: unknown
}

interface TabRead {
  answers: Answer[]
  at: number
  refreshing: boolean
  wait: number
}

/** A labelled value in a section. */
export interface PwCodeStatusItem {
  /** Stable across reads, whatever the reader's language. */
  id: string
  label: string
  value: string
  /** Set in a monospace face: what the machine wrote, such as an ID or a path. */
  mono: boolean
  /** The value as the machine sent it, for a copy button; null for none. */
  copy: string | null
  /** Warns, such as a failed MCP server or an effort the model doesn't apply. */
  warning: boolean
  /** How full it is, as a percent the value reads out; null for a plain value. */
  used: number | null
  /** Under the value, such as when a limit resets, with its full time. */
  detail: { text: string; title?: string } | null
}

export interface PwCodeStatusSection {
  id: 'session' | 'model' | 'activity' | 'cost' | 'claude' | 'provider'
  title: string
  items: PwCodeStatusItem[]
  /** Under the list, such as why its totals are partial. */
  notes: string[]
}

/** What a tab shows for one command: its answer laid out, its text from an older pw, or why it failed. */
export type PwCodeStatusBlock =
  | { command: string; kind: 'sections'; sections: PwCodeStatusSection[] }
  | { command: string; kind: 'text'; output: string; note: string | null }
  | { command: string; kind: 'error'; error: unknown }

interface PwCodeStatusPanel {
  title: string
  description: string
  tab: PwCodePanelTab
  tabs: { value: PwCodePanelTab; label: string }[]
  /** The shown tab's commands, in the order they run; null until they first land. */
  blocks: PwCodeStatusBlock[] | null
  /** When the provider observed usage, or when the tab's answers arrived. */
  updatedAt: string | number | null
  /** The machine is reading an answer again, and the tab will show the new read. */
  refreshing: boolean
  /** Asks again, reading the provider's usage anew rather than from the machine's cache. */
  refresh: () => Promise<void>
}

/** What each tab runs, as the terminal's Settings panel does, and the arguments its refresh sends. */
const TAB_COMMANDS: Record<
  PwCodePanelTab,
  readonly { name: string; refresh: string }[]
> = {
  status: [{ name: 'status', refresh: '' }],
  usage: [
    { name: 'cost', refresh: '' },
    { name: 'usage', refresh: 'refresh' },
  ],
}

const TABS: readonly PwCodePanelTab[] = ['status', 'usage']

const REFRESHING_POLL_MS = 1_000
const REFRESHING_POLL_MAX_MS = 8_000
const POLL_MS = 60_000

function tabRead(answers: Answer[], previous: TabRead | undefined): TabRead {
  const refreshing = answers.some(a => a.answer?.refreshing)
  const wait = refreshing
    ? previous?.refreshing
      ? Math.min(previous.wait * 2, REFRESHING_POLL_MAX_MS)
      : REFRESHING_POLL_MS
    : answers.some(a => !a.answer || a.answer.cached)
      ? POLL_MS
      : 0
  return { answers, refreshing, wait, at: DateTime.now().toMillis() }
}

/** The words and formats the sections are written in. */
interface Words {
  t: PwCodeTranslator<'agents'>
  format: ReturnType<typeof useFormatter>
  reset: ReturnType<typeof useUsageReset>
}

function item(
  id: string,
  label: string,
  value: string,
  more: Partial<Omit<PwCodeStatusItem, 'id' | 'label' | 'value'>> = {}
): PwCodeStatusItem {
  return {
    id,
    label,
    value,
    mono: false,
    copy: null,
    warning: false,
    used: null,
    detail: null,
    ...more,
  }
}

function percentOf(part: number, whole: number): number {
  return Math.min(100, Math.max(0, (part / whole) * 100))
}

function tokens({ t, format }: Words, count: number, estimated = false) {
  const value = format.number(count, {
    notation: 'compact',
    maximumFractionDigits: 1,
  })
  return estimated ? t('statusPanel.approx', { value }) : value
}

/** A fact named by the messages' `fact` select. */
function fact(
  w: Words,
  name: string,
  value: string,
  more: Parameters<typeof item>[3] = {}
): PwCodeStatusItem {
  return item(name, w.t('statusPanel.fact', { fact: name }), value, more)
}

function present(items: (PwCodeStatusItem | null)[]): PwCodeStatusItem[] {
  return items.filter((i): i is PwCodeStatusItem => i !== null)
}

function effortItem(
  r: Schemas['StatusReport'],
  w: Words
): PwCodeStatusItem | null {
  const { t } = w
  const word = (level: string) =>
    isEffortLevel(level) ? t(`effort.${level}`) : sanitizeLabel(level)
  if (!r.effort) {
    return null
  }
  if (!r.effortApplied) {
    return fact(
      w,
      'effort',
      t('statusPanel.effortNotApplied', { level: word(r.effort) }),
      { warning: true }
    )
  }
  return fact(
    w,
    'effort',
    r.effortApplied === r.effort
      ? word(r.effort)
      : t('statusPanel.effortRunsAs', {
          level: word(r.effort),
          applied: word(r.effortApplied),
        })
  )
}

function mcpItem(
  { mcpServers }: Schemas['StatusReport'],
  w: Words
): PwCodeStatusItem | null {
  const counts = (['connected', 'connecting', 'disabled', 'failed'] as const)
    .filter(state => (mcpServers[state] ?? 0) > 0)
    .map(state =>
      w.t('statusPanel.mcp', {
        state,
        count: w.format.number(mcpServers[state] ?? 0),
      })
    )
  return counts.length > 0
    ? fact(w, 'mcp', counts.join(' · '), {
        warning: (mcpServers.failed ?? 0) > 0,
      })
    : null
}

function contextItem(u: SessionUsage, w: Words): PwCodeStatusItem {
  const used = tokens(w, u.contextTokens, u.contextEstimated)
  if (!u.contextLimit) {
    return fact(w, 'context', used)
  }
  return fact(
    w,
    'context',
    w.t('statusPanel.ofTotal', {
      used,
      total: tokens(w, u.contextLimit, u.contextLimitEstimated),
    }),
    { used: percentOf(u.contextTokens, u.contextLimit) }
  )
}

function sandboxItem(sb: Schemas['ShellSandbox'], w: Words): PwCodeStatusItem {
  const { t } = w
  const method = t('statusPanel.sandbox.method', { method: sb.method ?? '' })
  switch (sb.state) {
    case 'on':
      return fact(w, 'sandbox', t('statusPanel.sandbox.on', { method }), {
        detail: {
          text: [
            t('statusPanel.sandbox.protects', { method: sb.method ?? '' }),
            t('statusPanel.sandbox.network', { network: sb.network ?? '' }),
            sb.sockets ? t('statusPanel.sandbox.sockets') : '',
          ]
            .filter(Boolean)
            .join(' '),
        },
      })
    case 'unavailable':
    case 'blocked':
      return fact(w, 'sandbox', t(`statusPanel.sandbox.${sb.state}`), {
        warning: true,
        detail: {
          text:
            sb.state === 'unavailable'
              ? t('statusPanel.sandbox.withoutSandbox', {
                  reason: sanitizeLabel(sb.reason ?? ''),
                })
              : sanitizeLabel(sb.reason ?? ''),
        },
      })
    default:
      return fact(
        w,
        'sandbox',
        t('statusPanel.sandbox.off', {
          off: sb.off ?? '',
          mode: isNamedPermissionMode(sb.mode)
            ? t(`permission.${sb.mode}`)
            : sanitizeLabel(sb.mode ?? ''),
        })
      )
  }
}

function sessionSection(
  r: Schemas['StatusReport'],
  w: Words
): PwCodeStatusSection {
  const copied = (name: string, value: string) =>
    fact(w, name, sanitizeLabel(value), { mono: true, copy: value })
  return {
    id: 'session',
    title: w.t('statusPanel.section', { section: 'session' }),
    items: present([
      r.name ? fact(w, 'name', sanitizeLabel(r.name)) : null,
      r.session ? copied('session', r.session) : null,
      copied('workspace', r.workspace),
      r.transcript ? copied('transcript', r.transcript) : null,
      r.platform
        ? fact(w, 'platform', sanitizeLabel(r.platform), { mono: true })
        : null,
      fact(
        w,
        'remote',
        w.t('statusPanel.remote', { state: r.remoteControl ? 'on' : 'off' })
      ),
      fact(w, 'version', sanitizeLabel(r.version), { mono: true }),
    ]),
    notes: [],
  }
}

function modelSection(
  r: Schemas['StatusReport'],
  w: Words
): PwCodeStatusSection {
  const mode = r.permissionMode
  return {
    id: 'model',
    title: w.t('statusPanel.section', { section: 'model' }),
    items: present([
      fact(w, 'model', sanitizeLabel(r.model), { mono: true }),
      r.claudeAccount
        ? fact(w, 'account', sanitizeLabel(r.claudeAccount))
        : null,
      effortItem(r, w),
      r.allocation
        ? fact(w, 'allocation', sanitizeLabel(r.allocation), { mono: true })
        : null,
      fact(
        w,
        'permissions',
        isNamedPermissionMode(mode)
          ? w.t(`permission.${mode}`)
          : sanitizeLabel(mode)
      ),
      sandboxItem(r.sandbox, w),
      mcpItem(r, w),
    ]),
    notes: [],
  }
}

function activitySection(
  r: Schemas['StatusReport'],
  w: Words
): PwCodeStatusSection {
  const u = r.usage
  return {
    id: 'activity',
    title: w.t('statusPanel.section', { section: 'activity' }),
    items: present([
      contextItem(u, w),
      fact(w, 'messages', w.format.number(r.messages)),
      fact(
        w,
        'tokens',
        w.t('statusPanel.tokens', {
          input: tokens(w, u.inputTokens, u.estimated),
          output: tokens(w, u.outputTokens, u.estimated),
        })
      ),
      r.backgroundCommands
        ? fact(w, 'background', w.format.number(r.backgroundCommands))
        : null,
    ]),
    notes: u.incomplete ? [w.t('statusPanel.incomplete')] : [],
  }
}

function costSection(u: SessionUsage, w: Words): PwCodeStatusSection {
  const { t, format } = w
  const input = tokens(w, u.inputTokens, u.estimated)
  return {
    id: 'cost',
    title: t('statusPanel.section', { section: 'cost' }),
    items: present([
      fact(
        w,
        'input',
        u.cachedTokens
          ? t('statusPanel.withCached', {
              tokens: input,
              cached: tokens(w, u.cachedTokens),
            })
          : input
      ),
      fact(w, 'output', tokens(w, u.outputTokens, u.estimated)),
      fact(w, 'turns', format.number(u.turns)),
      u.cost
        ? fact(
            w,
            'cost',
            format.number(u.cost, {
              style: 'currency',
              currency: 'USD',
              minimumFractionDigits: 2,
              maximumFractionDigits: 4,
            })
          )
        : null,
    ]),
    notes: [
      ...(u.incomplete ? [t('statusPanel.incomplete')] : []),
      ...(u.estimated ? [t('statusPanel.estimated')] : []),
    ],
  }
}

/** A window's limit, as "5-hour limit". */
function windowLimit(minutes: number, { t, format }: Words): string {
  const [unit, count] =
    minutes === 10_080
      ? ['week', 0]
      : minutes % 1440 === 0
        ? ['day', minutes / 1440]
        : minutes % 60 === 0
          ? ['hour', minutes / 60]
          : ['minute', minutes]
  return t('statusPanel.limit', { unit, count: format.number(count) })
}

/** A limit's name: piko's own for those it names, else its window, else the provider's. */
function limitLabel(l: Schemas['UsageLimit'], w: Words): string {
  const minutes = l.windowMinutes ?? 0
  const named = (unit: string) => w.t('statusPanel.limit', { unit, count: '' })
  const label =
    l.kind === 'extra_usage'
      ? named('extra')
      : l.kind === 'weekly_scoped'
        ? named('weeklyScoped')
        : minutes > 0
          ? windowLimit(minutes, w)
          : sanitizeLabel(l.name ?? '') || named('none')
  return l.model
    ? w.t('statusPanel.qualifiedLimit', {
        limit: label,
        qualifier: sanitizeLabel(l.model),
      })
    : label
}

/** How much of a limit is used, as it reads and as a percent for its meter. */
function limitReading(
  l: Schemas['UsageLimit'],
  { t, format }: Words
): [string, number | null] {
  const amount = (n: number) =>
    l.unit ? `${format.number(n)} ${sanitizeLabel(l.unit)}` : format.number(n)
  if (l.usedPercent !== undefined) {
    return [
      format.number(l.usedPercent / 100, {
        style: 'percent',
        maximumFractionDigits: 1,
      }),
      Math.min(100, Math.max(0, l.usedPercent)),
    ]
  }
  if (l.used !== undefined && l.limit) {
    return [
      t('statusPanel.ofTotal', {
        used: format.number(l.used),
        total: amount(l.limit),
      }),
      percentOf(l.used, l.limit),
    ]
  }
  if (l.remaining !== undefined) {
    return [t('statusPanel.left', { amount: amount(l.remaining) }), null]
  }
  return l.used !== undefined
    ? [t('statusPanel.used', { amount: amount(l.used) }), null]
    : ['', null]
}

/** A provider's limits, those that would share a label told apart by the provider's own names. */
function limitItems(
  limits: Schemas['UsageLimit'][],
  w: Words
): PwCodeStatusItem[] {
  const labels = limits.map(l => limitLabel(l, w))
  return limits.map((l, i) => {
    const label = labels[i] ?? ''
    const shared = labels.filter(other => other === label).length > 1
    const [value, used] = limitReading(l, w)
    const reset = w.reset(l.resetsAt)
    return item(
      `limit-${l.id}`,
      shared && l.name
        ? w.t('statusPanel.qualifiedLimit', {
            limit: label,
            qualifier: sanitizeLabel(l.name),
          })
        : label,
      value,
      {
        used,
        detail: reset ? { text: reset.countdown, title: reset.at } : null,
      }
    )
  })
}

function usageSection(
  u: Schemas['ProviderUsage'],
  w: Words
): PwCodeStatusSection {
  const claude = !!u.account
  const limits = limitItems(u.limits ?? [], w)
  const none = fact(
    w,
    'limits',
    w.t(
      claude
        ? 'statusPanel.noLimits'
        : u.provider
          ? 'statusPanel.noneReported'
          : 'statusPanel.noProvider'
    )
  )
  return {
    id: claude ? 'claude' : 'provider',
    title: w.t('statusPanel.section', {
      section: claude ? 'claude' : 'provider',
    }),
    items: present([
      u.account ? fact(w, 'account', sanitizeLabel(u.account)) : null,
      u.provider
        ? fact(w, 'provider', sanitizeLabel(u.provider), { mono: true })
        : null,
      u.plan ? fact(w, 'plan', sanitizeLabel(u.plan)) : null,
      ...(limits.length > 0 ? limits : [none]),
    ]),
    notes: [],
  }
}

function blockOf(a: Answer, w: Words): PwCodeStatusBlock {
  const { command, answer } = a
  if (!answer) {
    return { command, kind: 'error', error: a.error }
  }
  const sections = answer.status
    ? [
        sessionSection(answer.status, w),
        modelSection(answer.status, w),
        activitySection(answer.status, w),
      ]
    : answer.cost
      ? [costSection(answer.cost, w)]
      : answer.usage
        ? [usageSection(answer.usage, w)]
        : null
  return sections
    ? { command, kind: 'sections', sections }
    : {
        command,
        kind: 'text',
        output: sanitizePanelText(answer.output),
        note: answer.note ? sanitizeLabel(answer.note) : null,
      }
}

/** The session's /status, or its /cost then /usage, on tabs kept current while they show, as the terminal's Settings panel does. */
export function useStatusPanel(
  api: Pick<PwCodeApi, 'runCommand'>,
  {
    machine,
    sessionId,
    open,
    tab: asked = 'status',
  }: {
    machine: string
    sessionId: string
    open: boolean
    tab: PwCodePanelTab | undefined
  }
): PwCodeStatusPanel {
  const t = usePwCodeTranslations('agents')
  // The host drops its tab on close; the drawer keeps showing it while it slides away.
  const [tab, setTab] = useState(asked)
  if (open && asked !== tab) {
    setTab(asked)
  }
  const format = useFormatter()
  const reset = useUsageReset()
  const { cache } = useSWRConfig()
  const key = open ? ['pw-code-status-panel', machine, sessionId, tab] : null
  // A read can outlive the hook that asked, so the backoff travels with the shared answer.
  const previous: TabRead | undefined = key
    ? cache.get(unstable_serialize(key))?.data
    : undefined
  const ask = useCallback(
    async (refresh: boolean) => {
      const answers = await Promise.all(
        TAB_COMMANDS[tab].map(async command => {
          try {
            const result = await api.runCommand(
              machine,
              sessionId,
              command.name,
              refresh ? command.refresh : ''
            )
            if ('error' in result) {
              throw result.error || new Error(`HTTP ${result.response.status}`)
            }
            return {
              command: command.name,
              answer: result.data,
              error: undefined,
            }
          } catch (error) {
            return { command: command.name, answer: null, error }
          }
        })
      )
      return tabRead(answers, previous)
    },
    [api, machine, sessionId, tab, previous]
  )
  // SWR restarts its timer on a new answer, not on every render.
  const refreshInterval = useCallback(() => previous?.wait ?? 0, [previous])
  const { data, mutate } = useSWR(key, () => ask(false), {
    // Polls come a second apart; SWR's default window would answer them from the last read.
    dedupingInterval: 0,
    revalidateOnFocus: false,
    refreshInterval,
  })
  const refresh = useCallback(async () => {
    await mutate(ask(true), { revalidate: false })
  }, [mutate, ask])
  const usage = data?.answers.find(a => a.answer?.usage)?.answer?.usage
  const limits = usage?.limits
  const tick = useClock(
    now =>
      limits?.reduce((total, limit) => {
        const at = limit.resetsAt ? isoMillis(limit.resetsAt) : 0
        return at > now ? total + Math.ceil((at - now) / 60_000) : total
      }, 0),
    open && tab === 'usage' && !!limits?.some(l => l.resetsAt)
  )
  // biome-ignore lint/correctness/useExhaustiveDependencies: reset reads the time as each countdown changes
  const blocks = useMemo(
    () => data?.answers.map(a => blockOf(a, { t, format, reset })) ?? null,
    [data, t, format, reset, tick]
  )
  return {
    title: t('statusPanel.title'),
    description: t('statusPanel.description'),
    tab,
    tabs: TABS.map(value => ({
      value,
      label: t('statusPanel.tab', { tab: value }),
    })),
    blocks,
    updatedAt: usage?.fetchedAt ?? data?.at ?? null,
    refreshing: data?.refreshing ?? false,
    refresh,
  }
}
