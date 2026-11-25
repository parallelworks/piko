import { useCallback, useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeMachine } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'

type Translate = PwCodeTranslator<'agents'>

type Machine = Pick<
  PwCodeMachine,
  'id' | 'name' | 'os' | 'pwVersion' | 'pwBuild' | 'pwUpdate' | 'pwUpgrade'
>

/** What an open session's screen says of a newer pw for its machine. */
export interface PwCodeUpdateNotice {
  /** The pw and how far installing it got; the reader sets aside one of
   *  these, and the next brings the notice back. */
  key: string
  state: Schemas['PwUpdate']['state']
  /** A failed install is a warning; the rest is news. */
  tone: 'neutral' | 'warning'
  text: string
  /** How much of the download has arrived, in percent, while an install
   *  reports it: the daemon's automatic one does not. */
  progress: number | undefined
  /** Names the button that installs it, when /upgrade can from here. */
  action: string | undefined
}

/** The pw the machine runs, named as its update is: by build on canary,
 *  whose builds share a release. */
function runningPw(machine: Machine): string {
  const canary = machine.pwUpdate?.canary === true
  return (
    (canary ? machine.pwBuild : machine.pwVersion) ?? machine.pwVersion ?? ''
  )
}

/** Null when the machine's pw is the newest, or its daemon says nothing of it. */
export function pwUpdateNotice(
  machine: Machine | undefined,
  t: Translate
): PwCodeUpdateNotice | null {
  const update = machine?.pwUpdate
  if (!machine || !update) {
    return null
  }
  const values = {
    version: update.version,
    machine: machine.name,
    running: runningPw(machine),
  }
  const notice = {
    key: `${machine.id}:${update.version}:${update.error ? 'failed' : update.state}`,
    state: update.state,
    tone: 'neutral' as const,
    progress: undefined,
    action: undefined,
  }
  switch (update.state) {
    case 'installing':
      return {
        ...notice,
        text: t('pwUpdate.installing', values),
        progress: update.progress,
      }
    case 'installed':
      return {
        ...notice,
        text: t('pwUpdate.installed', {
          ...values,
          os: machine.os === 'windows' ? 'windows' : 'other',
        }),
      }
    case 'needs_admin':
      return {
        ...notice,
        text: t('pwUpdate.needsAdmin', {
          ...values,
          path: update.path ?? 'pw',
        }),
      }
  }
  if (!machine.pwUpgrade) {
    return { ...notice, text: t('pwUpdate.availableElsewhere', values) }
  }
  if (update.error) {
    return {
      ...notice,
      tone: 'warning',
      text: t('pwUpdate.failed', { ...values, error: update.error }),
      action: t('detail.retry'),
    }
  }
  return {
    ...notice,
    text: t('pwUpdate.available', values),
    action: t('pwUpdate.update'),
  }
}

/** Set aside for as long as this page stays loaded, across the sessions it opens. */
const setAside = new Set<string>()

/** The newer pw for an open session's machine, and /upgrade run on that
 *  session to install it. The host shows `notice` while it is set, and the
 *  listing it reads the machine from says how the install goes. */
export function usePwUpdate({
  upgrade,
  machine,
  sessionId,
  archived,
  notify,
  onError,
}: {
  /** `api.upgradePw`. */
  upgrade: (
    machine: string,
    sessionId: string
  ) => Promise<{ answer: string } | { error: unknown }>
  /** The session's machine, as `api.useMachine` reads it. */
  machine: { machine: Machine | undefined; recheck: () => void }
  sessionId: string
  /** Running /upgrade on an archived session would bring it back from Archived, so it offers no button. */
  archived: boolean
  /** Shows what the daemon answered. */
  notify: (text: string) => void
  /** Shows why the daemon refused. */
  onError: (error: unknown) => void
}): {
  notice: PwCodeUpdateNotice | null
  /** The install was asked for and has yet to answer. */
  starting: boolean
  update: () => void
  dismiss: () => void
} {
  const t = usePwCodeTranslations('agents')
  const { machine: info, recheck } = machine
  const [starting, setStarting] = useState(false)
  const [, setDismissed] = useState(0)
  const notice = pwUpdateNotice(info, t)
  const id = info?.id

  const update = useCallback(() => {
    if (!id || starting || archived) {
      return
    }
    setStarting(true)
    void upgrade(id, sessionId)
      .then(outcome => {
        if ('error' in outcome) {
          onError(outcome.error)
        } else {
          notify(outcome.answer)
        }
      })
      .finally(() => {
        setStarting(false)
        recheck()
      })
  }, [id, starting, archived, upgrade, sessionId, onError, notify, recheck])

  const key = notice?.key
  const dismiss = useCallback(() => {
    if (key) {
      setAside.add(key)
      setDismissed(n => n + 1)
    }
  }, [key])

  const shown = notice && !setAside.has(notice.key) ? notice : null
  return {
    notice: shown && archived ? { ...shown, action: undefined } : shown,
    starting,
    update,
    dismiss,
  }
}
