import { useRef, useState } from 'react'
import type { PwCodeApiError, Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import type { PwCodeTranslator } from './messages'

/** A Claude Code subscription model, which bills no allocation. */
export const isClaudeModel = (model: string | null | undefined): boolean =>
  !!model?.startsWith('claude-code/')

/** Claude Code's own default. The Claude list leaves it out, but a session
 *  can still start on it, and runs on the model Claude Code recommends. */
export const claudeCodeDefault = 'claude-code/default'

/** A model the machine's Antigravity CLI runs on its Google AI plan, which bills no allocation. */
export const isAntigravityModel = (model: string | null | undefined): boolean =>
  !!model?.startsWith('acp/antigravity/')

/** What a bare model name, such as `sonnet` or `gemini-4-neon`, goes after in a
 *  session on `model`; undefined where a name has to be a full id. */
export function shorthandPrefix(
  model: string | null | undefined
): string | undefined {
  if (isClaudeModel(model)) {
    return 'claude-code/'
  }
  return isAntigravityModel(model) ? 'acp/antigravity/' : undefined
}

/** Claude Code runs only where it is installed and its owner allows it. */
export function runsClaude(
  machine:
    | {
        claudeInstalled?: boolean | undefined
        claudeCodeAllowed?: boolean | undefined
      }
    | undefined
): boolean {
  return machine?.claudeInstalled === true && machine.claudeCodeAllowed === true
}

/** Antigravity runs only where its organization allows it and the machine's
 *  pw can run it; whether its CLI is signed in shows in the models it lists. */
export function runsAntigravity(
  machine: { antigravityAllowed?: boolean | undefined } | undefined
): boolean {
  return machine?.antigravityAllowed === true
}

/** What a machine allows of its Antigravity accounts, for the panel that lists them. */
export function antigravityOnMachine(
  machine:
    | {
        antigravityAllowed?: boolean | undefined
        antigravityInstalled?: boolean | undefined
        antigravityAccounts?: boolean | undefined
        antigravityLogin?: boolean | undefined
        remoteStart?: boolean | undefined
      }
    | undefined
): {
  /** Its CLI is installed, its owner and organization allow it, and the machine's pw lists its accounts. */
  available: boolean
  login: boolean
  accountRemove: boolean
  accountRename: boolean
} {
  const available =
    runsAntigravity(machine) &&
    machine?.antigravityInstalled === true &&
    machine.antigravityAccounts === true
  const managed = available && machine?.remoteStart === true
  return {
    available,
    login: available && machine?.antigravityLogin === true,
    accountRemove: managed,
    accountRename: managed,
  }
}

/** Whether `model` is one the session could start on. A list still loading,
 *  or one that failed to load, is passed as undefined and keeps it. */
export function canRunModel(
  model: string | undefined,
  claudeReady: boolean,
  antigravityReady: boolean,
  platformModels: readonly { id: string }[] | undefined,
  claudeModels: readonly { id: string }[] | undefined,
  antigravityModels?: readonly { id: string }[] | undefined
): boolean {
  if (isClaudeModel(model) && !claudeReady) {
    return false
  }
  if (isAntigravityModel(model) && !antigravityReady) {
    return false
  }
  const offered = isClaudeModel(model)
    ? claudeModels
    : isAntigravityModel(model)
      ? antigravityModels
      : platformModels
  return (
    !offered || model === claudeCodeDefault || offered.some(m => m.id === model)
  )
}

/** The Antigravity models a model picker offers on a machine, and how their list stands. */
export interface PwCodeAntigravityCatalog {
  models: Schemas['AgentAntigravityModel'][]
  error: PwCodeApiError | undefined
  isLoading: boolean
  request: () => void
  refresh: () => void
}

/** The machine's Antigravity models for a model picker, read once the picker
 *  opens or a session could start on one, and none where Antigravity cannot
 *  run. While a refresh reads them again, the machine's last list stays, so
 *  the group doesn't vanish meanwhile. */
export function useAntigravityCatalog(
  api: Pick<PwCodeApi, 'useAntigravityModels'>,
  {
    machine,
    antigravityReady,
    canStart,
    model,
    account,
    open,
  }: {
    machine: string
    antigravityReady: boolean
    canStart: boolean
    model: string | null | undefined
    /** The Antigravity account whose plan's models to list. */
    account?: string | undefined
    open: boolean
  }
): PwCodeAntigravityCatalog {
  const [requested, setRequested] = useState(false)
  const [forceRefresh, setForceRefresh] = useState(false)
  const list = api.useAntigravityModels(
    machine,
    antigravityReady &&
      canStart &&
      (requested || open || isAntigravityModel(model)),
    forceRefresh,
    account
  )
  const kept = useRef<{
    machine: string
    account: string | undefined
    models: Schemas['AgentAntigravityModel'][]
  }>(undefined)
  if (list.data) {
    kept.current = { machine, account, models: list.data }
  }
  // A platform that predates the route answers not_found, which means no Antigravity models rather than a failure.
  const error = list.error?.code === 'not_found' ? undefined : list.error
  return {
    models:
      list.data ??
      (antigravityReady &&
      kept.current?.machine === machine &&
      kept.current.account === account
        ? kept.current.models
        : []),
    error,
    isLoading: list.isLoading,
    request: () => setRequested(true),
    refresh: () => {
      if (forceRefresh) {
        void list.mutate()
      } else {
        setForceRefresh(true)
      }
    },
  }
}

/** A model's name, or its id without the provider when it has none. */
export function modelLabel(id: string, name?: string, fallback = ''): string {
  return name || id.slice(id.indexOf('/') + 1) || fallback
}

/** The name of Claude Code's default, which no list of models gives it. */
export const unlistedModelName = (
  id: string,
  t: PwCodeTranslator<'agents'>
): string | undefined =>
  id === claudeCodeDefault ? t('claude.defaultModel') : undefined

/** The Claude models a model picker offers on a machine, and how their list stands. */
export interface PwCodeModelCatalog {
  models: Schemas['AgentClaudeModel'][]
  error: PwCodeApiError | undefined
  isLoading: boolean
  /** Asks for the list once the picker is opened, and keeps it after. */
  request: () => void
  /** Asks the machine for its list again rather than the copy it keeps. */
  refresh: () => void
}

/** The machine's Claude models for a model picker. A session's own list is
 *  read only once the picker opens, since reading it adopts the session, which
 *  viewing it must not do; until then a Claude model chosen where a session
 *  could start reads the machine's. */
export function useModelCatalog(
  api: Pick<PwCodeApi, 'useClaudeModels'>,
  {
    machine,
    sessionId,
    claudeReady,
    canStart,
    model,
    account,
    open,
  }: {
    machine: string
    sessionId?: string | undefined
    claudeReady: boolean
    canStart: boolean
    model: string | null | undefined
    account: string | undefined
    /** The picker is showing. */
    open: boolean
  }
): PwCodeModelCatalog {
  const [requested, setRequested] = useState(false)
  const [forceRefresh, setForceRefresh] = useState(false)
  const hostCatalog = api.useClaudeModels(
    machine,
    undefined,
    account,
    claudeReady && canStart && isClaudeModel(model)
  )
  const local = api.useClaudeModels(
    machine,
    sessionId,
    account,
    claudeReady && (requested || open),
    forceRefresh
  )
  return {
    models: local.data ?? hostCatalog.data ?? [],
    error: local.error,
    isLoading: local.isLoading,
    request: () => setRequested(true),
    refresh: () => {
      if (forceRefresh) {
        void local.mutate()
      } else {
        setForceRefresh(true)
      }
    },
  }
}
