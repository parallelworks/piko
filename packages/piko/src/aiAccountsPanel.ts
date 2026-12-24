import type { BoundSetting } from '@parallelworks/ui/ai/headless'
import { useEffect, useRef, useState } from 'react'
import { type AiConnection, ANTIGRAVITY, CLAUDE_CODE } from './aiAccounts'
import { billsAllocation } from './allocations'
import type { AntigravityAccount } from './antigravityApi'
import {
  type ClaudeAccount,
  type ClaudeAccountCalls,
  type ClaudeAccountPanelState,
  type PwCodeAccountCli,
  useClaudeAccountPanel,
} from './claudeAccounts'
import type { PwCodeApi } from './createPwCodeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  type antigravityOnMachine,
  isAntigravityModel,
  isClaudeModel,
} from './models'

export type PwCodeAiAccountChoice =
  | { kind: 'connection'; connection: AiConnection }
  | { kind: 'claude'; account: ClaudeAccount }
  | { kind: 'antigravity'; account: AntigravityAccount }

export interface PwCodeAiAccountSelection {
  connections: readonly AiConnection[]
  model: string | null | undefined
  /** The allocation in use, remembered with a connection that bills one. */
  allocation: string | null | undefined
  /** The model can't change now, such as while settings save. */
  disabled: boolean
  /** Switches the model, and the account of the CLI that runs it, at once. */
  switchAccount: (model: string, account?: string) => void
  /** Remembers a model picked, as the model picker does. */
  remember: (model: string, allocation: string | null | undefined) => void
  /** The machine's Antigravity accounts, as `antigravityOnMachine` allows
   *  them, and the setting that holds the one in use. */
  antigravity?:
    | (ReturnType<typeof antigravityOnMachine> & { account: BoundSetting })
    | undefined
}

/** The accounts one CLI keeps on the machine, which the list groups. */
export interface PwCodeCliAccounts {
  cli: PwCodeAccountCli
  /** The accounts' own steps: signing in, adding, renaming and removing. */
  accounts: ClaudeAccountPanelState
  /** Names the accounts on the machine, above their rows. */
  label: string
  /** Names the button that adds an account to the machine. */
  addLabel: string
}

export interface PwCodeAiAccountsPanel {
  /** The Claude Code accounts' own steps: signing in, adding and removing. */
  accounts: ClaudeAccountPanelState
  antigravity: ClaudeAccountPanelState<AntigravityAccount>
  /** The accounts the list offers: the reader's connections, those their organization shares, then the machine's Claude Code accounts and its Antigravity ones. */
  choices: PwCodeAiAccountChoice[]
  /** The CLIs whose accounts are listed, in the list's order. */
  clis: PwCodeCliAccounts[]
  /** The CLI whose step, such as a sign-in, shows in place of the list. */
  step: PwCodeCliAccounts | null
  /** The steps of the CLI an account belongs to; null for a connection. */
  accountsOf: (choice: PwCodeAiAccountChoice) => ClaudeAccountPanelState | null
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
  /** Names the Claude Code accounts on the machine, above their rows. */
  accountsLabel: string
  /** Names the button that adds a Claude Code account to the machine. */
  addLabel: string
  /** Why a switch or the accounts' last read failed. */
  error: unknown
  /** Said while a switch to a CLI's account reads its models, or why none came. */
  notice: string | null
  /** Neither a connection nor an account on the machine is there to offer. */
  empty: boolean
  /** The accounts or a connection's usage read again. */
  refreshing: boolean
  refresh: () => void
}

/** A switch under way, and what the account's models were read as once they have been. */
interface CliSwitch {
  machine: string
  sessionId: string | undefined
  account: string
  answer?: { models?: readonly { id: string }[] | null; error?: unknown }
}

/** A switch to a CLI's account: once the account's models are read, picks the
 *  model in use where the account offers it, else the first it offers. */
function useCliSwitch(
  { useRefreshClaudeModels }: Pick<PwCodeApi, 'useRefreshClaudeModels'>,
  {
    machine,
    sessionId,
    available,
    disabled,
    model,
    runs,
    onSwitch,
    onFailure,
  }: {
    machine: string
    sessionId: string | undefined
    available: boolean
    /** The settings can't change now, such as while they save, which the switch waits out. */
    disabled: boolean
    model: string | null | undefined
    /** The model is one of the CLI's. */
    runs: (model: string) => boolean
    onSwitch: (model: string, account: string) => void
    onFailure?: (account: string) => void
  }
) {
  const t = usePwCodeTranslations('agents')
  const readModels = useRefreshClaudeModels(machine, sessionId)
  const [started, setStarted] = useState<CliSwitch>()
  const [failure, setFailure] = useState<{
    error?: unknown
    message?: string
  }>()
  const target =
    available && started?.machine === machine && started.sessionId === sessionId
      ? started
      : undefined
  useEffect(() => {
    if (!target?.answer || disabled) {
      return
    }
    setStarted(undefined)
    const { account, answer } = target
    const next =
      answer.models?.find(m => m.id === model) ??
      answer.models?.find(m => runs(m.id))
    if (next) {
      onSwitch(next.id, account)
      return
    }
    setFailure(
      answer.error
        ? { error: answer.error }
        : { message: t('aiAccounts.noModels') }
    )
    onFailure?.(account)
  }, [target, disabled, model, runs, onSwitch, onFailure, t])
  return {
    switching: target !== undefined,
    failure,
    start: (account: string) => {
      setFailure(undefined)
      const reading: CliSwitch = { machine, sessionId, account }
      setStarted(reading)
      const settle = (answer: NonNullable<CliSwitch['answer']>) =>
        setStarted(now => (now === reading ? { ...reading, answer } : now))
      readModels(account, false).then(
        models => settle({ models }),
        error => settle({ error })
      )
    },
    forget: () => setFailure(undefined),
  }
}

const listTitle = (waitingAtLimit: boolean, t: PwCodeTranslator<'agents'>) =>
  waitingAtLimit ? t('aiAccounts.switch') : t('aiAccounts.title')

const unset: BoundSetting = { value: undefined, onChange: () => {} }

type PanelOptions = Parameters<typeof useClaudeAccountPanel>[1]

/** The accounts of one CLI as the panel lists them. */
function useCliAccounts<Account extends ClaudeAccount>(
  calls: ClaudeAccountCalls<Account>,
  options: PanelOptions,
  {
    shown,
    inUse,
    disabled,
    onSelect,
    onSelectedRemoved,
    forget,
  }: {
    shown: boolean
    /** The model in use is one the CLI runs. */
    inUse: boolean
    disabled: boolean
    /** Takes a pick over; without it, one changes only the account. */
    onSelect: ((name: string) => void) | undefined
    onSelectedRemoved?: ((next: string) => void) | undefined
    forget: () => void
  }
) {
  const { account } = options
  const off = disabled || !!account.disabled
  const accounts = useClaudeAccountPanel<Account>(calls, {
    ...options,
    account: { ...account, disabled: off },
    waitingAtLimit: inUse && options.waitingAtLimit,
    onSelect,
    onSelectedRemoved,
  })
  return {
    accounts,
    listed: shown ? accounts.accounts : [],
    isSelected: (a: Account) =>
      inUse && a.name === (account.value || 'default'),
    isDisabled: (a: Account) => off || accounts.isDisabled(a),
    empty: !shown || (!accounts.loading && accounts.accounts.length === 0),
    refresh: () => {
      forget()
      if (shown) {
        void accounts.refresh()
      }
    },
  }
}

/** The panel of AI accounts: the connections that report usage with the
 *  machine's Claude Code and Antigravity accounts, to compare their usage
 *  and switch. Picking a CLI's account from another provider also picks one of
 *  its models, read for that account, and so does picking an Antigravity
 *  account whose plan leaves out the model in use. */
export function useAiAccountsPanel(
  api: ClaudeAccountCalls &
    Pick<
      PwCodeApi,
      | 'useMoveClaudeSessionsToModel'
      | 'useRefreshAiConnectionUsage'
      | 'antigravityAccounts'
    >,
  options: PanelOptions,
  {
    connections,
    model,
    allocation,
    disabled,
    switchAccount,
    remember,
    antigravity: allowed,
  }: PwCodeAiAccountSelection
): PwCodeAiAccountsPanel {
  const t = usePwCodeTranslations('agents')
  const refreshUsage = api.useRefreshAiConnectionUsage()
  const [usageReads, setUsageReads] = useState(0)
  const moveToModel = api.useMoveClaudeSessionsToModel(
    options.machine,
    options.sessionId
  )
  const { onClose, machine, sessionId } = options
  const showsClaude =
    options.claudeAllowed && options.claudeInstalled && !!machine
  const showsAntigravity = !!allowed?.available && !!machine
  const antigravityAccount = allowed?.account ?? unset
  const pick = (next: string, account: string) => {
    switchAccount(next, account)
    remember(next, null)
  }
  const toClaude = useCliSwitch(api, {
    machine,
    sessionId,
    available: showsClaude,
    disabled: disabled || !!options.account.disabled,
    model,
    runs: isClaudeModel,
    onSwitch: (next, account) => {
      pick(next, account)
      onClose()
    },
  })
  // Kept from the pick, since the switch it starts holds the accounts until it is done.
  // A switch away from an account just removed has none, and leaves the panel open.
  const takeAlong = useRef<(account: string, next: string) => void>(undefined)
  const toAntigravity = useCliSwitch(api.antigravityAccounts, {
    machine,
    sessionId,
    available: showsAntigravity,
    disabled: disabled || !!antigravityAccount.disabled,
    model,
    runs: isAntigravityModel,
    onSwitch: (next, account) => {
      if (next === model) {
        antigravityAccount.onChange(account)
      } else {
        pick(next, account)
      }
      if (takeAlong.current) {
        takeAlong.current(account, next)
        onClose()
      }
    },
    onFailure: account => {
      if (!takeAlong.current) {
        antigravityAccount.onChange(account)
      }
    },
  })
  const switching = toClaude.switching || toAntigravity.switching
  const forget = () => {
    toClaude.forget()
    toAntigravity.forget()
  }
  const claude = useCliAccounts(api, options, {
    shown: showsClaude,
    inUse: isClaudeModel(model),
    disabled: disabled || switching,
    onSelect: isClaudeModel(model)
      ? undefined
      : name => {
          forget()
          toClaude.start(name)
        },
    forget,
  })
  const antigravity = useCliAccounts<AntigravityAccount>(
    api.antigravityAccounts,
    {
      ...options,
      cli: 'antigravity',
      claudeInstalled: showsAntigravity,
      claudeAllowed: showsAntigravity,
      claudeLogin: allowed?.login,
      claudeAccountRemove: allowed?.accountRemove,
      claudeAccountRename: allowed?.accountRename,
      account: antigravityAccount,
    },
    {
      shown: showsAntigravity,
      inUse: isAntigravityModel(model),
      disabled: disabled || switching,
      onSelect: name => {
        const { takeOthers } = claude.accounts
        const { takeOthersTo } = antigravity.accounts
        takeAlong.current = isAntigravityModel(model)
          ? takeOthersTo
          : (account, next) => {
              const picked = antigravity.listed.find(a => a.name === account)
              takeOthers(picked?.displayName || account, from =>
                moveToModel(from, next, account)
              )
            }
        forget()
        toAntigravity.start(name)
      },
      onSelectedRemoved: isAntigravityModel(model)
        ? next => {
            takeAlong.current = undefined
            forget()
            toAntigravity.start(next)
          }
        : undefined,
      forget,
    }
  )

  const choices: PwCodeAiAccountChoice[] = [
    ...connections.map(connection => ({
      kind: 'connection' as const,
      connection,
    })),
    ...claude.listed.map(account => ({ kind: 'claude' as const, account })),
    ...antigravity.listed.map(account => ({
      kind: 'antigravity' as const,
      account,
    })),
  ]
  const isSelected = (choice: PwCodeAiAccountChoice) => {
    switch (choice.kind) {
      case 'connection':
        return choice.connection.selected
      case 'claude':
        return claude.isSelected(choice.account)
      default:
        return antigravity.isSelected(choice.account)
    }
  }
  const isDisabled = (choice: PwCodeAiAccountChoice) => {
    switch (choice.kind) {
      case 'connection':
        return disabled || switching || !!choice.connection.issue
      case 'claude':
        return claude.isDisabled(choice.account)
      default:
        return antigravity.isDisabled(choice.account)
    }
  }
  const choose = (choice: PwCodeAiAccountChoice) => {
    if (isDisabled(choice)) {
      return
    }
    if (choice.kind === 'claude') {
      claude.accounts.choose(choice.account)
      return
    }
    if (choice.kind === 'antigravity') {
      antigravity.accounts.choose(choice.account)
      return
    }
    const { selected, model: next, displayName } = choice.connection
    if (!selected) {
      switchAccount(next)
      remember(next, billsAllocation(next) ? allocation : null)
      // Sessions on a subscription don't start billing an allocation because this one does.
      claude.accounts.takeOthers(displayName, from =>
        billsAllocation(next) ? Promise.resolve([]) : moveToModel(from, next)
      )
    }
    onClose()
  }
  const groups = [
    cliGroup('claude', claude.accounts, options.machineName, t),
    cliGroup('antigravity', antigravity.accounts, options.machineName, t),
  ] as const
  const step = groups.find(g => g.accounts.view.kind !== 'list') ?? null
  const failure = toClaude.failure ?? toAntigravity.failure
  return {
    accounts: claude.accounts,
    antigravity: antigravity.accounts,
    choices,
    clis: groups.filter(g =>
      g.cli === 'claude' ? showsClaude : showsAntigravity
    ),
    step,
    accountsOf: choice => {
      if (choice.kind === 'connection') {
        return null
      }
      return groups[choice.kind === 'claude' ? 0 : 1].accounts
    },
    showsClaude,
    isSelected,
    isDisabled,
    choose,
    selectedIndex: choices.findIndex(isSelected),
    firstEnabledIndex: choices.findIndex(c => !isDisabled(c)),
    title: step ? step.accounts.title : listTitle(!!options.waitingAtLimit, t),
    description: step ? step.accounts.description : t('aiAccounts.command'),
    accountsLabel: groups[0].label,
    addLabel: groups[0].addLabel,
    error:
      failure?.error ??
      (claude.accounts.error ||
        (showsAntigravity ? antigravity.accounts.error : undefined)),
    notice: switching
      ? t(
          toClaude.switching
            ? 'claude.loadingModels'
            : 'antigravity.loadingModels'
        )
      : (failure?.message ?? null),
    empty: connections.length === 0 && claude.empty && antigravity.empty,
    refreshing:
      claude.accounts.refreshing ||
      antigravity.accounts.refreshing ||
      usageReads > 0,
    refresh: () => {
      setUsageReads(reads => reads + 1)
      void refreshUsage().finally(() => setUsageReads(reads => reads - 1))
      claude.refresh()
      antigravity.refresh()
    },
  }
}

function cliGroup(
  cli: PwCodeAccountCli,
  accounts: ClaudeAccountPanelState,
  host: string,
  t: PwCodeTranslator<'agents'>
): PwCodeCliAccounts {
  const provider = cli === 'claude' ? CLAUDE_CODE : ANTIGRAVITY
  return {
    cli,
    accounts,
    label: t('aiAccounts.onHost', { provider, host }),
    addLabel: t('aiAccounts.add', { provider }),
  }
}
