import type { BoundSetting } from '@parallelworks/ui/ai/headless'
import { DateTime } from 'luxon'
import { useEffect, useRef, useState } from 'react'
import { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { claudeApi } from './claudeApi'
import { usePwCodeTranslations } from './messages'

export type ClaudeAccount = Schemas['AgentClaudeAccount']

/** The account hooks of `createPwCodeApi`. */
export type ClaudeAccountCalls = Pick<
  ReturnType<typeof claudeApi>,
  'useClaudeAccounts' | 'useRefreshClaudeModels' | 'useRemoveClaudeAccount'
>

/** What the account panel shows: the list, or one step taken from it. */
export type ClaudeAccountView =
  | { kind: 'list' }
  | { kind: 'add' }
  | { kind: 'signIn'; account: string }
  | { kind: 'remove'; account: string }

export interface ClaudeAccountAction {
  kind: 'use' | 'signIn' | 'signInAgain' | 'remove'
  label: string
  destructive: boolean
  run: () => void
}

export interface ClaudeAccountPanelState {
  /** Claude Code is allowed and installed on the machine. */
  available: boolean
  view: ClaudeAccountView
  accounts: ClaudeAccount[]
  loading: boolean
  loadedUsage: boolean
  /** Why the list or its last refresh failed. */
  error: unknown
  /** Loaded, without error, and holding no account. */
  empty: boolean
  refreshing: boolean
  canAdd: boolean
  isDisabled: (account: ClaudeAccount) => boolean
  /** Picks a row: an account that needs signing in opens its sign-in. */
  choose: (account: ClaudeAccount) => void
  /** Makes the account the setting's value and closes the panel. */
  select: (name: string) => void
  /** What a row's menu offers, empty while the setting can't change. */
  actions: (account: ClaudeAccount) => ClaudeAccountAction[]
  add: () => void
  startSignIn: (name: string) => void
  /** Reloads the list and models once the sign-in shown has completed. */
  finishSignIn: () => void
  /** Selects the account just signed in, unless the setting can't change. */
  selectSignedIn: (() => void) | undefined
  /** Leaves the step shown for the list; leaving a sign-in reloads it. */
  back: () => void
  refresh: () => Promise<void>
  /** Signs the account out and deletes it, then returns to the list. A
   *  selected account falls back to `default`. */
  removeAccount: (name: string) => Promise<void>
}

const signInRequiredCode = 'agents_claude_sign_in_required'

/** The refusal of a read that needs the account signed in first. */
export function claudeSignInRequired(error: unknown): boolean {
  return (error as { code?: unknown } | null)?.code === signInRequiredCode
}

/** The account name `input` gives once trimmed, or null when Claude Code
 *  can't take it. */
export function claudeAccountName(input: string): string | null {
  const name = input.trim()
  if (
    !/^[a-zA-Z0-9_.@-]{1,64}$/.test(name) ||
    name === '.' ||
    name === '..' ||
    name.endsWith('.lock')
  ) {
    return null
  }
  return name
}

/** The Claude Code accounts on a machine, and the steps a panel listing them
 *  takes: adding, signing in, removing after a confirmation the host shows,
 *  and choosing one for the `account` setting. */
export function useClaudeAccountPanel(
  calls: ClaudeAccountCalls,
  {
    machine,
    sessionId,
    claudeInstalled,
    claudeAllowed,
    claudeLogin = false,
    claudeAccountRemove = false,
    account,
    onClose,
  }: {
    machine: string
    sessionId?: string | undefined
    claudeInstalled: boolean
    claudeAllowed: boolean
    /** The machine can sign accounts in from here. */
    claudeLogin?: boolean | undefined
    /** The machine can remove accounts from here. */
    claudeAccountRemove?: boolean | undefined
    account: BoundSetting
    onClose: () => void
  }
): ClaudeAccountPanelState {
  const t = usePwCodeTranslations('agents')
  const [adding, setAdding] = useState(false)
  const [signIn, setSignIn] = useState<string | null>(null)
  const [removing, setRemoving] = useState<string | null>(null)
  const [refreshError, setRefreshError] = useState<unknown>(null)
  const [refreshingModels, setRefreshingModels] = useState(false)
  const available = claudeAllowed && claudeInstalled
  const catalog = calls.useClaudeAccounts(machine, sessionId, available)
  const refreshModels = calls.useRefreshClaudeModels(machine, sessionId)
  const deleteAccount = calls.useRemoveClaudeAccount(machine, sessionId)
  const selected = account.value || undefined
  // A menu keeps the actions it opened with; the session may start saving while it is open.
  const disabled = useRef(account.disabled)
  disabled.current = account.disabled

  // A revoked capability cancels sign-in; regaining it must not restart one.
  useEffect(() => {
    if (!available || !claudeLogin) {
      setSignIn(null)
      setAdding(false)
    }
  }, [available, claudeLogin])
  useEffect(() => {
    if (!available || !claudeAccountRemove) {
      setRemoving(null)
    }
  }, [available, claudeAccountRemove])

  const refresh = async (signedInAccount?: string) => {
    const signedInSelected =
      signedInAccount !== undefined && signedInAccount === selected
    setRefreshError(null)
    setRefreshingModels(true)
    try {
      await Promise.all([
        catalog.refresh(),
        claudeLogin &&
          refreshModels(selected).catch(cause => {
            // Its row already shows a selected account that is still signed out.
            if (signedInSelected || !claudeSignInRequired(cause)) {
              throw cause
            }
          }),
        ...(signedInAccount !== undefined && !signedInSelected && claudeLogin
          ? [refreshModels(signedInAccount)]
          : []),
      ])
    } catch (cause) {
      setRefreshError(cause)
    } finally {
      setRefreshingModels(false)
    }
  }
  const select = (name: string) => {
    account.onChange(name)
    onClose()
  }
  const unlessDisabled = (run: () => void) => () => {
    if (!disabled.current) {
      run()
    }
  }
  const actions = (a: ClaudeAccount): ClaudeAccountAction[] => {
    if (account.disabled) {
      return []
    }
    const entries: ClaudeAccountAction[] = []
    if (!a.signInRequired) {
      entries.push({
        kind: 'use',
        label: t('claude.useAccount'),
        destructive: false,
        run: unlessDisabled(() => select(a.name)),
      })
    }
    if (claudeLogin) {
      entries.push({
        kind: a.signInRequired ? 'signIn' : 'signInAgain',
        label: a.signInRequired ? t('claude.signIn') : t('claude.signInAgain'),
        destructive: false,
        run: unlessDisabled(() => setSignIn(a.name)),
      })
    }
    if (claudeAccountRemove && a.name !== 'default') {
      entries.push({
        kind: 'remove',
        label: t('claude.remove'),
        destructive: true,
        run: unlessDisabled(() => setRemoving(a.name)),
      })
    }
    return entries
  }
  const view: ClaudeAccountView =
    signIn !== null && claudeLogin
      ? { kind: 'signIn', account: signIn }
      : adding
        ? { kind: 'add' }
        : removing !== null
          ? { kind: 'remove', account: removing }
          : { kind: 'list' }

  return {
    available,
    view,
    accounts: catalog.accounts,
    loading: catalog.loading,
    loadedUsage: catalog.loadedUsage,
    error: catalog.error || refreshError,
    empty: !catalog.loading && !catalog.error && catalog.accounts.length === 0,
    refreshing: catalog.refreshing || refreshingModels,
    canAdd: claudeLogin && !account.disabled,
    isDisabled: a => !!account.disabled || (!!a.signInRequired && !claudeLogin),
    choose: a => {
      if (a.signInRequired && claudeLogin) {
        setSignIn(a.name)
        return
      }
      select(a.name)
    },
    select,
    actions,
    add: () => setAdding(true),
    startSignIn: name => {
      setSignIn(name)
      setAdding(false)
    },
    finishSignIn: () => {
      if (signIn !== null) {
        void refresh(signIn)
      }
    },
    selectSignedIn:
      view.kind === 'signIn' && !account.disabled
        ? () => select(view.account)
        : undefined,
    back: () => {
      if (view.kind === 'signIn') {
        setSignIn(null)
        void refresh()
      } else if (view.kind === 'remove') {
        setRemoving(null)
      } else {
        setAdding(false)
      }
    },
    refresh: () => refresh(),
    removeAccount: async name => {
      await deleteAccount(name)
      if (account.value === name && !account.disabled) {
        account.onChange('default')
      }
      setRemoving(null)
    },
  }
}

/** The confirmation of a removal: whether it runs, and why it last failed. */
export function useClaudeAccountRemoval(remove: () => Promise<void>): {
  pending: boolean
  error: unknown
  confirm: () => Promise<void>
} {
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const confirm = async () => {
    setPending(true)
    setError(null)
    try {
      await remove()
    } catch (cause) {
      setError(cause)
    } finally {
      setPending(false)
    }
  }
  return { pending, error, confirm }
}

/** The name field of a new account, which continues to its sign-in only with
 *  a name Claude Code can take. */
export function useClaudeAccountName(onContinue: (name: string) => void): {
  name: string
  invalid: boolean
  change: (value: string) => void
  submit: () => void
} {
  const [name, setName] = useState('')
  const [invalid, setInvalid] = useState(false)
  return {
    name,
    invalid,
    change: value => {
      setName(value)
      setInvalid(false)
    },
    submit: () => {
      const valid = claudeAccountName(name)
      if (valid === null) {
        setInvalid(true)
        return
      }
      setInvalid(false)
      onContinue(valid)
    },
  }
}

export interface ClaudeUsageReset {
  /** When, as "resets Fri, Oct 30, 5:00 PM". */
  at: string
  countdown: string
  /** The countdown for a narrow row. */
  shortCountdown: string
}

export interface ClaudeUsageLimit {
  window: 'fiveHour' | 'week'
  label: string
  /** Percent of the window used; undefined when not reported. */
  used: number | undefined
  reset: ClaudeUsageReset | null
}

export interface ClaudeAccountUsage {
  /** Shown in place of the limits, which are then empty. */
  status: string | null
  limits: ClaudeUsageLimit[]
}

/** An account's usage limits as its row words them. */
export function useClaudeAccountUsage(
  account: ClaudeAccount,
  loaded: boolean
): ClaudeAccountUsage {
  const t = usePwCodeTranslations('agents')
  const format = useFormatter()
  const status = account.signInRequired
    ? t('claude.signedOut')
    : account.error
      ? t('claude.usageUnavailable')
      : !loaded
        ? t('claude.loadingUsage')
        : null
  if (status) {
    return { status, limits: [] }
  }
  const reset = (resetsAt: string | undefined): ClaudeUsageReset | null => {
    const at = resetsAt ? DateTime.fromISO(resetsAt) : null
    if (!at?.isValid) {
      return null
    }
    const minutes = Math.max(0, Math.ceil(at.diffNow('minutes').minutes))
    const unit = minutes >= 1440 ? 'day' : minutes >= 60 ? 'hour' : 'minute'
    const duration = format.number(
      Math.ceil(minutes / (unit === 'day' ? 1440 : unit === 'hour' ? 60 : 1)),
      { style: 'unit', unit, unitDisplay: 'narrow' }
    )
    return {
      at: t('claude.resets', {
        time: format.dateTime(at.toJSDate(), {
          weekday: 'short',
          month: 'short',
          day: 'numeric',
          hour: 'numeric',
          minute: '2-digit',
          timeZoneName: 'short',
        }),
      }),
      countdown: t('claude.resetsIn', { time: duration }),
      shortCountdown: t('claude.resetsInShort', { time: duration }),
    }
  }
  return {
    status: null,
    limits: [
      {
        window: 'fiveHour',
        label: t('claude.fiveHourColumn'),
        used: account.fiveHourUsedPercent,
        reset: reset(account.fiveHourResetsAt),
      },
      {
        window: 'week',
        label: t('claude.weekColumn'),
        used: account.weeklyUsedPercent,
        reset: reset(account.weeklyResetsAt),
      },
    ],
  }
}
