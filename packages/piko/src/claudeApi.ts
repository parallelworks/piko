// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import { useEffect, useRef, useState } from 'react'
import { type ScopedMutator, useSWRConfig } from 'swr'
import {
  type PwCodeApiError,
  type PwCodeClient,
  type PwCodeQuery,
  QUERY_KEY_PREFIX,
  type Schemas,
} from './apiClient'
import { isAntigravityModel } from './models'
import { createQuery } from './query'

type ClaudeAccount = Schemas['AgentClaudeAccount']
type ClaudeModels = Schemas['AgentClaudeModel'][] | null
export type ClaudeLoginEvent = Schemas['AgentClaudeLoginEvent']
export type ClaudeLogin = ClaudeLoginEvent['login']
export type ClaudeLoginInput = Schemas['AgentClaudeLoginInput']

const cache = { dedupingInterval: 60_000, revalidateOnFocus: false }

/** The routes of one CLI's accounts on a machine. */
const claudeRoutes = {
  hostModels: '/api/code/machines/{machine}/claude-code/models',
  sessionModels: '/api/code/machines/{machine}/sessions/{id}/models',
  hostAccounts: '/api/code/machines/{machine}/claude-code/accounts',
  sessionAccounts:
    '/api/code/machines/{machine}/sessions/{id}/claude-code/accounts',
  account: '/api/code/machines/{machine}/claude-code/accounts/{name}',
  rename: '/api/code/machines/{machine}/claude-code/accounts/{name}/rename',
  move: '/api/code/machines/{machine}/claude-code/accounts/{name}/move',
  logins: '/api/code/machines/{machine}/claude-code/logins',
  login: '/api/code/machines/{machine}/claude-code/logins/{loginId}',
  loginInput: '/api/code/machines/{machine}/claude-code/logins/{loginId}/input',
} as const

export type ClaudeRoutes = typeof claudeRoutes

export interface CliAccounts {
  routes: ClaudeRoutes
  /** The CLI's name, for an answer that came back empty. */
  product: string
  /** The model picker reads the machine's models in a session too, so a refresh there updates both. */
  pickerReadsHost?: boolean
}

function modelQuery(account: string | undefined, refresh: boolean) {
  return { ...(account ? { account } : {}), refresh }
}

function hostModelOptions(
  machine: string,
  account: string | undefined,
  refresh: boolean
) {
  return { params: { path: { machine }, query: modelQuery(account, refresh) } }
}

function sessionModelOptions(
  machine: string,
  id: string,
  account: string | undefined,
  refresh: boolean
) {
  return {
    params: { path: { machine, id }, query: modelQuery(account, refresh) },
  }
}

function accountQuery(namesOnly: boolean, refresh: boolean, account?: string) {
  return {
    namesOnly,
    ...(!namesOnly && { cached: true }),
    ...(refresh && { refresh }),
    ...(account && { account }),
  }
}

function hostAccountOptions(
  machine: string,
  namesOnly: boolean,
  refresh = false,
  account?: string
) {
  return {
    params: {
      path: { machine },
      query: accountQuery(namesOnly, refresh, account),
    },
  }
}

function sessionAccountOptions(
  machine: string,
  id: string,
  namesOnly: boolean,
  refresh = false,
  account?: string
) {
  return {
    params: {
      path: { machine, id },
      query: accountQuery(namesOnly, refresh, account),
    },
  }
}

/** Whether a name listed could be the profile `account` opens on a machine
 *  whose disk ignores case. Only the machine knows if it does. */
function differsInCase(listed: string, account: string): boolean {
  return (
    listed !== account &&
    listed !== 'default' &&
    listed.toLowerCase() === account.toLowerCase()
  )
}

/** An account's usage with the sessions its names read gave, as that read is repeated more often. */
function withNamedSessions<Account extends ClaudeAccount>(
  named: Account,
  usage: Account | undefined
): Account {
  if (!usage) {
    return named
  }
  const { sessions: _sessions, displayName: _displayName, ...rest } = usage
  return {
    ...rest,
    ...(named.sessions && { sessions: named.sessions }),
    ...(named.displayName !== undefined && { displayName: named.displayName }),
  } as Account
}

export function claudeLoginFinished(status: ClaudeLogin['status']): boolean {
  return status !== 'running' && status !== 'checking'
}

/** Aborts after `ms`, or with `signal`. Built by hand where AbortSignal has no
 *  `timeout` or `any`, as React Native's before 0.87 had neither. */
function deadline(ms: number, signal?: AbortSignal): AbortSignal {
  if (
    typeof AbortSignal.timeout === 'function' &&
    (!signal || typeof AbortSignal.any === 'function')
  ) {
    const timeout = AbortSignal.timeout(ms)
    return signal ? AbortSignal.any([signal, timeout]) : timeout
  }
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), ms)
  const abort = () => {
    clearTimeout(timer)
    controller.abort(signal?.reason)
  }
  if (signal?.aborted) {
    abort()
  } else {
    signal?.addEventListener('abort', abort, { once: true })
  }
  return controller.signal
}

/** Why a request failed; an empty answer gives the client no error to report. */
function failure(error: unknown, response: Response): unknown {
  return (
    error || (response.ok ? undefined : new Error(`HTTP ${response.status}`))
  )
}

/** Reads the cheap name lists again, for the sessions each account has now. */
async function readNamesAgain(
  mutate: ScopedMutator,
  routes: ClaudeRoutes,
  machine: string,
  sessionId: string | undefined
): Promise<void> {
  await Promise.all([
    mutate([
      QUERY_KEY_PREFIX,
      routes.hostAccounts,
      hostAccountOptions(machine, true),
    ]),
    sessionId &&
      mutate([
        QUERY_KEY_PREFIX,
        routes.sessionAccounts,
        sessionAccountOptions(machine, sessionId, true),
      ]),
  ])
}

/** The body that puts a session on `model`, as `account` of the CLI that runs it. */
export function accountSettings(model: string, account: string | undefined) {
  if (account === undefined) {
    return { model }
  }
  return isAntigravityModel(model)
    ? { model, antigravityAccount: account }
    : { model, claudeAccount: account }
}

export function claudeApi(client: PwCodeClient) {
  return cliAccountsApi<ClaudeAccount>(client, {
    routes: claudeRoutes,
    product: 'Claude Code',
  })
}

/** The calls for the accounts one CLI keeps on a machine. They go by Claude
 *  Code's names whichever CLI they are for, so a panel takes either's. */
export function cliAccountsApi<Account extends ClaudeAccount>(
  client: PwCodeClient,
  { routes, product, pickerReadsHost = false }: CliAccounts
) {
  type Accounts = Account[] | null
  const {
    hostModels: hostModelsPath,
    sessionModels: sessionModelsPath,
    hostAccounts: hostAccountsPath,
    sessionAccounts: sessionAccountsPath,
    logins: loginsPath,
    login: loginPath,
  } = routes
  const useQuery = createQuery(client)

  /** Reads an account's models again, past the answers kept, which it
   *  replaces. `ask` has the CLI list them anew, rather than the machine
   *  answer with the list it keeps. */
  function useRefreshClaudeModels(
    machine: string,
    sessionId: string | undefined
  ): (account: string | undefined, ask?: boolean) => Promise<ClaudeModels> {
    const { mutate } = useSWRConfig()
    return async (account, ask = true) => {
      const { data, error } = sessionId
        ? await client.GET(
            sessionModelsPath,
            sessionModelOptions(machine, sessionId, account, ask)
          )
        : await client.GET(
            hostModelsPath,
            hostModelOptions(machine, account, ask)
          )
      if (error) {
        throw error
      }
      // The picker reads the refresh: true key once its Refresh was chosen.
      for (const refresh of [false, true]) {
        if (sessionId) {
          await mutate(
            [
              QUERY_KEY_PREFIX,
              sessionModelsPath,
              sessionModelOptions(machine, sessionId, account, refresh),
            ],
            data,
            { revalidate: false }
          )
        }
        // Without an account, the machine's list is its preferred account's, not the session's.
        if (!sessionId || (pickerReadsHost && account)) {
          await mutate(
            [
              QUERY_KEY_PREFIX,
              hostModelsPath,
              hostModelOptions(machine, account, refresh),
            ],
            data,
            { revalidate: false }
          )
        }
      }
      return data ?? null
    }
  }

  function useClaudeModels(
    machine: string,
    sessionId: string | undefined,
    account: string | undefined,
    enabled: boolean,
    refresh = false
  ): PwCodeQuery<ClaudeModels> {
    const host = useQuery(
      hostModelsPath,
      enabled && machine && !sessionId
        ? hostModelOptions(machine, account, refresh)
        : null,
      cache
    )
    const session = useQuery(
      sessionModelsPath,
      enabled && machine && sessionId
        ? sessionModelOptions(machine, sessionId, account, refresh)
        : null,
      cache
    )
    return sessionId ? session : host
  }

  function useClaudeAccountNames(
    machine: string,
    enabled: boolean
  ): PwCodeQuery<Accounts> {
    return useClaudeAccountNamesFor(machine, undefined, enabled)
  }

  function useClaudeAccountNamesFor(
    machine: string,
    sessionId: string | undefined,
    enabled: boolean,
    account?: string
  ): PwCodeQuery<Accounts> {
    const host = useQuery(
      hostAccountsPath,
      enabled && machine && !sessionId
        ? hostAccountOptions(machine, true, false, account)
        : null,
      cache
    )
    const session = useQuery(
      sessionAccountsPath,
      enabled && machine && sessionId
        ? sessionAccountOptions(machine, sessionId, true, false, account)
        : null,
      cache
    )
    return (sessionId ? session : host) as PwCodeQuery<Accounts>
  }

  function useClaudeAccountLabel(
    machine: string,
    sessionId: string | undefined,
    account: string | null | undefined,
    enabled: boolean
  ): string | null | undefined {
    const named = enabled && account && account !== 'default' ? account : ''
    const names = useClaudeAccountNamesFor(machine, sessionId, !!named)
    const listed = names.data?.find(a => a.name === named)
    const inDoubt =
      !listed && !!names.data?.some(a => differsInCase(a.name, named))
    const opened = useClaudeAccountNamesFor(
      machine,
      sessionId,
      inDoubt,
      named || undefined
    )
    // A machine that predates the lookup answers with every account.
    const only = opened.data?.length === 1 ? opened.data[0]?.name : undefined
    const profile =
      listed ??
      (inDoubt && only && differsInCase(only, named)
        ? names.data?.find(a => a.name === only)
        : undefined)
    return profile?.displayName ?? account
  }

  /** With `fresh`, the names, which say what sessions each account runs, are read again on mount. */
  function useClaudeAccounts(
    machine: string,
    sessionId: string | undefined,
    enabled: boolean,
    fresh?: boolean,
    watchUsage = false
  ): {
    accounts: Account[]
    loadedUsage: boolean
    loading: boolean
    error: PwCodeApiError | undefined
    refreshing: boolean
    refresh: () => Promise<void>
  } {
    const { mutate } = useSWRConfig()
    const [refreshing, setRefreshing] = useState(false)
    const names = useClaudeAccountNamesFor(machine, sessionId, enabled)
    const reloadNames = names.mutate
    const cachedNames = useRef(false)
    cachedNames.current = names.data !== undefined
    // A mount re-reads a cached key only once the dedupe interval has passed since the last read.
    useEffect(() => {
      if (fresh && cachedNames.current) {
        void reloadNames()
      }
    }, [fresh, reloadNames])
    const usageCache = watchUsage
      ? { ...cache, refreshInterval: 60_000 }
      : cache
    const hostUsage = useQuery(
      hostAccountsPath,
      enabled && machine && !sessionId
        ? hostAccountOptions(machine, false)
        : null,
      usageCache
    )
    const sessionUsage = useQuery(
      sessionAccountsPath,
      enabled && machine && sessionId
        ? sessionAccountOptions(machine, sessionId, false)
        : null,
      usageCache
    )
    const usage = (
      sessionId ? sessionUsage : hostUsage
    ) as PwCodeQuery<Accounts>
    const pending = !usage.error && !!usage.data?.some(a => a.refreshing)
    const poll = pending && !refreshing && !usage.isValidating
    const reloadUsage = usage.mutate
    // Revalidate past SWR's minute of deduplication without forcing another daemon refresh.
    useEffect(() => {
      if (!poll) {
        return
      }
      const timer = setTimeout(() => void reloadUsage(), 200)
      return () => clearTimeout(timer)
    }, [poll, reloadUsage])
    const metadata = new Map(usage.data?.map(a => [a.name, a]))
    const refreshUsage = async () => {
      const { data, error } = sessionId
        ? await client.GET(
            sessionAccountsPath,
            sessionAccountOptions(machine, sessionId, false, true)
          )
        : await client.GET(
            hostAccountsPath,
            hostAccountOptions(machine, false, true)
          )
      if (error) {
        throw error
      }
      return data
    }
    const refresh = async () => {
      setRefreshing(true)
      try {
        await Promise.all([
          names.mutate(),
          mutate(
            [
              QUERY_KEY_PREFIX,
              sessionId ? sessionAccountsPath : hostAccountsPath,
              sessionId
                ? sessionAccountOptions(machine, sessionId, false)
                : hostAccountOptions(machine, false),
            ],
            refreshUsage,
            { revalidate: false }
          ),
        ])
      } finally {
        setRefreshing(false)
      }
    }
    return {
      accounts: (names.data ?? []).map(a =>
        withNamedSessions(a, metadata.get(a.name))
      ),
      loadedUsage: !!usage.data,
      loading: names.isLoading,
      error: names.error ?? usage.error,
      refreshing:
        refreshing || names.isValidating || usage.isValidating || pending,
      refresh,
    }
  }

  function useRenameClaudeAccount(
    machine: string,
    _sessionId: string | undefined
  ): (name: string, displayName: string) => Promise<void> {
    const { mutate } = useSWRConfig()
    return async (name, displayName) => {
      const { error, response } = await client.POST(routes.rename, {
        params: { path: { machine, name } },
        body: { displayName },
        signal: deadline(60_000),
      })
      const failed = failure(error, response)
      if (failed) {
        throw failed
      }
      const matches = (key: unknown) => {
        if (!Array.isArray(key)) {
          return false
        }
        const [prefix, route, options] = key
        return (
          prefix === QUERY_KEY_PREFIX &&
          (route === hostAccountsPath || route === sessionAccountsPath) &&
          options?.params?.path?.machine === machine
        )
      }
      await mutate<Accounts>(
        matches,
        accounts =>
          accounts?.map(account => {
            if (account.name !== name) {
              return account
            }
            if (displayName !== name) {
              return { ...account, displayName }
            }
            const { displayName: _label, ...rest } = account
            return rest as Account
          }) ?? accounts,
        { revalidate: false }
      )
      void mutate(matches)
    }
  }

  /** Drops the account from cached lists; only the cheap name lists reload. */
  function useRemoveClaudeAccount(
    machine: string,
    sessionId: string | undefined
  ): (name: string) => Promise<void> {
    const { mutate } = useSWRConfig()
    return async (name: string) => {
      const { error } = await client.DELETE(routes.account, {
        params: { path: { machine, name } },
        signal: deadline(60_000),
      })
      if (error) {
        throw error
      }
      const drop = (accounts: Account[] | undefined) =>
        accounts?.filter(a => a.name !== name)
      await Promise.all(
        [true, false].flatMap(namesOnly => [
          mutate(
            [
              QUERY_KEY_PREFIX,
              hostAccountsPath,
              hostAccountOptions(machine, namesOnly),
            ],
            drop,
            { revalidate: namesOnly }
          ),
          ...(sessionId
            ? [
                mutate(
                  [
                    QUERY_KEY_PREFIX,
                    sessionAccountsPath,
                    sessionAccountOptions(machine, sessionId, namesOnly),
                  ],
                  drop,
                  { revalidate: namesOnly }
                ),
              ]
            : []),
        ])
      )
    }
  }

  /** Moves the live sessions on one account but this one to another,
   *  answering with those moved; the account lists read again. */
  function useMoveClaudeAccountSessions(
    machine: string,
    sessionId: string | undefined
  ): (from: string, to: string) => Promise<string[]> {
    const { mutate } = useSWRConfig()
    return async (from: string, to: string) => {
      const { data, error } = await client.POST(routes.move, {
        params: { path: { machine, name: from } },
        body: { to, ...(sessionId ? { except: sessionId } : {}) },
        signal: deadline(60_000),
      })
      if (error) {
        throw error
      }
      await readNamesAgain(mutate, routes, machine, sessionId)
      return data?.moved ?? []
    }
  }

  /** Switches the live sessions on an account but this one to a model that
   *  bills no allocation, such as one of the reader's own connection, or one
   *  another CLI runs as the account given. Like the
   *  move between accounts, it answers with those switched and fails only when
   *  none did. */
  function useMoveClaudeSessionsToModel(
    machine: string,
    sessionId: string | undefined
  ): (from: string, model: string, account?: string) => Promise<string[]> {
    const { mutate } = useSWRConfig()
    return async (from: string, model: string, account?: string) => {
      const signal = deadline(60_000)
      // The list shown can be old: a session that has left the account since stays where it went.
      // A machine that lets no session start from here still lists the accounts to one it runs.
      const { data, error, response } = sessionId
        ? await client.GET(sessionAccountsPath, {
            ...sessionAccountOptions(machine, sessionId, true),
            signal,
          })
        : await client.GET(hostAccountsPath, {
            ...hostAccountOptions(machine, true),
            signal,
          })
      const unread = failure(error, response)
      if (unread) {
        throw unread
      }
      const others = (data?.find(a => a.name === from)?.sessions ?? []).filter(
        id => id !== sessionId
      )
      const switches = await Promise.allSettled(
        others.map(async id => {
          const answer = await client.PATCH(
            '/api/code/machines/{machine}/sessions/{id}/settings',
            {
              params: { path: { machine, id } },
              body: { ...accountSettings(model, account), allocation: '' },
              signal,
            }
          )
          const refused = failure(answer.error, answer.response)
          if (refused) {
            throw refused
          }
          return id
        })
      )
      const moved = switches.flatMap(s =>
        s.status === 'fulfilled' ? [s.value] : []
      )
      const failed = switches.find(s => s.status === 'rejected')
      if (moved.length === 0 && failed) {
        throw failed.reason
      }
      await readNamesAgain(mutate, routes, machine, sessionId)
      return moved
    }
  }

  async function startClaudeLogin(
    machine: string,
    account: string,
    sessionId: string | undefined,
    columns: number,
    rows: number
  ): Promise<ClaudeLoginEvent> {
    const { data, error } = await client.POST(loginsPath, {
      params: { path: { machine } },
      body: { account, columns, rows, ...(sessionId ? { sessionId } : {}) },
      signal: deadline(30_000),
    })
    if (error) {
      throw error
    }
    if (!data) {
      throw new Error(`Missing ${product} sign-in response`)
    }
    return data
  }

  // Sign-in output stays with its caller rather than the shared query cache.
  async function readClaudeLogin(
    machine: string,
    loginId: string,
    after: number,
    status: ClaudeLogin['status'],
    signal: AbortSignal,
    wait = true
  ): Promise<ClaudeLoginEvent> {
    const { data, error } = await client.GET(loginPath, {
      params: { path: { machine, loginId }, query: { after, status, wait } },
      signal: deadline(30_000, signal),
    })
    if (error) {
      throw error
    }
    if (!data) {
      throw new Error(`Missing ${product} sign-in output`)
    }
    return data
  }

  async function writeClaudeLogin(
    machine: string,
    loginId: string,
    input: ClaudeLoginInput
  ): Promise<void> {
    const { error } = await client.POST(routes.loginInput, {
      params: { path: { machine, loginId } },
      body: input,
      signal: deadline(30_000),
    })
    if (error) {
      throw error
    }
  }

  async function cancelClaudeLogin(
    machine: string,
    loginId: string
  ): Promise<void> {
    const { error } = await client.DELETE(loginPath, {
      params: { path: { machine, loginId } },
      signal: deadline(30_000),
    })
    if (error) {
      throw error
    }
  }

  async function followClaudeLogin(
    machine: string,
    login: ClaudeLogin,
    after: number,
    signal: AbortSignal,
    receive: (event: ClaudeLoginEvent) => void
  ): Promise<void> {
    let status = login.status
    let cursor = after
    let wait = false
    while (!signal.aborted && !claudeLoginFinished(status)) {
      const event = await readClaudeLogin(
        machine,
        login.id,
        cursor,
        status,
        signal,
        wait
      )
      if (signal.aborted) {
        return
      }
      receive(event)
      cursor = event.next
      status = event.login.status
      wait = true
    }
  }

  return {
    useClaudeModels,
    useRefreshClaudeModels,
    useClaudeAccountNames,
    useClaudeAccountLabel,
    useClaudeAccounts,
    useRenameClaudeAccount,
    useRemoveClaudeAccount,
    useMoveClaudeAccountSessions,
    useMoveClaudeSessionsToModel,
    startClaudeLogin,
    writeClaudeLogin,
    cancelClaudeLogin,
    followClaudeLogin,
  }
}
