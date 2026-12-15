import {
  isNamedPermissionMode,
  NAMED_PERMISSION_MODES,
  type PermissionMode,
  permissionModesUpTo,
  sanitizeLabel,
  sanitizePanelText,
} from '@parallelworks/ui/ai/headless'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { useRefreshOn } from './sessionEvents'

type StreamEvent = Schemas['AgentStreamEvent']
type Rule = Schemas['AgentPermissionRule']
type Denial = Schemas['AgentReviewDenial']

const LEGACY_WIRE_MODES = [
  'read-only',
  'accept-edits',
  'bypass-permissions',
] as const

/** Plan can be displayed, but the platform's start and settings routes do not take it. */
export function wirePermissionModes(accepted?: readonly string[] | null) {
  if (!accepted?.length) {
    return LEGACY_WIRE_MODES
  }
  const modes = accepted.filter(mode => mode !== 'plan')
  return modes.length ? modes : ['read-only']
}

export function startWireMode(mode: PermissionMode) {
  return mode === 'plan' ? 'read-only' : mode
}

export type PwCodePermissionsTab =
  'denied' | 'allow' | 'ask' | 'deny' | 'workspace'

const tabs: readonly PwCodePermissionsTab[] = [
  'denied',
  'allow',
  'ask',
  'deny',
  'workspace',
]

type RuleKind = Rule['kind']

export interface PwCodeDenialRow {
  id: string
  /** In the order it runs, each hidden or control character marked where it is, as an approval shows it. */
  action: string
  rationale: string
  /** Its command asked to run outside the OS sandbox; null when the daemon doesn't say. */
  outsideSandbox: boolean | null
  approveLabel: string
}

export interface PwCodeRuleRow {
  /** The rule as the machine knows it. */
  id: string
  rule: string
  scopes: string[]
  /** Why the rule can't do what it says. */
  warning: string | null
}

/** Whether the daemon would refuse a remote approval, as it refuses remote drive above the remote ceiling. */
function aboveCeiling(
  mode: string | undefined,
  ceiling: string | undefined
): boolean {
  if (!mode || !ceiling || !isNamedPermissionMode(mode)) {
    return false
  }
  // Older hosts' UI omits plan from the picker; it still ranks above read-only.
  if (mode === 'plan') {
    return ceiling === 'read-only'
  }
  // Every mode counts as accepted, since this compares ranks rather than building a menu.
  return !(
    permissionModesUpTo(ceiling, NAMED_PERMISSION_MODES) as string[]
  ).includes(mode)
}

/** Why Approve can't be used from here, or null when it can. */
function approvalBlock(
  mode: string | undefined,
  ceiling: string | undefined,
  ceilingKnown: boolean,
  t: PwCodeTranslator<'agents'>
): string | null {
  if (!ceilingKnown) {
    return t('permissions.approveChecking')
  }
  return aboveCeiling(mode, ceiling) ? t('permissions.approveElsewhere') : null
}

const scopesOf = (
  scopes: readonly string[] | null | undefined,
  t: PwCodeTranslator<'agents'>
) => (scopes ?? []).map(scope => t('permissions.scope', { scope }))

function warningOf(
  rule: Rule,
  rules: readonly Rule[],
  t: PwCodeTranslator<'agents'>
): string | null {
  const over = (kind: RuleKind, raw: string) => {
    const scopes = scopesOf(
      rules.find(r => r.kind === kind && r.rule === raw)?.scopes,
      t
    )
    return {
      rule: sanitizeLabel(raw, { strict: true }),
      scopes: scopes.join(' · '),
      count: scopes.length,
    }
  }
  if (rule.kind !== 'allow') {
    return rule.unenforceable
      ? t('permissions.unenforceable', {
          reason: sanitizeLabel(rule.unenforceable),
        })
      : null
  }
  if (rule.blockedBy) {
    return t('permissions.blockedBy', over('deny', rule.blockedBy))
  }
  if (rule.shadowedBy) {
    return t('permissions.shadowedBy', over('ask', rule.shadowedBy))
  }
  return null
}

function denialRow(
  denial: Denial,
  t: PwCodeTranslator<'agents'>
): PwCodeDenialRow {
  return {
    id: denial.id,
    action: sanitizePanelText(denial.action, { strict: true }),
    rationale: sanitizeLabel(denial.rationale, { strict: true }),
    outsideSandbox: denial.outsideSandbox ?? null,
    approveLabel: t('permissions.approveLabel', {
      action: sanitizeLabel(denial.action, { strict: true }),
    }),
  }
}

const reviewerDenied = (event: StreamEvent) =>
  event.decision?.by === 'auto-reviewer' && event.decision.status === 'denied'

/** Recently denied while there is something to approve, else Allow, as the terminal opens; null until the denials are read. */
function openingTab(
  data: readonly Denial[] | null | undefined,
  error: unknown
): PwCodePermissionsTab | null {
  if (error) {
    return 'allow'
  }
  if (data === undefined) {
    return null
  }
  return data?.length ? 'denied' : 'allow'
}

function ruleTab(
  all: readonly Rule[],
  kind: RuleKind,
  query: string,
  t: PwCodeTranslator<'agents'>
) {
  const q = query.trim().toLowerCase()
  const ofKind = all
    .filter(r => r.kind === kind)
    .sort((a, b) => a.rule.toLowerCase().localeCompare(b.rule.toLowerCase()))
  const rows: PwCodeRuleRow[] = ofKind
    .filter(r => r.rule.toLowerCase().includes(q))
    .map(r => ({
      id: r.rule,
      rule: sanitizeLabel(r.rule, { strict: true }),
      scopes: scopesOf(r.scopes, t),
      warning: warningOf(r, all, t),
    }))
  let empty: string | null = null
  if (ofKind.length === 0) {
    empty = t('permissions.noRules', { kind })
  } else if (rows.length === 0) {
    empty = t('permissions.noMatch', { query: query.trim() })
  }
  return { head: t('permissions.head', { kind }), rows, empty }
}

function deniedSection(
  data: readonly Denial[] | null | undefined,
  blocked: string | null,
  t: PwCodeTranslator<'agents'>
) {
  const rows = (data ?? []).map(d => denialRow(d, t))
  return {
    head: t('permissions.deniedHead'),
    rows,
    empty:
      data !== undefined && rows.length === 0
        ? t('permissions.noDenials')
        : null,
    /** Why Approve is disabled, when it is. */
    blocked,
    /** The same, said above the denials, as a touch screen never shows the button's tooltip. */
    blockedNote: rows.length > 0 ? blocked : null,
    /** An older daemon doesn't say whether a retry leaves the sandbox. */
    sandboxUnknown: rows.some(r => r.outsideSandbox === null)
      ? t('permissions.sandboxUnknown')
      : null,
    outsideLabel: t('permissions.outsideSandbox'),
    actionLabel: t('permissions.approve'),
  }
}

/** The session's permission rules and the reviewer's denials, as /permissions shows them, each denial approvable for one retry. */
export function usePermissionsPanel(
  api: Pick<
    PwCodeApi,
    | 'useSessionPermissionRules'
    | 'useSessionReviewDenials'
    | 'approveReviewDenial'
  >,
  {
    machine,
    sessionId,
    open,
    mode,
    ceiling,
    ceilingKnown,
    subscribe,
  }: {
    machine: string
    sessionId: string
    open: boolean
    /** The session's permission mode. */
    mode: string | undefined
    /** The widest mode its machine lets a remote origin drive. */
    ceiling: string | undefined
    /** The machine has been read, so an unset ceiling means it sets none. */
    ceilingKnown: boolean
    /** The session's feed, as `usePwCodeConversation`'s `subscribe` gives it. */
    subscribe: (listener: (event: StreamEvent) => void) => () => void
  }
) {
  const t = usePwCodeTranslations('agents')
  const rules = api.useSessionPermissionRules(machine, sessionId, open)
  const denials = api.useSessionReviewDenials(machine, sessionId, open)
  const [chosen, setChosen] = useState<PwCodePermissionsTab | null>(null)
  const [query, setQuery] = useState('')
  // The ref stops a second click before the first re-renders; the state shows which denial is being sent.
  const sending = useRef(false)
  const [approving, setApproving] = useState<string | null>(null)
  const [note, setNote] = useState<string | null>(null)
  const [refusal, setRefusal] = useState<unknown>(null)
  // The denials have been read since this opening; a list cached from an earlier one would pick the wrong tab.
  const [fresh, setFresh] = useState(false)
  const cached = useRef(false)
  cached.current = denials.data !== undefined || denials.error !== undefined
  const blocked = approvalBlock(mode, ceiling, ceilingKnown, t)

  const openingId = useRef(0)
  useEffect(() => {
    openingId.current++
    if (!open) {
      setChosen(null)
      setQuery('')
      setNote(null)
      setRefusal(null)
    }
  }, [open])

  const { mutate: readDenials } = denials
  useEffect(() => {
    if (!open) {
      setFresh(false)
      return
    }
    // With nothing cached, the query's own first read is fresh.
    if (!cached.current) {
      setFresh(true)
      return
    }
    let live = true
    void readDenials().finally(() => {
      if (live) {
        setFresh(true)
      }
    })
    return () => {
      live = false
    }
  }, [open, readDenials])

  // A denial the reviewer makes while the panel is open joins it.
  useRefreshOn(
    open,
    subscribe,
    ['decision'],
    readDenials,
    event => !reviewerDenied(event)
  )

  const approve = useCallback(
    async (id: string) => {
      if (blocked || sending.current) {
        return
      }
      const sentFrom = openingId.current
      sending.current = true
      setApproving(id)
      setNote(null)
      setRefusal(null)
      try {
        const result = await api.approveReviewDenial(machine, sessionId, id)
        // An empty HTTP failure still has an error key, even with no body.
        if ('error' in result) {
          throw result.error || new Error(`HTTP ${result.response.status}`)
        }
        if (openingId.current === sentFrom) {
          setNote(t('permissions.approved'))
        }
      } catch (error) {
        if (openingId.current === sentFrom) {
          setRefusal(error)
        }
      }
      sending.current = false
      setApproving(null)
      await readDenials()
    },
    [api, machine, sessionId, blocked, readDenials, t]
  )

  const opening = fresh ? openingTab(denials.data, denials.error) : null
  // Picked once an opening shows its denials, as the terminal does, so an approval or a new denial doesn't move it.
  if (open && chosen === null && opening !== null) {
    setChosen(opening)
  }
  const tab = chosen ?? opening ?? 'allow'

  const ruleTabs = useMemo(() => {
    const all = rules.data?.rules ?? []
    return {
      allow: ruleTab(all, 'allow', query, t),
      ask: ruleTab(all, 'ask', query, t),
      deny: ruleTab(all, 'deny', query, t),
    }
  }, [rules.data, query, t])
  const currentDenials = fresh && !denials.error ? denials.data : undefined
  const denied = useMemo(
    () => deniedSection(currentDenials, blocked, t),
    [currentDenials, blocked, t]
  )
  const waiting = (!rules.data && rules.isLoading) || opening === null

  return {
    title: t('permissions.title'),
    description: t('permissions.description'),
    tab,
    setTab: setChosen,
    tabs: tabs.map(value => ({
      value,
      label: t('permissions.tab', { tab: value }),
      ...(value === 'denied' && denied.rows.length > 0
        ? { count: denied.rows.length }
        : {}),
    })),
    /** Nothing read yet. */
    loading: open && waiting,
    /** Why the rules couldn't be read. */
    error: rules.error,
    query,
    setQuery,
    searchLabel: t('permissions.search'),
    readOnly: t('permissions.readOnly'),
    rules: ruleTabs,
    /** With why the denials couldn't be read. */
    denied: { ...denied, error: denials.error },
    /** Approves one retry of the denial. */
    approve,
    /** The denial whose approval is being sent. */
    approving,
    /** What the last approval did. */
    note,
    /** Why the machine refused the last approval. */
    refusal,
  }
}

export type PwCodePermissionsPanel = ReturnType<typeof usePermissionsPanel>
