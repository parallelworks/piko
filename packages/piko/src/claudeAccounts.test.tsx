// @vitest-environment jsdom
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { SWRConfig } from 'swr'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agents.json'
import { type Call, fakeApi, type Reply } from '../test/fakeApi'
import {
  type ClaudeAccount,
  claudeAccountName,
  claudeSignInRequired,
  useClaudeAccountName,
  useClaudeAccountPanel,
  useClaudeAccountRemoval,
  useClaudeAccountStartRow,
} from './claudeAccounts'
import { createPwCodeApi } from './createPwCodeApi'
import { useClaudeAccountUsage } from './usageLimits'

const machine = '0123456789abcdef01234567'
const accountsPath = `/api/code/machines/${machine}/claude-code/accounts`
const modelsPath = `/api/code/machines/${machine}/claude-code/models`
const signInRequired = { code: 'agents_claude_sign_in_required' }

function wrapper({ children }: { children: ReactNode }) {
  return (
    <SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}>
      <IntlProvider
        locale='en'
        timeZone='America/Chicago'
        messages={{ agents: en }}
      >
        {children}
      </IntlProvider>
    </SWRConfig>
  )
}

afterEach(cleanup)

/** A machine holding `accounts`, whose signed-out accounts refuse model reads. */
function accountsMachine(initial: ClaudeAccount[]) {
  const state = {
    accounts: initial,
    rename: (name: string, displayName: string): Reply | Promise<Reply> => {
      state.accounts = state.accounts.map(a =>
        a.name === name ? { ...a, displayName } : a
      )
      return { status: 204 }
    },
    remove: (): Reply => ({ status: 204 }),
  }
  const fake = fakeApi((call: Call) => {
    if (
      call.method === 'POST' &&
      call.path.startsWith(`${accountsPath}/`) &&
      call.path.endsWith('/rename')
    ) {
      const name = call.path.slice(accountsPath.length + 1, -'/rename'.length)
      return state.rename(
        name,
        (call.body as { displayName: string }).displayName
      )
    }
    if (call.method === 'DELETE') {
      return state.remove()
    }
    if (call.path === accountsPath) {
      return {
        body:
          call.query['namesOnly'] === 'true'
            ? state.accounts.map(({ name, displayName }) => ({
                name,
                displayName,
              }))
            : state.accounts,
      }
    }
    if (call.path === modelsPath) {
      const account = state.accounts.find(
        a => a.name === (call.query['account'] ?? 'default')
      )
      return account?.signInRequired
        ? { status: 403, body: signInRequired }
        : { body: [{ id: 'claude-code/sonnet', name: 'Sonnet' }] }
    }
    throw new Error(`unexpected ${call.method} ${call.path}`)
  })
  return { ...fake, state, api: createPwCodeApi(fake.client) }
}

type PanelOptions = {
  selected?: string
  disabled?: boolean
  login?: boolean
  remove?: boolean
  rename?: boolean
  legacyAdapter?: boolean
  allowed?: boolean
  installed?: boolean
}

function renderPanel(initial: ClaudeAccount[], options: PanelOptions = {}) {
  const machineApi = accountsMachine(initial)
  const onChange = vi.fn()
  const onClose = vi.fn()
  const { useRenameClaudeAccount: _renameHook, ...legacyApi } = machineApi.api
  const hook = renderHook(
    ({
      selected,
      disabled,
      login = true,
      remove,
      rename,
      legacyAdapter,
      allowed = true,
      installed = true,
    }) =>
      useClaudeAccountPanel(legacyAdapter ? legacyApi : machineApi.api, {
        machine,
        machineName: 'My computer',
        claudeInstalled: installed,
        claudeAllowed: allowed,
        claudeLogin: login,
        claudeAccountRemove: remove,
        claudeAccountRename: rename,
        account: { value: selected, onChange, disabled },
        onClose,
      }),
    { wrapper, initialProps: options }
  )
  return { ...machineApi, ...hook, onChange, onClose }
}

const signedIn: ClaudeAccount[] = [
  { name: 'default', email: 'me@example.test' },
  { name: 'work', email: 'work@example.test' },
  { name: 'lab', signInRequired: true },
]

it('chooses a signed-in account and closes, and opens sign-in for a signed-out one', async () => {
  const { result, onChange, onClose } = renderPanel(signedIn, {
    selected: 'default',
  })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  expect(result.current.view).toEqual({ kind: 'list' })
  const [, work, lab] = result.current.accounts
  expect(result.current.isDisabled(lab!)).toBe(false)

  act(() => result.current.choose(lab!))
  expect(result.current.view).toEqual({ kind: 'signIn', account: 'lab' })
  expect(onChange).not.toHaveBeenCalled()

  await act(async () => result.current.back())
  await waitFor(() => expect(result.current.refreshing).toBe(false))
  act(() => result.current.choose(work!))
  expect(onChange).toHaveBeenCalledWith('work')
  expect(onClose).toHaveBeenCalledTimes(1)
})

it('lets the user choose an account while another refreshes its usage', async () => {
  const { result, onChange, onClose } = renderPanel(
    [
      { name: 'default', refreshing: true },
      { name: 'work', email: 'work@example.test' },
    ],
    { selected: 'default' }
  )
  await waitFor(() => expect(result.current.accounts[0]?.refreshing).toBe(true))
  const work = result.current.accounts[1]!
  expect(result.current.isDisabled(work)).toBe(false)
  act(() => result.current.choose(work))
  expect(onChange).toHaveBeenCalledWith('work')
  expect(onClose).toHaveBeenCalledTimes(1)
})

it('keeps signed-out accounts out of reach where the machine cannot sign in', async () => {
  const { result } = renderPanel(signedIn, { login: false })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  const lab = result.current.accounts[2]!
  expect(result.current.isDisabled(lab)).toBe(true)
  expect(result.current.canAdd).toBe(false)
  expect(result.current.actions(lab)).toEqual([])
})

it('lists a signed-out default only while it is the account selected', async () => {
  const accounts: ClaudeAccount[] = [
    { name: 'default', signInRequired: true },
    { name: 'work', email: 'work@example.test' },
  ]
  const { result, rerender } = renderPanel(accounts, { selected: 'work' })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  const listed = () => {
    const { accounts, empty, selectedIndex, firstEnabledIndex, startIndex } =
      result.current
    return {
      names: accounts.map(a => a.name),
      empty,
      selectedIndex,
      firstEnabledIndex,
      startIndex,
    }
  }
  expect(listed()).toEqual({
    names: ['work'],
    empty: false,
    selectedIndex: 0,
    firstEnabledIndex: 0,
    startIndex: 0,
  })

  rerender({ selected: 'default' })
  expect(listed()).toEqual({
    names: ['default', 'work'],
    empty: false,
    selectedIndex: 0,
    firstEnabledIndex: 0,
    startIndex: 0,
  })

  rerender({ selected: 'default', login: false })
  expect(listed()).toEqual({
    names: ['default', 'work'],
    empty: false,
    selectedIndex: 0,
    firstEnabledIndex: 1,
    startIndex: 0,
  })
})

it('calls the list empty when a signed-out default is its only account', async () => {
  const { result } = renderPanel([{ name: 'default', signInRequired: true }])
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  expect(result.current.accounts).toEqual([])
  expect(result.current.empty).toBe(true)
  expect(result.current.selectedIndex).toBe(-1)
})

it('offers each row the actions the machine and the setting allow', async () => {
  const { result, rerender, onChange } = renderPanel(signedIn, {
    selected: 'default',
    remove: true,
  })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  const [primary, work, lab] = result.current.accounts
  const offered = (a: ClaudeAccount) =>
    result.current.actions(a).map(({ kind, label, destructive }) => ({
      kind,
      label,
      destructive,
    }))
  expect(offered(primary!)).toEqual([
    { kind: 'use', label: en.claude.useAccount, destructive: false },
    { kind: 'signInAgain', label: en.claude.signInAgain, destructive: false },
  ])
  expect(offered(lab!)).toEqual([
    { kind: 'signIn', label: en.claude.signIn, destructive: false },
    { kind: 'remove', label: en.claude.remove, destructive: true },
  ])

  const opened = result.current.actions(work!)
  rerender({ selected: 'default', remove: true, disabled: true })
  expect(result.current.actions(work!)).toEqual([])
  expect(result.current.canAdd).toBe(false)
  act(() => opened.find(a => a.kind === 'use')?.run())
  expect(onChange).not.toHaveBeenCalled()

  rerender({ selected: 'default', remove: true })
  act(() => opened.find(a => a.kind === 'remove')?.run())
  expect(result.current.view).toEqual({ kind: 'remove', account: 'work' })
})

it('adds an account through its sign-in, then reloads the list and the models of both accounts', async () => {
  const { result, calls, state } = renderPanel(signedIn)
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  act(() => result.current.add())
  expect(result.current.view).toEqual({ kind: 'add' })
  act(() => result.current.startSignIn('new'))
  expect(result.current.view).toEqual({ kind: 'signIn', account: 'new' })
  expect(result.current.selectSignedIn).toBeTypeOf('function')

  state.accounts = [...signedIn, { name: 'new', email: 'new@example.test' }]
  calls.length = 0
  await act(async () => result.current.finishSignIn())
  await waitFor(() => expect(result.current.refreshing).toBe(false))
  expect(
    calls
      .filter(c => c.path === modelsPath)
      .map(c => c.query)
      .sort((a, b) => (a['account'] ?? '').localeCompare(b['account'] ?? ''))
  ).toEqual([{ refresh: 'true' }, { account: 'new', refresh: 'true' }])
  expect(result.current.error).toBeNull()

  await act(async () => result.current.back())
  expect(result.current.view).toEqual({ kind: 'list' })
  await waitFor(() =>
    expect(result.current.accounts.map(a => a.name)).toContain('new')
  )
})

it('passes over a selected account still signed out while another signs in, but not other failures', async () => {
  const accounts: ClaudeAccount[] = [
    { name: 'default', signInRequired: true },
    { name: 'work', signInRequired: true },
  ]
  const { result, state, answer } = renderPanel(accounts)
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  act(() => result.current.startSignIn('work'))
  state.accounts = [accounts[0]!, { name: 'work' }]
  await act(async () => result.current.finishSignIn())
  expect(result.current.error).toBeNull()

  answer(call =>
    call.path === accountsPath && call.query['refresh'] === 'true'
      ? { status: 500, body: { code: 'internal_server_error' } }
      : { body: [] }
  )
  await act(async () => result.current.refresh())
  expect(result.current.error).toEqual({ code: 'internal_server_error' })
})

it.each([
  ['the policy', { allowed: false }],
  ['the sign-in capability', { login: false }],
])(
  'drops a sign-in when %s goes away, and does not restart it when it returns',
  async (_reason, revoked) => {
    const { result, rerender } = renderPanel(signedIn)
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    act(() => result.current.startSignIn('lab'))
    rerender(revoked)
    expect(result.current.view).toEqual({ kind: 'list' })
    rerender({})
    expect(result.current.view).toEqual({ kind: 'list' })
  }
)

it('says why Claude Code cannot run on the machine, its policy before its install', async () => {
  const notice = (options: PanelOptions) =>
    renderPanel(signedIn, options).result.current.notice
  expect(notice({ allowed: false, installed: false })).toBe(en.claude.disabled)
  expect(notice({ installed: false })).toBe(en.claude.notInstalled)
  const { result } = renderPanel(signedIn)
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  expect(result.current.notice).toBeNull()
})

it('words each view, naming the machine or the account on it the view acts on, and keeps the list’s controls to the list', async () => {
  const { result } = renderPanel(signedIn, { remove: true })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  const heading = () => {
    const { title, description, signInNote, removeBody, showAdd, showRefresh } =
      result.current
    return { title, description, signInNote, removeBody, showAdd, showRefresh }
  }
  const away = { signInNote: null, removeBody: null, showAdd: false }
  expect(heading()).toEqual({
    title: en.claude.accounts,
    description: 'Accounts on My computer',
    signInNote: 'Your Claude Code login stays on My computer.',
    removeBody: null,
    showAdd: true,
    showRefresh: true,
  })
  act(() => result.current.add())
  expect(heading()).toEqual({
    ...away,
    title: en.claude.addAccount,
    description: 'Accounts on My computer',
    showRefresh: false,
  })
  act(() => result.current.startSignIn('lab'))
  expect(heading()).toEqual({
    ...away,
    title: en.claude.signInTitle,
    description: 'lab on My computer',
    showRefresh: false,
  })
  await act(async () => result.current.back())
  await waitFor(() => expect(result.current.refreshing).toBe(false))
  act(() =>
    result.current
      .actions(result.current.accounts[1]!)
      .find(a => a.kind === 'remove')
      ?.run()
  )
  expect(heading()).toEqual({
    title: en.claude.removeAccount,
    description: 'work on My computer',
    signInNote: null,
    removeBody: 'Sign work out and remove it from My computer?',
    showAdd: false,
    showRefresh: false,
  })
})

it('shows adding only where an account can be added, and neither control where Claude Code cannot run', async () => {
  const controls = async (options: PanelOptions) => {
    const { result } = renderPanel(signedIn, options)
    await waitFor(() => expect(result.current.loading).toBe(false))
    const { showAdd, showRefresh } = result.current
    cleanup()
    return { showAdd, showRefresh }
  }
  expect(await controls({})).toEqual({ showAdd: true, showRefresh: true })
  expect(await controls({ login: false })).toEqual({
    showAdd: false,
    showRefresh: true,
  })
  expect(await controls({ disabled: true })).toEqual({
    showAdd: false,
    showRefresh: true,
  })
  for (const unavailable of [{ allowed: false }, { installed: false }]) {
    const { result } = renderPanel(signedIn, unavailable)
    expect(result.current).toMatchObject({
      showAdd: false,
      showRefresh: false,
    })
    cleanup()
  }
})

it('starts the list on the selected account, else the first one signed in or that can sign in here', async () => {
  const startIndex = async (
    accounts: ClaudeAccount[],
    options: PanelOptions = {}
  ) => {
    const { result } = renderPanel(accounts, options)
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    const { startIndex, isDisabled } = result.current
    const disabled = result.current.accounts.map(isDisabled)
    cleanup()
    return { startIndex, disabled }
  }
  const signedOutFirst: ClaudeAccount[] = [
    { name: 'lab', signInRequired: true },
    { name: 'default', email: 'me@example.test' },
    { name: 'work', email: 'work@example.test' },
  ]
  expect(
    (await startIndex(signedOutFirst, { selected: 'work' })).startIndex
  ).toBe(2)
  expect((await startIndex(signedOutFirst)).startIndex).toBe(0)
  expect((await startIndex(signedOutFirst, { login: false })).startIndex).toBe(
    1
  )
  expect(
    (await startIndex(signedOutFirst, { login: false, selected: 'gone' }))
      .startIndex
  ).toBe(1)
  expect(
    (await startIndex(signedOutFirst, { login: false, selected: 'lab' }))
      .startIndex
  ).toBe(0)
  expect(await startIndex(signedOutFirst, { disabled: true })).toEqual({
    startIndex: 0,
    disabled: [true, true, true],
  })
  expect(
    (
      await startIndex([{ name: 'lab', signInRequired: true }], {
        login: false,
      })
    ).startIndex
  ).toBe(-1)
  expect((await startIndex([])).startIndex).toBe(-1)
})

it('says to sign in on the machine itself where it cannot sign in from here', async () => {
  const { result, rerender } = renderPanel(signedIn, { login: false })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  const [primary, , lab] = result.current.accounts
  const expired = {
    name: 'old',
    email: 'old@example.test',
    signInRequired: true,
  }
  expect(result.current.signInNote).toBe(en.claude.loginOnHost)
  expect(result.current.emptyHint).toBe(en.claude.loginOnHost)
  expect(result.current.detail(lab!)).toEqual({
    kind: 'signInHint',
    text: en.claude.loginOnHost,
  })
  expect(result.current.detail(expired)).toEqual({
    kind: 'signInHint',
    text: en.claude.loginOnHost,
  })
  expect(result.current.detail(primary!)).toEqual({
    kind: 'email',
    text: 'me@example.test',
  })

  rerender({ login: true })
  expect(result.current.emptyHint).toBeNull()
  expect(result.current.detail(lab!)).toBeNull()
  expect(result.current.detail(expired)).toEqual({
    kind: 'email',
    text: 'old@example.test',
  })
  expect(result.current.detail(primary!)).toEqual({
    kind: 'email',
    text: 'me@example.test',
  })
})

it('moves the highlight to the start row, and back to the selection each time the first enabled row moves', async () => {
  const usage = Promise.withResolvers<Reply>()
  const accounts: ClaudeAccount[] = [
    { name: 'lab', signInRequired: true },
    { name: 'default', email: 'me@example.test' },
    { name: 'work', email: 'work@example.test' },
  ]
  const fake = fakeApi(call => {
    if (call.path === accountsPath && call.query['namesOnly'] === 'true') {
      return { body: accounts.map(({ name }) => ({ name })) }
    }
    if (call.path === accountsPath) {
      return usage.promise
    }
    throw new Error(`unexpected ${call.method} ${call.path}`)
  })
  const api = createPwCodeApi(fake.client)
  const setActive = vi.fn()
  const { result, rerender } = renderHook(
    () => {
      const panel = useClaudeAccountPanel(api, {
        machine,
        machineName: 'My computer',
        claudeInstalled: true,
        claudeAllowed: true,
        claudeLogin: false,
        account: { value: 'work', onChange: vi.fn() },
        onClose: vi.fn(),
      })
      useClaudeAccountStartRow(panel, setActive)
      return panel
    },
    { wrapper }
  )
  expect(setActive.mock.calls).toEqual([[-1]])

  await waitFor(() => expect(result.current.accounts).toHaveLength(3))
  expect(result.current).toMatchObject({
    selectedIndex: 2,
    firstEnabledIndex: 0,
    startIndex: 2,
  })
  expect(setActive.mock.calls).toEqual([[-1], [2]])

  await act(async () => usage.resolve({ body: accounts }))
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  expect(result.current).toMatchObject({
    selectedIndex: 2,
    firstEnabledIndex: 1,
    startIndex: 2,
  })
  expect(setActive.mock.calls).toEqual([[-1], [2], [2]])

  rerender()
  await act(async () => {})
  expect(setActive).toHaveBeenCalledTimes(3)
})

describe('renaming an account', () => {
  const accounts: ClaudeAccount[] = [
    { name: 'default', displayName: '' },
    { name: 'work', displayName: 'Office', sessions: ['session'] },
    { name: 'lab', signInRequired: true },
  ]
  const mutations = (calls: Call[]) => calls.filter(c => c.method === 'POST')
  const renameAction = (
    panel: ReturnType<typeof useClaudeAccountPanel>,
    index = 1
  ) => panel.actions(panel.accounts[index]!).find(a => a.kind === 'rename')

  it('offers a non-destructive Rename only on non-default accounts with the capability', async () => {
    const { result, rerender } = renderPanel(accounts)
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    expect(renameAction(result.current)).toBeUndefined()
    rerender({ rename: true, login: false })
    expect(renameAction(result.current, 0)).toBeUndefined()
    expect(renameAction(result.current)).toMatchObject({
      label: en.claude.rename,
      destructive: false,
    })
    expect(renameAction(result.current, 2)).toBeDefined()
    const stale = renameAction(result.current)!
    rerender({ rename: true, disabled: true })
    act(stale.run)
    expect(renameAction(result.current)).toBeUndefined()
    expect(result.current.view.kind).toBe('list')
  })

  it('keeps rename unavailable to an older adapter, even when the machine supports it', async () => {
    const { result, rerender } = renderPanel(accounts, {
      rename: true,
      legacyAdapter: true,
    })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    expect(renameAction(result.current)).toBeUndefined()
    rerender({ rename: true })
    expect(renameAction(result.current)).toBeUndefined()

    const modern = renderPanel(accounts, { rename: true })
    await waitFor(() => expect(modern.result.current.loadedUsage).toBe(true))
    const stale = renameAction(modern.result.current)!
    modern.rerender({ rename: true, legacyAdapter: true })
    act(stale.run)
    expect(renameAction(modern.result.current)).toBeUndefined()
    expect(modern.result.current.view.kind).toBe('list')
  })

  it('keeps a signed-out account unavailable for choosing but offers Rename', async () => {
    const { result, onChange, onClose } = renderPanel(accounts, {
      login: false,
      rename: true,
    })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    const lab = result.current.accounts[2]!
    expect(result.current.isDisabled(lab)).toBe(true)
    expect(result.current.actions(lab).map(a => a.kind)).toEqual(['rename'])
    act(() => result.current.choose(lab))
    expect(result.current.view.kind).toBe('list')
    expect(onChange).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
    act(renameAction(result.current, 2)!.run)
    expect(result.current.view).toEqual({ kind: 'rename', account: 'lab' })
  })

  it('reads the current label both when an old menu action opens and when the form submits', async () => {
    const { result, state, calls } = renderPanel(accounts, { rename: true })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    const action = renameAction(result.current)!
    state.accounts = accounts.map(a =>
      a.name === 'work' ? { ...a, displayName: 'Studio' } : a
    )
    await act(() => result.current.refresh())
    act(action.run)
    expect(result.current.rename?.value).toBe('Studio')

    state.accounts = accounts.map(a =>
      a.name === 'work' ? { ...a, displayName: 'Lab-2' } : a
    )
    await act(() => result.current.refresh())
    await act(() => result.current.rename!.submit())
    expect(mutations(calls).map(c => c.body)).toEqual([
      { displayName: 'Studio' },
    ])
    expect(result.current.view.kind).toBe('list')

    state.accounts = accounts.filter(a => a.name !== 'work')
    await act(() => result.current.refresh())
    act(action.run)
    expect(result.current.view.kind).toBe('list')
  })

  it('prefills the label, validates it, and lets Back discard edits or Save skip an unchanged name', async () => {
    const { result, calls, onChange, onClose } = renderPanel(accounts, {
      rename: true,
    })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    expect(result.current.accounts.map(result.current.label)).toEqual([
      'default',
      'Office',
      'lab',
    ])
    act(renameAction(result.current)!.run)
    expect(result.current.view).toEqual({ kind: 'rename', account: 'work' })
    expect(result.current.title).toBe(en.claude.renameAccount)
    expect(result.current.description).toBe('Office on My computer')
    expect(result.current.rename).toMatchObject({
      label: en.claude.displayName,
      submitLabel: en.claude.saveDisplayName,
      value: 'Office',
      maxLength: 64,
    })
    for (const [value, message] of [
      ['bad name', en.claude.invalidAccountName],
      ['DEFAULT', en.claude.reservedDisplayName],
    ] as const) {
      act(() => result.current.rename!.change(value))
      expect(result.current.rename?.invalidMessage).toBeNull()
      await act(() => result.current.rename!.submit())
      expect(result.current.rename?.invalidMessage).toBe(message)
    }
    act(() => result.current.back())
    expect(result.current.rename).toBeNull()
    expect(result.current.renameReturnAccount).toBe('work')
    act(renameAction(result.current)!.run)
    expect(result.current.renameReturnAccount).toBeNull()
    expect(result.current.rename?.value).toBe('Office')
    act(() => result.current.rename!.change(' Office '))
    await act(() => result.current.rename!.submit())
    expect(result.current.view.kind).toBe('list')
    expect(mutations(calls)).toEqual([])
    expect(onChange).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('holds the draft through pending and refusal, then saves to the stable account without selecting or closing', async () => {
    const { result, state, calls, onChange, onClose } = renderPanel(accounts, {
      rename: true,
      selected: 'work',
    })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    const request = Promise.withResolvers<Reply>()
    const save = state.rename
    state.rename = () => request.promise
    act(renameAction(result.current)!.run)
    act(() => result.current.rename!.change(' Studio '))
    const submit = result.current.rename!.submit
    act(() => {
      void submit()
      void submit()
    })
    expect(result.current.rename).toMatchObject({
      pending: true,
      disabled: true,
    })
    act(() => result.current.back())
    expect(result.current.view.kind).toBe('rename')
    await waitFor(() => expect(mutations(calls)).toHaveLength(1))

    const code = 'agents_claude_account_name_taken'
    await act(async () => request.resolve({ status: 409, body: { code } }))
    expect(result.current.rename).toMatchObject({
      value: ' Studio ',
      pending: false,
      error: { code },
    })
    state.rename = save
    await act(() => result.current.rename!.submit())
    expect(mutations(calls).map(({ path, body }) => ({ path, body }))).toEqual([
      { path: `${accountsPath}/work/rename`, body: { displayName: 'Studio' } },
      { path: `${accountsPath}/work/rename`, body: { displayName: 'Studio' } },
    ])
    expect(result.current.view.kind).toBe('list')
    expect(result.current.rename).toBeNull()
    expect(result.current.selectedIndex).toBe(1)
    expect(result.current.accounts[1]).toMatchObject({
      name: 'work',
      displayName: 'Studio',
    })

    act(renameAction(result.current)!.run)
    act(() => result.current.rename!.change('work'))
    await act(() => result.current.rename!.submit())
    expect(mutations(calls).at(-1)?.body).toEqual({ displayName: 'work' })
    expect(result.current.selectedIndex).toBe(1)
    expect(result.current.label(result.current.accounts[1]!)).toBe('work')
    expect(onChange).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('drops the draft if the capability goes away', async () => {
    const { result, rerender } = renderPanel(accounts, { rename: true })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    act(renameAction(result.current)!.run)
    act(() => result.current.rename!.change('Unsaved'))
    rerender({ rename: false })
    expect(result.current.rename).toBeNull()
    rerender({ rename: true })
    expect(result.current.view.kind).toBe('list')
    act(renameAction(result.current)!.run)
    expect(result.current.rename?.value).toBe('Office')
  })

  it('uses the label in sign-in and removal copy but keeps the stable target', async () => {
    const { result } = renderPanel(accounts, { remove: true })
    await waitFor(() => expect(result.current.loadedUsage).toBe(true))
    const actions = result.current.actions(result.current.accounts[1]!)
    act(actions.find(a => a.kind === 'signInAgain')!.run)
    expect(result.current.view).toEqual({ kind: 'signIn', account: 'work' })
    expect(result.current.description).toBe('Office on My computer')
    await act(async () => result.current.back())
    await waitFor(() => expect(result.current.refreshing).toBe(false))
    act(actions.find(a => a.kind === 'remove')!.run)
    expect(result.current.view).toEqual({ kind: 'remove', account: 'work' })
    expect(result.current.description).toBe('Office on My computer')
    expect(result.current.removeBody).toBe(
      'Sign Office out and remove it from My computer?'
    )
  })
})

it('drops a removal when removing goes away', async () => {
  const { result, rerender } = renderPanel(signedIn, { remove: true })
  await waitFor(() => expect(result.current.loadedUsage).toBe(true))
  act(() =>
    result.current
      .actions(result.current.accounts[1]!)
      .find(a => a.kind === 'remove')
      ?.run()
  )
  expect(result.current.view).toEqual({ kind: 'remove', account: 'work' })
  rerender({ remove: false })
  rerender({ remove: true })
  expect(result.current.view).toEqual({ kind: 'list' })
})

it('removes the selected account after confirmation, falling back to default', async () => {
  const machineApi = accountsMachine(signedIn)
  const onChange = vi.fn()
  const onClose = vi.fn()
  const { result } = renderHook(
    () => {
      const panel = useClaudeAccountPanel(machineApi.api, {
        machine,
        machineName: 'My computer',
        claudeInstalled: true,
        claudeAllowed: true,
        claudeLogin: true,
        claudeAccountRemove: true,
        account: { value: 'work', onChange },
        onClose,
      })
      const removal = useClaudeAccountRemoval(() => panel.removeAccount('work'))
      return { panel, removal }
    },
    { wrapper }
  )
  await waitFor(() => expect(result.current.panel.loadedUsage).toBe(true))
  act(() =>
    result.current.panel
      .actions(result.current.panel.accounts[1]!)
      .find(a => a.kind === 'remove')
      ?.run()
  )

  machineApi.state.remove = () => ({
    status: 409,
    body: { code: 'agents_claude_account_in_use' },
  })
  await act(async () => result.current.removal.confirm())
  expect(result.current.removal).toMatchObject({
    pending: false,
    error: { code: 'agents_claude_account_in_use' },
  })
  expect(result.current.panel.view).toEqual({ kind: 'remove', account: 'work' })
  expect(onChange).not.toHaveBeenCalled()

  machineApi.state.remove = () => ({ status: 204 })
  machineApi.state.accounts = signedIn.filter(a => a.name !== 'work')
  await act(async () => result.current.removal.confirm())
  expect(result.current.removal.error).toBeNull()
  expect(
    machineApi.calls.filter(c => c.method === 'DELETE').map(c => c.path)
  ).toEqual([`${accountsPath}/work`, `${accountsPath}/work`])
  expect(onChange).toHaveBeenCalledWith('default')
  expect(onClose).not.toHaveBeenCalled()
  expect(result.current.panel.view).toEqual({ kind: 'list' })
  await waitFor(() =>
    expect(result.current.panel.accounts.map(a => a.name)).not.toContain('work')
  )
})

describe('a pick while the session waits at its usage limit', () => {
  const sessionId = 'self'
  const sessionAccountsPath = `/api/code/machines/${machine}/sessions/${sessionId}/claude-code/accounts`
  const movePath = `/api/code/machines/${machine}/claude-code/accounts/work/move`
  const accounts: ClaudeAccount[] = [
    {
      name: 'work',
      displayName: 'Office',
      sessions: ['other', 'self', 'third'],
    },
    { name: 'default', sessions: ['self', 'fourth'] },
    { name: 'spare', displayName: 'Studio' },
  ]

  function renderHandoff(
    move: () => Reply = () => ({ body: { moved: ['other', 'third'] } })
  ) {
    const fake = fakeApi((call: Call) => {
      if (call.path === sessionAccountsPath) {
        return { body: accounts }
      }
      if (call.path === movePath) {
        return move()
      }
      return { body: [] }
    })
    const onChange = vi.fn()
    const onClose = vi.fn()
    const onMovedOthers = vi.fn()
    const onMoveError = vi.fn()
    const hook = renderHook<
      ReturnType<typeof useClaudeAccountPanel>,
      { waitingAtLimit: boolean; value: string; disabled?: boolean }
    >(
      ({ waitingAtLimit, value, disabled }) =>
        useClaudeAccountPanel(createPwCodeApi(fake.client), {
          machine,
          machineName: 'My computer',
          sessionId,
          claudeInstalled: true,
          claudeAllowed: true,
          claudeLogin: true,
          waitingAtLimit,
          account: { value, onChange, disabled },
          onClose,
          onMovedOthers,
          onMoveError,
        }),
      { wrapper, initialProps: { waitingAtLimit: true, value: 'work' } }
    )
    return { ...fake, ...hook, onChange, onClose, onMovedOthers, onMoveError }
  }

  const moves = (calls: Call[]) => calls.filter(c => c.path === movePath)

  it('takes the other sessions on the spent account along, leaving this one to its own switch', async () => {
    const { result, calls, onChange, onClose, onMovedOthers } = renderHandoff()
    await waitFor(() => expect(result.current.others).toBe(2))
    expect(result.current.handoff).toBe(true)
    expect(result.current.title).toBe(en.claude.continueOnAnother)
    expect(result.current.moveOthers).toBe(true)

    act(() => result.current.select('spare'))
    expect(onChange).toHaveBeenCalledWith('spare')
    expect(onClose).toHaveBeenCalled()
    await waitFor(() =>
      expect(onMovedOthers).toHaveBeenCalledWith(
        'Moved 2 other sessions to Studio',
        2,
        'spare'
      )
    )
    expect(moves(calls).map(c => c.body)).toEqual([
      { to: 'spare', except: sessionId },
    ])
  })

  it('says when no other session moved after all', async () => {
    const { result, onMovedOthers } = renderHandoff(() => ({
      body: { moved: [] },
    }))
    await waitFor(() => expect(result.current.others).toBe(2))
    act(() => result.current.select('spare'))
    await waitFor(() =>
      expect(onMovedOthers).toHaveBeenCalledWith(
        'No other session moved to Studio',
        0,
        'spare'
      )
    )
  })

  it('labels the option with the account they share, default when none is set', async () => {
    const { result, rerender } = renderHandoff()
    await waitFor(() => expect(result.current.others).toBe(2))
    expect(result.current.moveOthersLabel).toBe(
      'Also move 2 other sessions on Office'
    )

    rerender({ waitingAtLimit: true, value: '' })
    expect(result.current.others).toBe(1)
    expect(result.current.moveOthersLabel).toBe(
      'Also move 1 other session on default'
    )
  })

  it('offers the option only on the list, while the setting can change', async () => {
    const { result, rerender } = renderHandoff()
    await waitFor(() => expect(result.current.others).toBe(2))

    rerender({ waitingAtLimit: true, value: 'work', disabled: true })
    expect(result.current.others).toBe(2)
    expect(result.current.moveOthersLabel).toBeNull()

    rerender({ waitingAtLimit: true, value: 'work' })
    act(() => result.current.startSignIn('spare'))
    expect(result.current.view.kind).toBe('signIn')
    expect(result.current.moveOthersLabel).toBeNull()

    act(() => result.current.back())
    await waitFor(() => expect(result.current.refreshing).toBe(false))
    expect(result.current.moveOthersLabel).toBe(
      'Also move 2 other sessions on Office'
    )
  })

  it('moves only this session when asked to, or when it picks the account it is on', async () => {
    const { result, calls, onChange } = renderHandoff()
    await waitFor(() => expect(result.current.others).toBe(2))
    act(() => result.current.select('work'))
    act(() => result.current.setMoveOthers(false))
    act(() => result.current.select('spare'))
    expect(onChange.mock.calls).toEqual([['work'], ['spare']])
    expect(moves(calls)).toEqual([])
  })

  it('offers nothing to take along when the turn is not waiting', async () => {
    const { result, rerender } = renderHandoff()
    await waitFor(() => expect(result.current.others).toBe(2))
    rerender({ waitingAtLimit: false, value: 'work' })
    expect(result.current.handoff).toBe(false)
    expect(result.current.title).toBe(en.claude.accounts)
    expect(result.current.others).toBe(0)
    expect(result.current.moveOthersLabel).toBeNull()
  })

  it('reports a move the machine refused', async () => {
    const { result, onMoveError, onMovedOthers } = renderHandoff(() => ({
      status: 404,
      body: { code: 'not_found' },
    }))
    await waitFor(() => expect(result.current.others).toBe(2))
    act(() => result.current.select('spare'))
    await waitFor(() =>
      expect(onMoveError).toHaveBeenCalledWith(
        expect.objectContaining({ code: 'not_found' })
      )
    )
    expect(onMovedOthers).not.toHaveBeenCalled()
  })
})

it('takes only the names Claude Code can use for an account', () => {
  expect(claudeAccountName(' giraffesyo@pw ')).toBe('giraffesyo@pw')
  expect(claudeAccountName('a'.repeat(64))).toBe('a'.repeat(64))
  for (const invalid of [
    '',
    'two words',
    '.',
    '..',
    '.lock',
    'work.lock',
    'a'.repeat(65),
  ]) {
    expect(claudeAccountName(invalid)).toBeNull()
  }
})

it('continues from the name field only with a name Claude Code takes', () => {
  const onContinue = vi.fn()
  const { result } = renderHook(() => useClaudeAccountName(onContinue))
  expect(result.current.maxLength).toBe(64)
  act(() => result.current.change('work.lock'))
  act(() => result.current.submit())
  expect(result.current.invalid).toBe(true)
  expect(onContinue).not.toHaveBeenCalled()
  act(() => result.current.change(' work@pw '))
  expect(result.current.invalid).toBe(false)
  act(() => result.current.submit())
  expect(onContinue).toHaveBeenCalledWith('work@pw')
})

it('recognizes the refusal of an account that needs signing in', () => {
  expect(claudeSignInRequired(signInRequired)).toBe(true)
  expect(claudeSignInRequired({ code: 'forbidden' })).toBe(false)
  expect(claudeSignInRequired(null)).toBe(false)
})

describe('useClaudeAccountUsage', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-10-30T12:00:00Z'))
  })
  afterEach(() => vi.useRealTimers())

  const usage = (account: ClaudeAccount, loaded = true) =>
    renderHook(() => useClaudeAccountUsage(account, loaded), { wrapper }).result
      .current

  it('words why there is no usage to show', () => {
    expect(usage({ name: 'w', signInRequired: true, error: 'x' })).toEqual({
      status: en.claude.signedOut,
      limits: [],
    })
    expect(usage({ name: 'w', error: 'unreachable' }).status).toBe(
      en.claude.usageUnavailable
    )
    expect(usage({ name: 'w' }, false).status).toBe(en.claude.loadingUsage)
  })

  it('shows loading only until the refreshing account has usage to show', () => {
    const account = { name: 'w', refreshing: true }
    expect(usage(account)).toEqual({
      status: en.claude.loadingUsage,
      limits: [],
    })

    const { status, limits } = usage({
      ...account,
      fetchedAt: '2026-10-30T11:30:00Z',
      fiveHourUsedPercent: 42,
    })
    expect(status).toBeNull()
    expect(limits[0]?.used).toBe(42)
  })

  it('words each window’s use and when it resets', () => {
    const { status, limits } = usage({
      name: 'w',
      fiveHourUsedPercent: 0,
      fiveHourResetsAt: '2026-10-30T15:00:00Z',
      weeklyResetsAt: '2026-11-01T11:00:00Z',
    })
    expect(status).toBeNull()
    expect(limits).toEqual([
      {
        window: 'fiveHour',
        label: en.claude.fiveHourColumn,
        used: 0,
        reset: {
          at: expect.stringMatching(/^resets Fri, Oct 30, 10:00\sAM CDT$/),
          countdown: 'Resets in 3h',
          shortCountdown: 'in 3h',
        },
      },
      {
        window: 'week',
        label: en.claude.weekColumn,
        used: undefined,
        reset: expect.objectContaining({ countdown: 'Resets in 2d' }),
      },
    ])
  })

  it('counts down the last hour in minutes and leaves out a reset it cannot read', () => {
    const { limits } = usage({
      name: 'w',
      fiveHourResetsAt: '2026-10-30T12:04:30Z',
      weeklyResetsAt: 'soon',
    })
    expect(limits[0]?.reset?.shortCountdown).toBe('in 5m')
    expect(limits[1]?.reset).toBeNull()
  })
})
