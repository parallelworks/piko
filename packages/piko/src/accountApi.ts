// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import {
  type Dispatch,
  type SetStateAction,
  useCallback,
  useEffect,
  useRef,
  useSyncExternalStore,
} from 'react'
import { DateTime } from 'luxon'
import useSWR, { type KeyedMutator, useSWRConfig } from 'swr'
import {
  type PwCodeApiError,
  type PwCodeClient,
  type PwCodeQuery,
  QUERY_KEY_PREFIX,
  type Schemas,
} from './apiClient'
import { preferenceKey } from './preferences'
import { createQuery } from './query'

type Preferences = Schemas['UserPreferencesBody']
type Update = (previous: unknown) => unknown

/** The legacy preview flag; not an availability check on current platforms. */
export const PW_CODE_PREVIEW = 'agents'

/** Checks the pre-GA preview only, not whether pw code is available today. */
export function pwCodeEnabled(
  previews: readonly Pick<Schemas['Preview'], 'preview'>[] | null | undefined
): boolean {
  return previews?.some(p => p.preview === PW_CODE_PREVIEW) ?? false
}

/** The platform's models, as the gateway offers them to the reader. */
export interface PwCodePlatformModels {
  /** Empty until they load. */
  models: Schemas['ModelEntry'][]
  /** The connections that cannot serve their models, such as one whose key
   *  is rejected. */
  providerIssues: Schemas['ProviderIssue'][]
  /** The list has answered, or failed to. */
  loaded: boolean
  isLoading: boolean
  error: PwCodeApiError | undefined
  /** Asks for the list again. */
  refresh: () => void
}

export interface PwCodeAccountOptions {
  /** Called when a preference failed to save; it shows its saved value again. */
  onPreferenceError?: ((error: unknown) => void) | undefined
}

// Writes made close together go as one request.
const WRITE_DELAY_MS = 500
const READ_RETRY_MS = 5000

// Read with empty options, as `@parallelworks/client/swr` hosts read them, so
// both share one cache entry.
const PREFERENCES_INIT = {}

const USAGE_POLL_MS = 60_000

const connectionUsagePath =
  '/api/organizations/{organization}/users/{user}/ai-providers/{name}/usage'
const sharedUsagePath =
  '/api/organizations/{organization}/ai-providers/{name}/usage'

/** How long until a connection's usage is read again. A provider that reports it only
 *  on responses says when it last did: the platform repeats that for five
 *  minutes, then spends one of its requests, for one token, to ask again, so one
 *  nothing is using is asked only every fifteen. */
function usagePollMs(usage: Schemas['AIProviderUsage'] | undefined): number {
  const observedAt = usage?.observedAt
  return observedAt &&
    DateTime.fromISO(observedAt).diffNow('minutes').minutes < -4
    ? 15 * USAGE_POLL_MS
    : USAGE_POLL_MS
}

export function accountApi(
  client: PwCodeClient,
  { onPreferenceError }: PwCodeAccountOptions = {}
) {
  const useQuery = createQuery(client)

  function usePlatformModels(): PwCodePlatformModels {
    const { data, error, isLoading, mutate } = useQuery(
      '/api/openai/v1/models',
      undefined
    )
    const refresh = useCallback(() => void mutate(), [mutate])
    return {
      models: data?.data ?? [],
      providerIssues: data?.provider_issues ?? [],
      loaded: data !== undefined || error !== undefined,
      isLoading,
      error,
      refresh,
    }
  }

  /** A connection's usage, read again while shown; a null `owner` is the
   *  organization, for one it shares. */
  function useAiConnectionUsage(
    owner: string | null,
    name: string,
    enabled: boolean,
    organization: string
  ): PwCodeQuery<Schemas['AIProviderUsage']> {
    const read = enabled && owner !== '' && !!name && !!organization
    const options = {
      dedupingInterval: 0,
      keepPreviousData: false,
      revalidateOnFocus: false,
      revalidateOnMount: true,
      refreshInterval: read ? usagePollMs : 0,
    }
    const own = useQuery(
      connectionUsagePath,
      read && owner
        ? { params: { path: { organization, user: owner, name } } }
        : null,
      options
    )
    const shared = useQuery(
      sharedUsagePath,
      read && owner === null
        ? { params: { path: { organization, name } } }
        : null,
      options
    )
    return owner === null ? shared : own
  }

  /** Reads the usage of every connection shown again, until each has answered
   *  or failed to. */
  function useRefreshAiConnectionUsage(): () => Promise<void> {
    const { mutate } = useSWRConfig()
    return useCallback(async () => {
      await mutate(
        key =>
          Array.isArray(key) &&
          key[0] === QUERY_KEY_PREFIX &&
          (key[1] === connectionUsagePath || key[1] === sharedUsagePath)
      )
    }, [mutate])
  }

  /** The reader's allocations, every kind, once `read`. */
  function useAllocations(
    read = true
  ): PwCodeQuery<Schemas['Allocation'][] | null> {
    return useQuery('/api/allocations', read ? undefined : null)
  }

  // Keyed by its path alone, as a host listing previews with plain SWR keys
  // them, so turning one on or off there updates this.
  const readPreviews = async () => {
    const { data, error } = await client.GET('/api/previews')
    if (error) {
      throw error
    }
    return data
  }

  /** Checks the pre-GA preview only; undefined until the previews load. */
  function usePwCodeEnabled(): boolean | undefined {
    const { data } = useSWR<Schemas['Preview'][] | null, PwCodeApiError>(
      '/api/previews',
      readPreviews
    )
    return data === undefined ? undefined : pwCodeEnabled(data)
  }

  // Values set and not yet saved, shown over the account's copy until they are.
  const unsaved = new Map<string, unknown>()
  // Function updates made before the account's copy loaded, in order, with
  // what they start from where the copy has no value. Computing them from the
  // fallback would save it over the reader's other choices in that value.
  const waiting = new Map<string, { fallback: unknown; updates: Update[] }>()
  const pending = new Map<string, unknown>()
  const listeners = new Set<() => void>()
  let revision = 0
  let flushTimer: ReturnType<typeof setTimeout> | undefined
  let retryTimer: ReturnType<typeof setTimeout> | undefined
  let writing = false
  let mutateCopy: KeyedMutator<Preferences> | undefined

  function changed() {
    revision += 1
    for (const listener of listeners) {
      listener()
    }
  }

  function subscribe(listener: () => void) {
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
      if (listeners.size === 0) {
        stopRetry()
      }
    }
  }

  // The value set and not yet saved, else the account's, else `fallback`.
  function current(
    key: string,
    copy: Preferences | undefined,
    fallback: unknown
  ) {
    if (unsaved.has(key)) {
      return unsaved.get(key)
    }
    const saved = copy?.preferences[key]
    return saved === undefined ? fallback : saved
  }

  // Each value of the batch the reader has not changed since is now the
  // account's, or never will be.
  function settled(batch: Record<string, unknown>) {
    for (const [key, value] of Object.entries(batch)) {
      if (!pending.has(key) && unsaved.get(key) === value) {
        unsaved.delete(key)
      }
    }
    changed()
  }

  async function flush() {
    flushTimer = undefined
    if (pending.size === 0 || writing) {
      return
    }
    const batch = Object.fromEntries(pending)
    pending.clear()
    writing = true
    try {
      const { data, error } = await client.PATCH('/api/user/preferences', {
        body: { preferences: batch },
      })
      if (error) {
        settled(batch)
        onPreferenceError?.(error)
        return
      }
      // The answer is the account's whole copy, so it loads one not read yet.
      await mutateCopy?.(data, { revalidate: false })
      settled(batch)
    } catch (thrown) {
      settled(batch)
      onPreferenceError?.(thrown)
    } finally {
      writing = false
      if (pending.size > 0 && !flushTimer) {
        flushTimer = setTimeout(flush, 0)
      }
    }
  }

  function save(key: string, value: unknown) {
    unsaved.set(key, value)
    pending.set(key, value)
    if (flushTimer) {
      clearTimeout(flushTimer)
    }
    flushTimer = setTimeout(flush, WRITE_DELAY_MS)
  }

  function applyWaiting(copy: Preferences) {
    stopRetry()
    if (waiting.size === 0) {
      return
    }
    for (const [key, { fallback, updates }] of waiting) {
      save(
        key,
        updates.reduce(
          (previous, update) => update(previous),
          current(key, copy, fallback)
        )
      )
    }
    waiting.clear()
    changed()
  }

  function retryRead(read: KeyedMutator<Preferences>) {
    if (retryTimer) {
      return
    }
    retryTimer = setTimeout(() => {
      retryTimer = undefined
      if (waiting.size > 0) {
        read().catch(() => {})
      }
    }, READ_RETRY_MS)
  }

  function stopRetry() {
    clearTimeout(retryTimer)
    retryTimer = undefined
  }

  function hold(key: string, update: Update, fallback: unknown) {
    const held = waiting.get(key) ?? { fallback, updates: [] }
    waiting.set(key, { ...held, updates: [...held.updates, update] })
  }

  // From the value set and not yet saved, else the account's, which an
  // update waits for while it has not loaded.
  function update(
    key: string,
    step: Update,
    fallback: unknown,
    copy: Preferences | undefined
  ) {
    if (!copy && !unsaved.has(key)) {
      hold(key, step, fallback)
      return
    }
    save(key, step(current(key, copy, fallback)))
  }

  function change(
    key: string,
    next: unknown,
    fallback: unknown,
    copy: Preferences | undefined,
    mutate: KeyedMutator<Preferences>
  ) {
    mutateCopy = mutate
    if (copy) {
      applyWaiting(copy)
    }
    if (typeof next === 'function') {
      update(key, next as Update, fallback, copy)
    } else {
      waiting.delete(key)
      save(key, next)
    }
    changed()
  }

  /** A choice kept in the reader's account, as `useState` returns it: the
   *  value saved under `key`, or `fallback` until one is, and a setter that
   *  shows the change at once and saves it shortly after. An update computed
   *  from the previous value waits for the account's copy, and is shown and
   *  saved once it loads; a read that failed is retried meanwhile. A key
   *  with a dot is saved with a colon in its place, which the account
   *  requires. */
  function usePreference<T>(
    key: string,
    fallback: T
  ): [T, Dispatch<SetStateAction<T>>] {
    const accountKey = preferenceKey(key)
    const { data, error, mutate } = useQuery(
      '/api/user/preferences',
      PREFERENCES_INIT
    )
    useSyncExternalStore(subscribe, () => revision)
    const copy = useRef(data)
    copy.current = data
    const start = useRef(fallback)
    start.current = fallback
    const holding = waiting.size > 0
    useEffect(() => {
      if (data) {
        applyWaiting(data)
      } else if (error && holding) {
        retryRead(mutate)
      }
    }, [data, error, holding, mutate])
    const set = useCallback<Dispatch<SetStateAction<T>>>(
      next => change(accountKey, next, start.current, copy.current, mutate),
      [accountKey, mutate]
    )
    return [current(accountKey, data, fallback) as T, set]
  }

  return {
    usePlatformModels,
    useAiConnectionUsage,
    useRefreshAiConnectionUsage,
    useAllocations,
    usePwCodeEnabled,
    usePreference,
  }
}
