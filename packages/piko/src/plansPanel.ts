import { useEffect, useState } from 'react'
import {
  type ClaudeAccount,
  type ClaudeAccountCalls,
  type ClaudeAccountPanelState,
  useClaudeAccountPanel,
} from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { isClaudeModel } from './models'
import { CLAUDE_CODE, type PersonalPlan } from './personalPlans'

export type PwCodePlanChoice =
  | { kind: 'provider'; plan: PersonalPlan }
  | { kind: 'claude'; account: ClaudeAccount }

export interface PwCodePlanSelection {
  plans: readonly PersonalPlan[]
  model: string | null | undefined
  /** The model can't change now, such as while settings save. */
  disabled: boolean
  /** Switches the model, and the Claude Code account with it, at once. */
  pickPlan: (model: string, claudeAccount?: string) => void
  /** Remembers a model picked, as the model picker does. */
  remember: (model: string, allocation: null) => void
}

export interface PwCodePlansPanel {
  /** The Claude Code accounts' own steps: signing in, adding and removing. */
  accounts: ClaudeAccountPanelState
  /** The plans the list offers: the reader's connections, then the machine's Claude Code accounts. */
  choices: PwCodePlanChoice[]
  /** The Claude Code accounts are listed. */
  showsClaude: boolean
  isSelected: (choice: PwCodePlanChoice) => boolean
  isDisabled: (choice: PwCodePlanChoice) => boolean
  /** Switches to a plan; an account that must sign in first opens its sign-in. */
  choose: (choice: PwCodePlanChoice) => void
  selectedIndex: number
  firstEnabledIndex: number
  title: string
  description: string
  /** Names the accounts on the machine, above their rows. */
  accountsLabel: string
  /** Names the button that adds an account to the machine. */
  addLabel: string
  /** Why a switch or the accounts' last read failed. */
  error: unknown
  /** Said while a switch to Claude Code reads its models, or why none came. */
  notice: string | null
  /** Neither a plan nor a Claude Code account is there to offer. */
  empty: boolean
  /** Changes whenever the reader refreshes, so each plan's usage reads again. */
  refreshVersion: number
  refreshing: boolean
  refresh: () => void
}

/** A switch to a Claude Code account from another provider: once the
 *  account's models are read, picks the first of them with the account. */
function useClaudeSwitch(
  api: Pick<PwCodeApi, 'useClaudeModels'>,
  {
    machine,
    sessionId,
    allowed,
    pickPlan,
    remember,
    onClose,
  }: Pick<PwCodePlanSelection, 'pickPlan' | 'remember'> & {
    machine: string
    sessionId: string | undefined
    allowed: boolean
    onClose: () => void
  }
) {
  const t = usePwCodeTranslations('agents')
  const [target, setTarget] = useState<string>()
  const [failure, setFailure] = useState<{
    error?: unknown
    message?: string
  }>()
  const catalog = api.useClaudeModels(
    machine,
    sessionId,
    target,
    target !== undefined && allowed
  )
  const settled =
    !catalog.isLoading &&
    !catalog.isValidating &&
    (!!catalog.data || !!catalog.error)
  useEffect(() => {
    if (target === undefined || (allowed && !settled)) {
      return
    }
    setTarget(undefined)
    if (!allowed) {
      return
    }
    const next = catalog.data?.find(m => isClaudeModel(m.id))
    if (catalog.error || !next) {
      setFailure(
        catalog.error
          ? { error: catalog.error }
          : { message: t('plans.noModels') }
      )
      return
    }
    pickPlan(next.id, target)
    remember(next.id, null)
    onClose()
  }, [
    allowed,
    settled,
    catalog.data,
    catalog.error,
    target,
    pickPlan,
    remember,
    onClose,
    t,
  ])
  return {
    switching: target !== undefined,
    failure,
    start: (name: string) => {
      setFailure(undefined)
      setTarget(name)
    },
    forget: () => setFailure(undefined),
  }
}

const listTitle = (waitingAtLimit: boolean, t: PwCodeTranslator<'agents'>) =>
  waitingAtLimit ? t('plans.switch') : t('plans.title')

/** The panel of personal plans: the reader's connections that report
 *  usage with the machine's Claude Code accounts, to compare their usage and switch.
 *  Picking a Claude Code account from another provider also picks one of its
 *  models, read for that account. */
export function usePlansPanel(
  api: ClaudeAccountCalls & Pick<PwCodeApi, 'useClaudeModels'>,
  options: Parameters<typeof useClaudeAccountPanel>[1],
  { plans, model, disabled, pickPlan, remember }: PwCodePlanSelection
): PwCodePlansPanel {
  const t = usePwCodeTranslations('agents')
  const claude = isClaudeModel(model)
  const [refreshVersion, setRefreshVersion] = useState(0)
  const { onClose } = options
  const showsClaude =
    options.claudeAllowed && options.claudeInstalled && !!options.machine
  const claudeSwitch = useClaudeSwitch(api, {
    machine: options.machine,
    sessionId: options.sessionId,
    allowed: showsClaude && !disabled && !options.account.disabled,
    pickPlan,
    remember,
    onClose,
  })
  const { switching, failure } = claudeSwitch
  const accountDisabled = disabled || switching || !!options.account.disabled
  const accounts = useClaudeAccountPanel(api, {
    ...options,
    account: { ...options.account, disabled: accountDisabled },
    waitingAtLimit: claude && options.waitingAtLimit,
    onSelect: claude ? undefined : claudeSwitch.start,
  })
  const choices: PwCodePlanChoice[] = [
    ...plans.map(plan => ({ kind: 'provider' as const, plan })),
    ...(showsClaude
      ? accounts.accounts.map(account => ({
          kind: 'claude' as const,
          account,
        }))
      : []),
  ]
  const account = options.account.value || 'default'
  const isSelected = (choice: PwCodePlanChoice) =>
    choice.kind === 'provider'
      ? choice.plan.selected
      : claude && choice.account.name === account
  const isDisabled = (choice: PwCodePlanChoice) =>
    choice.kind === 'provider'
      ? disabled || switching || !!choice.plan.issue
      : accountDisabled || accounts.isDisabled(choice.account)
  const list = accounts.view.kind === 'list'
  const choose = (choice: PwCodePlanChoice) => {
    if (isDisabled(choice)) {
      return
    }
    if (choice.kind === 'claude') {
      accounts.choose(choice.account)
      return
    }
    if (!choice.plan.selected) {
      pickPlan(choice.plan.model)
      remember(choice.plan.model, null)
    }
    onClose()
  }
  return {
    accounts,
    choices,
    showsClaude,
    isSelected,
    isDisabled,
    choose,
    selectedIndex: choices.findIndex(isSelected),
    firstEnabledIndex: choices.findIndex(c => !isDisabled(c)),
    title: list ? listTitle(!!options.waitingAtLimit, t) : accounts.title,
    description: list ? t('plans.command') : accounts.description,
    accountsLabel: t('plans.onHost', {
      provider: CLAUDE_CODE,
      host: options.machineName,
    }),
    addLabel: t('plans.add', { provider: CLAUDE_CODE }),
    error: failure?.error ?? accounts.error,
    notice: switching ? t('claude.loadingModels') : (failure?.message ?? null),
    empty:
      plans.length === 0 &&
      (!showsClaude || (!accounts.loading && accounts.accounts.length === 0)),
    refreshVersion,
    refreshing: accounts.refreshing,
    refresh: () => {
      setRefreshVersion(version => version + 1)
      claudeSwitch.forget()
      if (showsClaude) {
        void accounts.refresh()
      }
    },
  }
}
