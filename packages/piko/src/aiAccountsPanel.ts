import { useEffect, useState } from 'react'
import { billsAllocation } from './allocations'
import {
  type ClaudeAccount,
  type ClaudeAccountCalls,
  type ClaudeAccountPanelState,
  useClaudeAccountPanel,
} from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import { isClaudeModel } from './models'
import { CLAUDE_CODE, type AiConnection } from './aiAccounts'

export type PwCodeAiAccountChoice =
  | { kind: 'connection'; connection: AiConnection }
  | { kind: 'claude'; account: ClaudeAccount }

export interface PwCodeAiAccountSelection {
  connections: readonly AiConnection[]
  model: string | null | undefined
  /** The allocation in use, remembered with a connection that bills one. */
  allocation: string | null | undefined
  /** The model can't change now, such as while settings save. */
  disabled: boolean
  /** Switches the model, and the Claude Code account with it, at once. */
  switchAccount: (model: string, claudeAccount?: string) => void
  /** Remembers a model picked, as the model picker does. */
  remember: (model: string, allocation: string | null | undefined) => void
}

export interface PwCodeAiAccountsPanel {
  /** The Claude Code accounts' own steps: signing in, adding and removing. */
  accounts: ClaudeAccountPanelState
  /** The accounts the list offers: the reader's connections, those their organization shares, then the machine's Claude Code accounts. */
  choices: PwCodeAiAccountChoice[]
  /** The Claude Code accounts are listed. */
  showsClaude: boolean
  isSelected: (choice: PwCodeAiAccountChoice) => boolean
  isDisabled: (choice: PwCodeAiAccountChoice) => boolean
  /** Switches to an account; one that must sign in first opens its sign-in. */
  choose: (choice: PwCodeAiAccountChoice) => void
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
  /** Neither a connection nor a Claude Code account is there to offer. */
  empty: boolean
  /** The accounts or a connection's usage read again. */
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
    switchAccount,
    remember,
    onClose,
  }: Pick<PwCodeAiAccountSelection, 'switchAccount' | 'remember'> & {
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
          : { message: t('aiAccounts.noModels') }
      )
      return
    }
    switchAccount(next.id, target)
    remember(next.id, null)
    onClose()
  }, [
    allowed,
    settled,
    catalog.data,
    catalog.error,
    target,
    switchAccount,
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
  waitingAtLimit ? t('aiAccounts.switch') : t('aiAccounts.title')

/** The panel of AI accounts: the connections that report usage with the machine's Claude Code accounts, to compare their usage and switch.
 *  Picking a Claude Code account from another provider also picks one of its
 *  models, read for that account. */
export function useAiAccountsPanel(
  api: ClaudeAccountCalls &
    Pick<
      PwCodeApi,
      | 'useClaudeModels'
      | 'useMoveClaudeSessionsToModel'
      | 'useRefreshAiConnectionUsage'
    >,
  options: Parameters<typeof useClaudeAccountPanel>[1],
  {
    connections,
    model,
    allocation,
    disabled,
    switchAccount,
    remember,
  }: PwCodeAiAccountSelection
): PwCodeAiAccountsPanel {
  const t = usePwCodeTranslations('agents')
  const claude = isClaudeModel(model)
  const refreshUsage = api.useRefreshAiConnectionUsage()
  const [usageReads, setUsageReads] = useState(0)
  const moveToModel = api.useMoveClaudeSessionsToModel(
    options.machine,
    options.sessionId
  )
  const { onClose } = options
  const showsClaude =
    options.claudeAllowed && options.claudeInstalled && !!options.machine
  const claudeSwitch = useClaudeSwitch(api, {
    machine: options.machine,
    sessionId: options.sessionId,
    allowed: showsClaude && !disabled && !options.account.disabled,
    switchAccount,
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
  const choices: PwCodeAiAccountChoice[] = [
    ...connections.map(connection => ({
      kind: 'connection' as const,
      connection,
    })),
    ...(showsClaude
      ? accounts.accounts.map(account => ({
          kind: 'claude' as const,
          account,
        }))
      : []),
  ]
  const account = options.account.value || 'default'
  const isSelected = (choice: PwCodeAiAccountChoice) =>
    choice.kind === 'connection'
      ? choice.connection.selected
      : claude && choice.account.name === account
  const isDisabled = (choice: PwCodeAiAccountChoice) =>
    choice.kind === 'connection'
      ? disabled || switching || !!choice.connection.issue
      : accountDisabled || accounts.isDisabled(choice.account)
  const list = accounts.view.kind === 'list'
  const choose = (choice: PwCodeAiAccountChoice) => {
    if (isDisabled(choice)) {
      return
    }
    if (choice.kind === 'claude') {
      accounts.choose(choice.account)
      return
    }
    const { selected, model: next, displayName } = choice.connection
    if (!selected) {
      switchAccount(next)
      remember(next, billsAllocation(next) ? allocation : null)
      // Sessions on a subscription don't start billing an allocation because this one does.
      accounts.takeOthers(displayName, from =>
        billsAllocation(next) ? Promise.resolve([]) : moveToModel(from, next)
      )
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
    description: list ? t('aiAccounts.command') : accounts.description,
    accountsLabel: t('aiAccounts.onHost', {
      provider: CLAUDE_CODE,
      host: options.machineName,
    }),
    addLabel: t('aiAccounts.add', { provider: CLAUDE_CODE }),
    error: failure?.error ?? accounts.error,
    notice: switching ? t('claude.loadingModels') : (failure?.message ?? null),
    empty:
      connections.length === 0 &&
      (!showsClaude || (!accounts.loading && accounts.accounts.length === 0)),
    refreshing: accounts.refreshing || usageReads > 0,
    refresh: () => {
      setUsageReads(reads => reads + 1)
      void refreshUsage().finally(() => setUsageReads(reads => reads - 1))
      claudeSwitch.forget()
      if (showsClaude) {
        void accounts.refresh()
      }
    },
  }
}
