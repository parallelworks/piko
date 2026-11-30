import { useEffect, useRef, useState } from 'react'
import type { PwCodeApi } from './createPwCodeApi'
import { isSandbox, type PwCodeMachine } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  type PwCodeSandboxPage,
  sandboxActions,
  sandboxFilesPath,
  sandboxGone,
  sandboxPage,
  useSandboxStep,
} from './sandboxes'
import type {
  PwCodeSandboxConfirm,
  PwCodeSandboxConfirmation,
} from './sandboxSources'

type Translate = PwCodeTranslator<'agents'>

/** Starts a stopped or failed sandbox again, passing on why it didn't; true once the platform took it. */
export async function tryResumeSandbox(
  api: Pick<PwCodeApi, 'resumeSandbox'>,
  machine: string,
  onRefusal: (refusal: unknown) => void
): Promise<boolean> {
  // openapi-fetch throws when nothing answers.
  const { error } = await api
    .resumeSandbox(machine)
    .catch((thrown: unknown) => ({ error: thrown }))
  if (error) {
    onRefusal(error)
    return false
  }
  return true
}

export interface PwCodeSandboxActions {
  stop: () => void
  resume: () => Promise<void>
  remove: () => void
  /** The action under way, which holds the others back. */
  running: 'stop' | 'resume' | 'delete' | null
  /** A confirm is open, or what it confirmed still runs. */
  holding: boolean
}

export interface SandboxActionsOptions {
  api: Pick<PwCodeApi, 'stopSandbox' | 'resumeSandbox' | 'deleteSandbox'>
  machine: Pick<PwCodeMachine, 'id' | 'name'> | undefined
  /** Asks before stopping or deleting. */
  confirm: PwCodeSandboxConfirm
  /** Tells the reader it's done, such as in a toast. */
  notify: (text: string) => void
  /** Why a start again was refused, which nothing asked first. */
  onRefusal: (refusal: unknown) => void
  /** Reads the sandbox again after a change. */
  onChanged: () => void
  /** Leaves for the start page once the sandbox is deleted. */
  showStart: () => void
}

/** Stopping a sandbox and deleting it, each after asking, and starting it again. */
export function useSandboxActions({
  api,
  machine,
  confirm,
  notify,
  onRefusal,
  onChanged,
  showStart,
}: SandboxActionsOptions): PwCodeSandboxActions {
  const t = usePwCodeTranslations('agents')
  const [running, setRunning] = useState<PwCodeSandboxActions['running']>(null)
  const [asking, setAsking] = useState(false)

  const run = async (
    action: NonNullable<PwCodeSandboxActions['running']>,
    work: () => Promise<void>
  ) => {
    setRunning(action)
    try {
      await work()
    } finally {
      setRunning(null)
    }
  }
  const ask = (request: PwCodeSandboxConfirmation) => {
    setAsking(true)
    void confirm(request).finally(() => setAsking(false))
  }

  if (!machine) {
    const none = () => {}
    return {
      stop: none,
      resume: async () => {},
      remove: none,
      running,
      holding: asking,
    }
  }
  const { id, name } = machine
  return {
    stop: () =>
      ask({
        title: t('sandbox.stopTitle', { name }),
        description: t('sandbox.stopDescription'),
        confirmLabel: t('sandbox.stop'),
        destructive: false,
        onConfirm: () =>
          run('stop', async () => {
            const { error } = await api.stopSandbox(id)
            if (error) {
              throw error
            }
            notify(t('sandbox.stopped', { name }))
            onChanged()
          }),
      }),
    resume: () =>
      run('resume', async () => {
        if (await tryResumeSandbox(api, id, onRefusal)) {
          onChanged()
        }
      }),
    remove: () =>
      ask({
        title: t('sandbox.deleteTitle', { name }),
        description: t('sandbox.deleteDescription'),
        confirmLabel: t('sandbox.delete'),
        destructive: true,
        onConfirm: () =>
          run('delete', async () => {
            const { error } = await api.deleteSandbox(id)
            if (error) {
              throw error
            }
            notify(t('sandbox.deleted', { name }))
            onChanged()
            showStart()
          }),
      }),
    running,
    holding: asking || running !== null,
  }
}

/** An entry of a sandbox session's menu. Download goes to `href`, which a host opens as a download. */
export type PwCodeSandboxMenuItem =
  | { action: 'download'; label: string; href: string }
  | {
      action: 'stop' | 'delete'
      label: string
      destructive: boolean
      disabled: boolean
      run: () => void
    }

/** The menu entries of a session in a sandbox: downloading its work directory while it runs, stopping it while it
 *  can stop, and deleting it. None for a session on any other machine. */
export function sandboxMenuItems(
  machine: PwCodeMachine | undefined,
  actions: Pick<PwCodeSandboxActions, 'running' | 'stop' | 'remove'>,
  t: Translate
): PwCodeSandboxMenuItem[] {
  if (!machine || !isSandbox(machine)) {
    return []
  }
  const busy = actions.running !== null
  const state = machine.sandbox?.state
  return [
    ...(state === 'running'
      ? [
          {
            action: 'download' as const,
            label: t('sandbox.downloadWorkDirectory'),
            href: sandboxFilesPath(machine.id, ''),
          },
        ]
      : []),
    ...(sandboxActions(state).stop
      ? [
          {
            action: 'stop' as const,
            label: t('sandbox.stop'),
            destructive: false,
            disabled: busy,
            run: actions.stop,
          },
        ]
      : []),
    {
      action: 'delete',
      label: t('sandbox.delete'),
      destructive: true,
      disabled: busy,
      run: actions.remove,
    },
  ]
}

export interface SandboxProgressOptions
  extends Omit<SandboxActionsOptions, 'api' | 'machine' | 'onChanged'> {
  api: SandboxActionsOptions['api'] & Pick<PwCodeApi, 'useSandbox'>
  machine: string
  /** Opens the sandbox's first session once it runs, in place of its page. */
  openSession: (sessionId: string) => void
}

/** A sandbox's page while it starts or once it settled: how far it is, what it says, and what can be done to it.
 *  Once its first session runs, that session opens, unless a dialog is being answered. */
export function useSandboxProgress({
  api,
  machine,
  openSession,
  ...host
}: SandboxProgressOptions) {
  const t = usePwCodeTranslations('agents')
  const { data, error, mutate } = api.useSandbox(machine)
  // A sandbox deleted meanwhile is gone, whatever was read of it before.
  const gone = sandboxGone(error)
  const status = gone ? undefined : data
  const step = useSandboxStep(status)
  const page: PwCodeSandboxPage | undefined =
    status && sandboxPage(status, step, t)
  // The read before a delete still names the session until the next one answers.
  const deleted = useRef(false)
  const actions = useSandboxActions({
    ...host,
    api,
    machine: status?.machine,
    onChanged: () => void mutate(),
    showStart: () => {
      deleted.current = true
      host.showStart()
    },
  })
  const open = useRef(openSession)
  open.current = openSession
  const sessionId =
    page?.kind === 'opening' ? status?.machine.sandbox?.sessionId : undefined
  // Opening the session would close a dialog the reader is answering.
  const { holding } = actions
  useEffect(() => {
    if (sessionId && !holding && !deleted.current) {
      open.current(sessionId)
    }
  }, [sessionId, holding])

  const sandbox = status?.machine.sandbox
  return {
    gone,
    page,
    step,
    name: status?.machine.name,
    /** The namespace, cluster and size it runs in. */
    where: sandbox
      ? t('sandbox.where', {
          namespace: sandbox.namespace,
          cluster: sandbox.cluster,
          size: sandbox.size,
        })
      : '',
    /** What a screen reader is told as it changes. */
    announcement: gone ? t('sandbox.goneTitle') : (page?.announcement ?? ''),
    /** A read that failed before anything was read, for the host's error message. */
    error,
    actions,
  }
}
