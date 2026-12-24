import type { BoundSetting } from '@parallelworks/ui/ai/headless'
import { useEffect, useRef, useState } from 'react'
import type { Schemas } from './apiClient'
import type { cliAccountsApi } from './claudeApi'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

export type ClaudeAccount = Schemas['AgentClaudeAccount']

/** The program whose accounts a panel lists. */
export type PwCodeAccountCli = 'claude' | 'antigravity'

type AccountsApi<Account extends ClaudeAccount> = ReturnType<
  typeof cliAccountsApi<Account>
>

/** The account hooks of `createPwCodeApi`, or of its `antigravityAccounts`. */
export type ClaudeAccountCalls<Account extends ClaudeAccount = ClaudeAccount> =
  Pick<
    AccountsApi<Account>,
    | 'useClaudeAccounts'
    | 'useRefreshClaudeModels'
    | 'useRemoveClaudeAccount'
    | 'useMoveClaudeAccountSessions'
  > & {
    useRenameClaudeAccount?:
      | AccountsApi<Account>['useRenameClaudeAccount']
      | undefined
  }

const useUnavailableClaudeAccountRename = () => undefined

/** What the account panel shows: the list, or one step taken from it. */
export type ClaudeAccountView =
  | { kind: 'list' }
  | { kind: 'add' }
  | { kind: 'signIn'; account: string }
  | { kind: 'remove'; account: string }
  | { kind: 'rename'; account: string }

export interface ClaudeAccountAction {
  kind: 'use' | 'signIn' | 'signInAgain' | 'remove' | 'rename'
  label: string
  destructive: boolean
  run: () => void
}

/** The line under an account's name: its email, or, for a signed-out account
 *  the machine can't sign in from here, how to sign it in on the machine. */
export interface ClaudeAccountDetail {
  kind: 'email' | 'signInHint'
  text: string
}

interface ClaudeAccountRenameForm {
  value: string
  label: string
  invalidMessage: string | null
  maxLength: number
  pending: boolean
  error: unknown
  disabled: boolean
  submitLabel: string
  change: (value: string) => void
  submit: () => Promise<void>
}

export interface ClaudeAccountPanelState<
  Account extends ClaudeAccount = ClaudeAccount,
> {
  /** Claude Code is allowed and installed on the machine. */
  available: boolean
  /** Why Claude Code can't run on the machine, shown in place of the view;
   *  null when it can. */
  notice: string | null
  view: ClaudeAccountView
  title: string
  /** The machine, or the account on it that the view acts on. */
  description: string
  /** Where signing in happens, beside the list's description; null on the
   *  other views. */
  signInNote: string | null
  /** The question a removal is confirmed with; null on the other views. */
  removeBody: string | null
  rename: ClaudeAccountRenameForm | null
  renameReturnAccount: string | null
  /** Said under an empty list when the machine can't sign in from here. */
  emptyHint: string | null
  /** The accounts listed; a signed-out `default` is left out unless it is
   *  the selected account. */
  accounts: Account[]
  loading: boolean
  loadedUsage: boolean
  /** Why the list or its last refresh failed. */
  error: unknown
  /** Loaded, without error, and holding no account. */
  empty: boolean
  refreshing: boolean
  canAdd: boolean
  /** The list is shown and an account can be added from it. */
  showAdd: boolean
  /** The list is shown on a machine that runs Claude Code. */
  showRefresh: boolean
  /** The row a list starts on: the selected account's, else the first that
   *  is signed in or can sign in from here; -1 when there is none. */
  startIndex: number
  /** The selected account's row; -1 when it isn't listed. */
  selectedIndex: number
  /** The first row that is signed in or can sign in from here, whether or
   *  not the setting can change now; -1 when there is none. */
  firstEnabledIndex: number
  isDisabled: (account: ClaudeAccount) => boolean
  label: (account: ClaudeAccount) => string
  detail: (account: ClaudeAccount) => ClaudeAccountDetail | null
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
  /** The session waits at its account's usage limit, so a pick continues it at once. */
  handoff: boolean
  /** The other sessions on the selected account a pick in a handoff can take along. */
  others: number
  /** The label of the option to take them along, offered with the list while
   *  the setting can change; null when it isn't. */
  moveOthersLabel: string | null
  moveOthers: boolean
  setMoveOthers: (move: boolean) => void
  /** Takes the others along, while offered and ticked, to an account this panel
   *  doesn't list: `move` is given the account they leave, and `to` names
   *  the one they go to. */
  takeOthers: (to: string, move: (from: string) => Promise<string[]>) => void
  /** Takes the others along, while offered and ticked, to another of this panel's accounts. */
  takeOthersTo: (name: string) => void
}

const signInRequiredCodes: unknown[] = [
  'agents_claude_sign_in_required',
  'agents_antigravity_sign_in_required',
]

/** The refusal of a read that needs the account signed in first. */
export function claudeSignInRequired(error: unknown): boolean {
  return signInRequiredCodes.includes(
    (error as { code?: unknown } | null)?.code
  )
}

const ACCOUNT_NAME_MAX = 64

/** The account name `input` gives once trimmed, or null when Claude Code
 *  can't take it. */
export function claudeAccountName(input: string): string | null {
  const name = input.trim()
  if (
    !/^[a-zA-Z0-9_.@-]+$/.test(name) ||
    name.length > ACCOUNT_NAME_MAX ||
    name === '.' ||
    name === '..' ||
    name.endsWith('.lock')
  ) {
    return null
  }
  return name
}

function claudeAccountLabel(account: ClaudeAccount): string {
  return account.displayName || account.name
}

function labelForName(accounts: ClaudeAccount[], name: string): string {
  const account = accounts.find(a => a.name === name)
  return account ? claudeAccountLabel(account) : name
}

function unavailableNotice(
  cli: PwCodeAccountCli,
  allowed: boolean,
  installed: boolean,
  t: PwCodeTranslator<'agents'>
): string | null {
  if (cli === 'antigravity') {
    return allowed && installed ? null : t('antigravity.unavailable')
  }
  if (!allowed) {
    return t('claude.disabled')
  }
  return installed ? null : t('claude.notInstalled')
}

function viewWords(
  cli: PwCodeAccountCli,
  view: ClaudeAccountView,
  host: string,
  hint: string | null,
  handoff: boolean,
  accounts: ClaudeAccount[],
  t: PwCodeTranslator<'agents'>
): Pick<
  ClaudeAccountPanelState,
  'title' | 'description' | 'signInNote' | 'removeBody'
> {
  switch (view.kind) {
    case 'signIn':
    case 'remove':
    case 'rename': {
      const account = labelForName(accounts, view.account)
      const title = {
        signIn: `${cli}.signInTitle`,
        remove: 'claude.removeAccount',
        rename: 'claude.renameAccount',
      } as const
      return {
        title: t(title[view.kind]),
        description: t('claude.profileOnHost', { account, host }),
        signInNote: null,
        removeBody:
          view.kind === 'remove'
            ? t('claude.removeBody', { account, host })
            : null,
      }
    }
    case 'add':
      return {
        title: t('claude.addAccount'),
        description: t('claude.hostAccounts', { host }),
        signInNote: null,
        removeBody: null,
      }
    default:
      return {
        title: handoff ? t('claude.continueOnAnother') : t(`${cli}.accounts`),
        description: t('claude.hostAccounts', { host }),
        signInNote: hint ?? t(`${cli}.loginStaysOnHost`, { host }),
        removeBody: null,
      }
  }
}

interface RenameTarget {
  name: string
  scope: string
}

interface RenameDraft {
  target: RenameTarget
  value: string
  invalidMessage:
    | 'claude.invalidAccountName'
    | 'claude.reservedDisplayName'
    | null
  pending: boolean
  error: unknown
}

function useAccountRename(
  rename: ((name: string, displayName: string) => Promise<void>) | undefined,
  scope: string,
  enabled: boolean,
  disabled: boolean,
  accounts: ClaudeAccount[],
  t: PwCodeTranslator<'agents'>
) {
  const [draft, setDraft] = useState<RenameDraft | null>(null)
  const [returnAccount, setReturnAccount] = useState<RenameTarget | null>(null)
  const current = useRef(draft)
  const permission = useRef({ enabled, disabled, scope, accounts })
  permission.current = { enabled, disabled, scope, accounts }
  const findAccount = (name: string) =>
    permission.current.accounts.find(a => a.name === name)
  const update = (next: RenameDraft | null) => {
    current.current = next
    setDraft(next)
  }
  useEffect(() => {
    const editing = current.current
    if (!enabled || (editing && editing.target.scope !== scope)) {
      current.current = null
      setDraft(null)
    }
    setReturnAccount(target =>
      enabled && target?.scope === scope ? target : null
    )
  }, [enabled, scope])
  const finish = (target: RenameTarget) => {
    update(null)
    setReturnAccount(target)
  }
  const canEdit = () =>
    permission.current.enabled &&
    !permission.current.disabled &&
    permission.current.scope === scope &&
    !current.current?.pending
  const activeDraft = enabled && draft?.target.scope === scope ? draft : null
  const editingDraft = () => {
    const editing = current.current
    return editing && editing.target === activeDraft?.target && canEdit()
      ? editing
      : null
  }
  const save = async (
    renameAccount: NonNullable<typeof rename>,
    editing: RenameDraft,
    value: string
  ) => {
    const { target } = editing
    const saving = { ...editing, pending: true, error: null }
    update(saving)
    try {
      await renameAccount(target.name, value)
      if (current.current === saving) {
        finish(target)
      }
    } catch (error) {
      if (current.current === saving) {
        update({ ...saving, pending: false, error })
      }
    }
  }
  const submit = async () => {
    const editing = editingDraft()
    if (!editing || !rename) {
      return
    }
    const { target } = editing
    const value = claudeAccountName(editing.value)
    if (value === null) {
      update({ ...editing, invalidMessage: 'claude.invalidAccountName' })
      return
    }
    const account = findAccount(target.name)
    if (account && value === claudeAccountLabel(account)) {
      finish(target)
      return
    }
    if (value !== target.name && value.toLowerCase() === 'default') {
      update({ ...editing, invalidMessage: 'claude.reservedDisplayName' })
      return
    }
    await save(rename, editing, value)
  }
  const form: ClaudeAccountRenameForm | null = activeDraft
    ? {
        value: activeDraft.value,
        label: t('claude.displayName'),
        invalidMessage:
          activeDraft.invalidMessage && t(activeDraft.invalidMessage),
        maxLength: ACCOUNT_NAME_MAX,
        pending: activeDraft.pending,
        error: activeDraft.error,
        disabled: disabled || activeDraft.pending,
        submitLabel: t('claude.saveDisplayName'),
        change: value => {
          const editing = editingDraft()
          if (editing) {
            update({ ...editing, value, invalidMessage: null, error: null })
          }
        },
        submit,
      }
    : null
  return {
    form,
    account: activeDraft?.target.name,
    returnAccount:
      enabled && returnAccount?.scope === scope ? returnAccount.name : null,
    start: (name: string) => {
      if (current.current || !canEdit() || name === 'default') {
        return
      }
      const account = findAccount(name)
      if (account) {
        setReturnAccount(null)
        update({
          target: { name, scope },
          value: claudeAccountLabel(account),
          invalidMessage: null,
          pending: false,
          error: null,
        })
      }
    },
    back: () => {
      const editing = current.current
      if (
        editing &&
        editing.target === activeDraft?.target &&
        !editing.pending
      ) {
        finish(editing.target)
      }
    },
  }
}

function listControls(
  view: ClaudeAccountView,
  available: boolean,
  canAdd: boolean
): Pick<ClaudeAccountPanelState, 'showAdd' | 'showRefresh'> {
  const showRefresh = available && view.kind === 'list'
  return { showAdd: showRefresh && canAdd, showRefresh }
}

function startRows(
  accounts: ClaudeAccount[],
  selected: string | null | undefined,
  claudeLogin: boolean
): Pick<
  ClaudeAccountPanelState,
  'startIndex' | 'selectedIndex' | 'firstEnabledIndex'
> {
  const selectedIndex = accounts.findIndex(a => a.name === selected)
  const firstEnabledIndex = accounts.findIndex(
    a => claudeLogin || !a.signInRequired
  )
  return {
    startIndex: startIndexOf(selectedIndex, firstEnabledIndex),
    selectedIndex,
    firstEnabledIndex,
  }
}

function startIndexOf(selectedIndex: number, firstEnabledIndex: number) {
  return selectedIndex < 0 ? firstEnabledIndex : selectedIndex
}

/** The rows a list shows: a signed-out `default`, the machine's own login,
 *  only while it is the account selected. */
function listedAccounts<Account extends ClaudeAccount>(
  accounts: Account[],
  selected: string | null | undefined
): Account[] {
  if (selected === 'default') {
    return accounts
  }
  return accounts.filter(a => a.name !== 'default' || !a.signInRequired)
}

/** Moves a host's highlight to the list's start row, then back to it each
 *  time the selected or first enabled row changes, such as when the
 *  accounts' sign-in states arrive. */
export function useClaudeAccountStartRow(
  panel: Pick<ClaudeAccountPanelState, 'selectedIndex' | 'firstEnabledIndex'>,
  setActive: (index: number) => void
): void {
  const { selectedIndex, firstEnabledIndex } = panel
  useEffect(() => {
    setActive(startIndexOf(selectedIndex, firstEnabledIndex))
  }, [selectedIndex, firstEnabledIndex, setActive])
}

function signInHint(
  cli: PwCodeAccountCli,
  claudeLogin: boolean,
  t: PwCodeTranslator<'agents'>
): string | null {
  return claudeLogin ? null : t(`${cli}.loginOnHost`)
}

function accountDetail(
  account: ClaudeAccount,
  hint: string | null
): ClaudeAccountDetail | null {
  if (account.signInRequired && hint !== null) {
    return { kind: 'signInHint', text: hint }
  }
  return account.email ? { kind: 'email', text: account.email } : null
}

/** The accounts `cli`, Claude Code by default, keeps on a machine, and the
 *  steps a panel listing them takes: adding, signing in, removing after a
 *  confirmation the host shows, and choosing one for the `account` setting. */
export function useClaudeAccountPanel<
  Account extends ClaudeAccount = ClaudeAccount,
>(
  calls: ClaudeAccountCalls<Account>,
  {
    cli = 'claude',
    machine,
    machineName,
    sessionId,
    claudeInstalled,
    claudeAllowed,
    claudeLogin = false,
    claudeAccountRemove = false,
    claudeAccountRename = false,
    waitingAtLimit,
    account,
    onClose,
    onSelect,
    onSelectedRemoved,
    onMovedOthers,
    onMoveError,
  }: {
    cli?: PwCodeAccountCli | undefined
    machine: string
    machineName: string
    sessionId?: string | undefined
    claudeInstalled: boolean
    claudeAllowed: boolean
    /** The machine can sign accounts in from here. */
    claudeLogin?: boolean | undefined
    /** The machine can remove accounts from here. */
    claudeAccountRemove?: boolean | undefined
    claudeAccountRename?: boolean | undefined
    /** The session's turn waits at its account's usage limit, as
     *  `usePwCodeSessionScreen`'s `waitingAtLimit` says. */
    waitingAtLimit?: boolean | undefined
    account: BoundSetting
    onClose: () => void
    /** Crossing from another provider must also choose a Claude model before closing. */
    onSelect?: ((name: string) => void) | undefined
    /** Takes over the fall back to `default` once the selected account is removed. */
    onSelectedRemoved?: ((next: string) => void) | undefined
    /** Called once a pick has taken other sessions along, with the words to
     *  tell the reader, how many moved and the account they moved to. */
    onMovedOthers?:
      | ((message: string, moved: number, account: string) => void)
      | undefined
    onMoveError?: ((error: unknown) => void) | undefined
  }
): ClaudeAccountPanelState<Account> {
  const t = usePwCodeTranslations('agents')
  const [adding, setAdding] = useState(false)
  const [signIn, setSignIn] = useState<string | null>(null)
  const [removing, setRemoving] = useState<string | null>(null)
  const [refreshError, setRefreshError] = useState<unknown>(null)
  const [refreshingModels, setRefreshingModels] = useState(false)
  const available = claudeAllowed && claudeInstalled
  const catalog = calls.useClaudeAccounts(
    machine,
    sessionId,
    available,
    waitingAtLimit
  )
  const refreshModels = calls.useRefreshClaudeModels(machine, sessionId)
  const deleteAccount = calls.useRemoveClaudeAccount(machine, sessionId)
  const [mountedRenameHook] = useState(() => calls.useRenameClaudeAccount)
  const useRenameClaudeAccount =
    mountedRenameHook ?? useUnavailableClaudeAccountRename
  const renameAccount = useRenameClaudeAccount(machine, sessionId)
  const canRename =
    available &&
    claudeAccountRename &&
    mountedRenameHook === calls.useRenameClaudeAccount &&
    renameAccount !== undefined
  const rename = useAccountRename(
    renameAccount,
    JSON.stringify([machine, sessionId]),
    canRename,
    !!account.disabled,
    catalog.accounts,
    t
  )
  const selected = account.value || undefined
  const takeAlong = useTakeAlong(calls, {
    machine,
    sessionId,
    waitingAtLimit,
    selected,
    accounts: catalog.accounts,
    onMovedOthers,
    onMoveError,
  })
  // A menu keeps the actions it opened with; the session may start saving while it is open.
  const chooser = useRef({ login: claudeLogin, disabled: account.disabled })
  chooser.current = { login: claudeLogin, disabled: account.disabled }
  const isDisabled = (a: ClaudeAccount) =>
    !!chooser.current.disabled || (!!a.signInRequired && !chooser.current.login)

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
            // A signed-out account is no refresh failure: its row says so, or is left out.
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
    if (onSelect) {
      onSelect(name)
      return
    }
    account.onChange(name)
    takeAlong.to(name)
    onClose()
  }
  const unlessDisabled = (run: () => void) => () => {
    if (!chooser.current.disabled) {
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
    if (canRename && a.name !== 'default') {
      entries.push({
        kind: 'rename',
        label: t('claude.rename'),
        destructive: false,
        run: () => rename.start(a.name),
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
          : rename.account !== undefined
            ? { kind: 'rename', account: rename.account }
            : { kind: 'list' }
  const hint = signInHint(cli, claudeLogin, t)
  const canAdd = claudeLogin && !account.disabled
  const controls = listControls(view, available, canAdd)
  const listed = listedAccounts(catalog.accounts, account.value)

  return {
    available,
    notice: unavailableNotice(cli, claudeAllowed, claudeInstalled, t),
    view,
    ...viewWords(
      cli,
      view,
      machineName,
      hint,
      takeAlong.handoff,
      catalog.accounts,
      t
    ),
    rename: view.kind === 'rename' ? rename.form : null,
    renameReturnAccount: view.kind === 'list' ? rename.returnAccount : null,
    emptyHint: hint,
    accounts: listed,
    loading: catalog.loading,
    loadedUsage: catalog.loadedUsage,
    error: catalog.error || refreshError,
    empty: !catalog.loading && !catalog.error && listed.length === 0,
    refreshing: catalog.refreshing || refreshingModels,
    canAdd,
    ...controls,
    ...startRows(listed, account.value, claudeLogin),
    isDisabled,
    label: claudeAccountLabel,
    detail: a => accountDetail(a, hint),
    choose: a => {
      if (isDisabled(a)) {
        return
      }
      if (a.signInRequired) {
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
        ? () => {
            // The list says how a pick that first reads the account's models goes.
            setSignIn(null)
            select(view.account)
          }
        : undefined,
    back: () => {
      if (view.kind === 'signIn') {
        setSignIn(null)
        void refresh()
      } else if (view.kind === 'remove') {
        setRemoving(null)
      } else if (view.kind === 'rename') {
        rename.back()
      } else {
        setAdding(false)
      }
    },
    refresh: () => refresh(),
    removeAccount: async name => {
      await deleteAccount(name)
      if (account.value === name && !account.disabled) {
        const fallBack = onSelectedRemoved ?? account.onChange
        fallBack('default')
      }
      setRemoving(null)
    },
    handoff: takeAlong.handoff,
    others: takeAlong.others,
    moveOthersLabel:
      controls.showRefresh && takeAlong.others > 0 && !account.disabled
        ? t('claude.moveOthers', {
            count: takeAlong.others,
            account: labelForName(catalog.accounts, takeAlong.from),
          })
        : null,
    moveOthers: takeAlong.moveOthers,
    setMoveOthers: takeAlong.setMoveOthers,
    takeOthers: (to, move) => {
      if (!account.disabled) {
        takeAlong.take(to, to, move)
      }
    },
    takeOthersTo: name => {
      if (!account.disabled) {
        takeAlong.to(name)
      }
    },
  }
}

/** The other sessions on the account a session leaves, and their move along
 *  with it while the reader leaves them ticked. */
function useTakeAlong(
  calls: Pick<ClaudeAccountCalls, 'useMoveClaudeAccountSessions'>,
  {
    machine,
    sessionId,
    waitingAtLimit,
    selected,
    accounts,
    onMovedOthers,
    onMoveError,
  }: {
    machine: string
    sessionId: string | undefined
    waitingAtLimit: boolean | undefined
    selected: string | undefined
    accounts: ClaudeAccount[]
    onMovedOthers?:
      | ((message: string, moved: number, account: string) => void)
      | undefined
    onMoveError?: ((error: unknown) => void) | undefined
  }
) {
  const t = usePwCodeTranslations('agents')
  const [moveOthers, setMoveOthers] = useState(true)
  const moveSessions = calls.useMoveClaudeAccountSessions(machine, sessionId)
  const handoff = !!sessionId && waitingAtLimit === true
  const from = selected ?? 'default'
  const others = handoff
    ? (accounts
        .find(a => a.name === from)
        ?.sessions?.filter(id => id !== sessionId).length ?? 0)
    : 0
  const take = (
    name: string,
    label: string,
    move: (from: string) => Promise<string[]>
  ) => {
    if (moveOthers && others > 0) {
      move(from).then(
        moved =>
          onMovedOthers?.(
            t('claude.movedOthers', { count: moved.length, account: label }),
            moved.length,
            name
          ),
        cause => onMoveError?.(cause)
      )
    }
  }
  return {
    handoff,
    from,
    others,
    moveOthers,
    setMoveOthers,
    take,
    to: (name: string) => {
      if (name !== from) {
        take(name, labelForName(accounts, name), () => moveSessions(from, name))
      }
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
  /** The longest name Claude Code takes, for the field to stop at. */
  maxLength: number
  change: (value: string) => void
  submit: () => void
} {
  const [name, setName] = useState('')
  const [invalid, setInvalid] = useState(false)
  return {
    name,
    invalid,
    maxLength: ACCOUNT_NAME_MAX,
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
