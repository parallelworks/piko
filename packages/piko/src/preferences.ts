import {
  type EffortLevel,
  isEffortLevel,
  type PermissionMode,
} from '@parallelworks/ui/ai/headless'
import { type Dispatch, type SetStateAction, useCallback } from 'react'
import type { SessionGroup } from './sessionGroups'
import type { PwCodeLastModel } from './startSession'

/** A choice kept in the reader's account, which every client reads and
 *  writes under `key`; `fallback` stands until one is saved. */
export interface PwCodePreference<T> {
  key: string
  fallback: T
}

/** A preference as `useState` returns it: its value, and its setter. */
export type PwCodePreferenceState<T> = readonly [T, Dispatch<SetStateAction<T>>]

/** The key a preference is saved under in the account, which refuses a dot. */
export function preferenceKey(key: string): string {
  return key.replaceAll('.', ':')
}

export const startModePreference: PwCodePreference<PermissionMode> = {
  key: 'agents:startMode',
  fallback: 'auto',
}

/** Empty starts a session at the machine's own pw code setting. */
export const startEffortPreference: PwCodePreference<string> = {
  key: 'agents:startEffort',
  fallback: '',
}

/** The id of the machine new sessions were last started on. */
export const startMachinePreference: PwCodePreference<string> = {
  key: 'agents:startMachine',
  fallback: '',
}

/** The folders a session starts in: the one it works in, and those added. */
export interface PwCodeStartFolders {
  directory: string
  addDirs: string[]
}

/** The folders a session last started in on a machine. */
export interface PwCodeMachineFolders extends PwCodeStartFolders {
  machine: string
}

const NO_FOLDERS: PwCodeMachineFolders[] = []

/** The folders last started in on each machine, the machine started on last
 *  first. Kept per user, as `sessionGroupsPreference` is: every user's
 *  workspace has the same machine id, so another's folders would show there. */
export function startFoldersPreference(
  userId: string
): PwCodePreference<PwCodeMachineFolders[]> {
  return { key: `agents:startFolders:${userId}`, fallback: NO_FOLDERS }
}

/** The account caps the size of all its preferences together, and clusters
 *  and sandboxes come and go under new ids. */
const MACHINES_REMEMBERED = 20

/** Each machine's account, by machine id. */
export const startAccountPreference: PwCodePreference<Record<string, string>> =
  {
    key: 'agents:startAccount',
    fallback: {},
  }

/** Each machine's Antigravity account, by machine id. */
export const startAntigravityAccountPreference: PwCodePreference<
  Record<string, string>
> = {
  key: 'agents:startAntigravityAccount',
  fallback: {},
}

export const lastModelPreference: PwCodePreference<PwCodeLastModel> = {
  key: 'agents:lastModel',
  fallback: {},
}

/** The model an AI chat last picked, which cannot be a Claude model. */
export const chatModelPreference: PwCodePreference<string | null> = {
  key: 'aiChat:model',
  fallback: null,
}

/** The keys of the session list's folded sections, which `useSessionList`
 *  takes as `folded`. */
export const foldedGroupsPreference: PwCodePreference<string[]> = {
  key: 'aiChatSidebarCollapsedGroups',
  fallback: [],
}

/** Whether a folder tree shows hidden folders, a choice the platform's file
 *  browser shares. */
export const showHiddenPreference: PwCodePreference<boolean> = {
  key: 'computeExplorer:showHidden',
  fallback: false,
}

/** The reader hid the start page's guide to using their own computer. */
export const setupGuideHiddenPreference: PwCodePreference<boolean> = {
  key: 'agents:setupGuideHidden',
  fallback: false,
}

/** When the session list names the machine each session runs on: auto does
 *  while the listed sessions run on more than one. */
export type ResourceNameDisplay = 'auto' | 'always' | 'never'

export const listResourceNamePreference: PwCodePreference<ResourceNameDisplay> =
  {
    key: 'agents:listResourceName',
    fallback: 'auto',
  }

/** The session list draws the icon of the machine each session runs on. */
export const listResourceIconPreference: PwCodePreference<boolean> = {
  key: 'agents:listResourceIcon',
  fallback: false,
}

/** The session list shows the pull requests each session opened. */
export const listPullRequestsPreference: PwCodePreference<boolean> = {
  key: 'agents:listPullRequests',
  fallback: true,
}

/** The reader closed the introduction that says pw code is now piko. */
export const pikoIntroSeenPreference: PwCodePreference<boolean> = {
  key: 'agents:pikoIntroSeen',
  fallback: false,
}

const NO_GROUPS: SessionGroup[] = []

/** The reader's session groups, kept per user: a copy kept on a shared
 *  device would otherwise go to whoever signs in next, or to a user being
 *  impersonated. */
export function sessionGroupsPreference(
  userId: string
): PwCodePreference<SessionGroup[]> {
  return { key: `agentsSessionGroups:${userId}`, fallback: NO_GROUPS }
}

/** The mode new sessions start in. Bypass is never kept, as in pw code, so a
 *  later session never starts in it unasked. */
export function useStartModePreference([
  saved,
  save,
]: PwCodePreferenceState<PermissionMode>): {
  saved: PermissionMode
  remember: (mode: PermissionMode) => void
} {
  const remember = useCallback(
    (mode: PermissionMode) => {
      if (mode !== 'bypass-permissions') {
        save(mode)
      }
    },
    [save]
  )
  return { saved, remember }
}

/** The effort new sessions start at; empty, or a level no longer offered,
 *  starts them at the machine's own. */
export function useStartEffortPreference([
  saved,
  save,
]: PwCodePreferenceState<string>): {
  saved: EffortLevel | ''
  remember: (effort: string) => void
} {
  const remember = useCallback(
    (effort: string) => save(isEffortLevel(effort) ? effort : ''),
    [save]
  )
  return { saved: isEffortLevel(saved) ? saved : '', remember }
}

/** The machine picked last, which `useStartLocation` starts on while it can. */
export function useStartMachinePreference([
  saved,
  save,
]: PwCodePreferenceState<string>): {
  saved: string | undefined
  remember: (id: string) => void
} {
  const remember = useCallback((id: string) => save(id), [save])
  return {
    saved: typeof saved === 'string' && saved ? saved : undefined,
    remember,
  }
}

/** The folders a session last started in on a machine, which
 *  `useStartLocation` opens the next start there on, and `useStartSession`
 *  remembers once one starts. */
export function useStartFoldersPreference([
  folders,
  save,
]: PwCodePreferenceState<PwCodeMachineFolders[]>): {
  saved: (machine: string) => PwCodeStartFolders | undefined
  remember: (machine: string, started: PwCodeStartFolders) => void
} {
  const saved = useCallback(
    (machine: string) => folders.find(last => last.machine === machine),
    [folders]
  )
  const remember = useCallback(
    (machine: string, { directory, addDirs }: PwCodeStartFolders) =>
      save(previous =>
        [
          { machine, directory, addDirs },
          ...previous.filter(last => last.machine !== machine),
        ].slice(0, MACHINES_REMEMBERED)
      ),
    [save]
  )
  return { saved, remember }
}

/** The Claude Code account new sessions on `machine` start on, or the
 *  Antigravity one, by the preference given. Kept per machine, whose accounts are its own, so a pick here never changes the one
 *  pw code starts on there. */
export function useStartAccountPreference(
  [accounts, save]: PwCodePreferenceState<Record<string, string>>,
  machine: string | undefined
): { saved: string | undefined; remember: (account: string) => void } {
  const remember = useCallback(
    (account: string) => {
      if (machine) {
        save(previous => ({ ...previous, [machine]: account }))
      }
    },
    [machine, save]
  )
  const saved = machine ? accounts[machine] : undefined
  return { saved: typeof saved === 'string' ? saved : undefined, remember }
}

const noAccounts: PwCodePreferenceState<Record<string, string>> = [{}, () => {}]

/** What an open session's settings report, so new sessions start where the
 *  reader last set one: the mode and effort as they are picked, and the
 *  account once the machine takes it, kept for that machine. Each follows
 *  its start preference's own rule. */
export function useStartDefaultsFromSession(
  preferences: {
    mode: PwCodePreferenceState<PermissionMode>
    effort: PwCodePreferenceState<string>
    account: PwCodePreferenceState<Record<string, string>>
    /** A host that keeps no Antigravity account leaves it out. */
    antigravityAccount?:
      | PwCodePreferenceState<Record<string, string>>
      | undefined
  },
  machine: string
): {
  onModePicked: (mode: PermissionMode) => void
  onEffortPicked: (effort: string) => void
  onAccountSaved: (account: string) => void
  onAntigravityAccountSaved: (account: string) => void
} {
  const { remember: onModePicked } = useStartModePreference(preferences.mode)
  const { remember: onEffortPicked } = useStartEffortPreference(
    preferences.effort
  )
  const { remember: onAccountSaved } = useStartAccountPreference(
    preferences.account,
    machine
  )
  const { remember: onAntigravityAccountSaved } = useStartAccountPreference(
    preferences.antigravityAccount ?? noAccounts,
    machine
  )
  return {
    onModePicked,
    onEffortPicked,
    onAccountSaved,
    onAntigravityAccountSaved,
  }
}

/** The model last picked for a session, and the allocation it billed. Kept
 *  apart from the chat's model, which cannot be a Claude one; a Claude pick
 *  bills no allocation, so the platform one waits for the next pick. */
export function useLastModelPreference([
  last,
  setLast,
]: PwCodePreferenceState<PwCodeLastModel>): {
  last: PwCodeLastModel
  remember: (model: string, allocation: string | null | undefined) => void
} {
  const remember = (model: string, allocation: string | null | undefined) =>
    setLast(previous => ({
      model,
      allocation: allocation || previous.allocation,
    }))
  return { last, remember }
}
