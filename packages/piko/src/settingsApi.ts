// biome-ignore-all lint/correctness/noComponentHookFactories: a host builds these hooks once per API client, at module level
import type {
  BoundSetting,
  PermissionMode,
} from '@parallelworks/ui/ai/headless'
import { useCallback, useMemo, useRef, useState } from 'react'
import { billsAllocation } from './allocations'
import type { PwCodeClient, PwCodeResult, Schemas } from './apiClient'

type SettingsBody = Schemas['AgentSessionSettingsBody']
type Effort = NonNullable<SettingsBody['effort']>

export interface PwCodeSessionSettingsOptions {
  machine: string
  sessionId: string
  model: string | undefined
  effort?: string | undefined
  allocation: string | undefined
  claudeAccount?: string | undefined
  /** Billed by a switch to a model the platform bills, while the session has
   *  had no allocation of its own: the host's selected one, such as its
   *  chat's, or `usePlatformDefaults`'s. A session started on a model that
   *  bills none is sent none, so this may be the only one such a switch
   *  has; without any, the machine refuses it. */
  nativeAllocation?: string | null | undefined
  locked: boolean
  live: boolean
  onPatched: () => void
  onError: (error: unknown) => void
  /** Called as a mode is picked, before the machine answers. */
  onModePicked?: ((mode: PermissionMode) => void) | undefined
  /** Called as an effort level is picked, before the machine answers. */
  onEffortPicked?: ((effort: string) => void) | undefined
  /** Called once the machine takes an account; it refuses one it cannot use, such as one signed out. */
  onAccountSaved?: ((account: string) => void) | undefined
}

export interface PwCodeSessionSettings {
  model: BoundSetting
  effort: BoundSetting
  allocation: BoundSetting
  account: BoundSetting
  setMode: (mode: PermissionMode) => void
  saving: boolean
}

type Picked = {
  model?: string
  effort?: string
  allocation?: string
  claudeAccount?: string
}

/** `act` as one function from render to render, calling the latest render's. */
function useLatest<A extends unknown[]>(
  act: (...args: A) => void
): (...args: A) => void {
  const latest = useRef(act)
  latest.current = act
  return useCallback((...args: A) => latest.current(...args), [])
}

/** The same setting while its value and whether it is disabled hold, so a
 *  picker drawn from it can skip a render. */
function useBoundSetting(
  value: BoundSetting['value'],
  disabled: boolean,
  onChange: BoundSetting['onChange']
): BoundSetting {
  const change = useLatest(onChange)
  return useMemo(
    () => ({ value, disabled, onChange: change }),
    [value, disabled, change]
  )
}

export function settingsApi(client: PwCodeClient) {
  /** Changes what a live session runs as, answering with its new state. */
  function updateSessionSettings(
    machine: string,
    id: string,
    body: SettingsBody
  ): Promise<PwCodeResult<Schemas['SessionState']>> {
    return client.PATCH('/api/code/machines/{machine}/sessions/{id}/settings', {
      params: { path: { machine, id } },
      body,
    })
  }

  /** The session's own model, effort, allocation, account and permission
   *  mode, for pickers that show and change them. A pick shows at once and
   *  goes back if the machine refuses it. A session that cannot take a change
   *  (not live yet, or unreachable) shows its pickers disabled rather than
   *  dropping a pick. */
  function useSessionSettings({
    machine,
    sessionId,
    model,
    effort,
    allocation,
    claudeAccount,
    nativeAllocation,
    locked,
    live,
    onPatched,
    onError,
    onModePicked,
    onEffortPicked,
    onAccountSaved,
  }: PwCodeSessionSettingsOptions): PwCodeSessionSettings {
    // Effort saves while another save is in flight, so one ending doesn't mean all have.
    const [inFlight, setInFlight] = useState(0)
    const saving = inFlight > 0
    // Kept from any model: a session can hold one while on a model that bills none, and a switch clears it.
    const platformAllocation = useRef('')
    if (allocation) {
      platformAllocation.current = allocation
    }
    // A pick shows at once, until the session reports a value of its own.
    const [picked, setPicked] = useState<(Picked & { over: string }) | null>(
      null
    )
    const reported = [model, effort, allocation, claudeAccount].join('|')
    const pick = picked?.over === reported ? picked : null
    const pickNext = (change: Picked) =>
      setPicked(previous => ({
        ...(previous?.over === reported ? previous : {}),
        ...change,
        over: reported,
      }))

    const patch = useCallback(
      async (body: SettingsBody) => {
        setInFlight(count => count + 1)
        let error: unknown
        try {
          error = (await updateSessionSettings(machine, sessionId, body)).error
        } catch (thrown) {
          // The client throws when a request gets no answer, such as offline.
          error = thrown
        }
        setInFlight(count => count - 1)
        if (error) {
          setPicked(null)
          onError(error)
          return false
        }
        onPatched()
        return true
      },
      [machine, sessionId, onError, onPatched]
    )

    const shownModel = pick?.model ?? model
    const shownAllocation = pick?.allocation ?? allocation
    const disabled = !live || locked || saving

    const modelSetting = useBoundSetting(shownModel, disabled, next => {
      const bills = billsAllocation(next)
      const nextAllocation = bills
        ? shownAllocation ||
          platformAllocation.current ||
          nativeAllocation ||
          ''
        : ''
      pickNext({ model: next, allocation: nextAllocation })
      void patch({
        model: next,
        ...(nextAllocation || !bills ? { allocation: nextAllocation } : {}),
      })
    })
    const allocationSetting = useBoundSetting(
      shownAllocation,
      disabled,
      next => {
        if (!shownModel) {
          return
        }
        pickNext({ model: shownModel, allocation: next })
        void patch({ model: shownModel, allocation: next })
      }
    )

    // The slider stays open for several steps, so a save in flight doesn't disable it, which
    // would drop its focus: the newest level waits for that save and goes next, in order.
    const effortQueue = useRef<{ sending: boolean; next: string | null }>({
      sending: false,
      next: null,
    })
    // The session reports each level it saves, so an earlier one lands while the newest still waits.
    const [sendingEffort, setSendingEffort] = useState<string | null>(null)
    const sendEffort = async (level: string) => {
      const queue = effortQueue.current
      queue.next = level
      if (queue.sending) {
        return
      }
      queue.sending = true
      try {
        while (queue.next !== null) {
          const sending = queue.next
          queue.next = null
          // The picker offers only levels the route takes.
          await patch({ effort: sending as Effort })
        }
      } finally {
        queue.sending = false
        setSendingEffort(null)
      }
    }
    const effortSetting = useBoundSetting(
      sendingEffort ?? pick?.effort ?? effort ?? '',
      !live || locked,
      next => {
        pickNext({ effort: next })
        setSendingEffort(next)
        onEffortPicked?.(next)
        void sendEffort(next)
      }
    )

    const setMode = useLatest((mode: PermissionMode) => {
      onModePicked?.(mode)
      void patch({ permissionMode: mode })
    })
    const accountSetting = useBoundSetting(
      pick?.claudeAccount ?? claudeAccount,
      disabled,
      next => {
        pickNext({ claudeAccount: next })
        void patch({ claudeAccount: next }).then(saved => {
          if (saved) {
            onAccountSaved?.(next)
          }
        })
      }
    )
    return {
      model: modelSetting,
      effort: effortSetting,
      allocation: allocationSetting,
      account: accountSetting,
      setMode,
      saving,
    }
  }

  return { updateSessionSettings, useSessionSettings }
}
