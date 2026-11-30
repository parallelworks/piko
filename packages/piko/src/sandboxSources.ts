import { useCallback, useEffect, useRef, useState } from 'react'
import type { useFormatter } from 'use-intl'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'
import { isSandbox, type PwCodeMachine } from './machine'
import { type PwCodeTranslator, usePwCodeTranslations } from './messages'
import {
  type PwCodeSandboxSource,
  type PwCodeSandboxSourceBody,
  type PwCodeSandboxTarget,
  type PwCodeSharedVolume,
  sandboxFilesPath,
  sandboxTargets,
  sandboxUploadPath,
  sourceReadOnly,
} from './sandboxes'

type Translate = PwCodeTranslator<'agents'>
type ListFormat = Pick<ReturnType<typeof useFormatter>, 'list'>

export type PwCodeSourceKind = PwCodeSandboxSource['kind']

/** A source as a list shows it: one a sandbox holds, or one picked for a sandbox that hasn't started. */
export interface PwCodeSourceRow {
  key: string
  kind: PwCodeSourceKind
  folder: string
  /** A repository's URL, a bucket's pw:// address, or a volume's claim. */
  detail: string
  branch?: string | undefined
  writable: boolean
  readOnlyReason?: string | undefined
  error?: string | undefined
  /** Picked for a sandbox that hasn't started, so a repository's access isn't known yet. */
  pending?: boolean | undefined
}

/** Who besides the reader can reach a sandbox's namespace; undefined, or no groups, when the platform couldn't check. */
export type PwCodeSandboxReach = Pick<PwCodeSandboxTarget, 'groups' | 'others'>

/** What a sandbox flow asks the reader before it acts. */
export interface PwCodeSandboxConfirmation {
  title: string
  description: string
  confirmLabel: string
  destructive: boolean
  /** Rejects with the platform's refusal, for the host to show while it still asks. */
  onConfirm: () => Promise<void>
}

/** Asks the reader, settling once they answered or dismissed it. */
export type PwCodeSandboxConfirm = (
  request: PwCodeSandboxConfirmation
) => Promise<unknown>

export function sandboxSourceRow(s: PwCodeSandboxSource): PwCodeSourceRow {
  return {
    key: s.id,
    kind: s.kind,
    folder: s.folder,
    detail: s.url ?? s.bucket ?? s.volume ?? '',
    branch: s.branch,
    writable: s.writable,
    readOnlyReason: sourceReadOnly(s) ? s.readOnlyReason : undefined,
    error: s.error,
  }
}

function cleanFolder(folder: string): string {
  return folder
    .trim()
    .split('/')
    .filter(part => part && part !== '.')
    .join('/')
}

/** The folder a source goes in, as the platform names it. */
export function sourceFolder(b: PwCodeSandboxSourceBody): string {
  if (b.folder && b.kind !== 'volume') {
    return cleanFolder(b.folder)
  }
  switch (b.kind) {
    case 'repository':
      return (
        (b.url ?? '')
          .trim()
          .replace(/\/+$/, '')
          .split('/')
          .pop()
          ?.replace(/\.git$/, '') ?? ''
      )
    case 'bucket':
      return b.name ?? ''
    default:
      return b.volume ?? ''
  }
}

/** The GitHub account a repository belongs to, read as the platform reads its URL. */
function githubOwner(b: PwCodeSandboxSourceBody): string | undefined {
  if (b.kind !== 'repository') {
    return undefined
  }
  const text = (b.url ?? '').trim().replace(/\/+$/, '')
  if (!text.includes('://')) {
    const parts = text.replace(/^github\.com\//, '').split('/')
    return parts.length === 2 ? parts[0] : undefined
  }
  try {
    const url = new URL(text)
    return url.host.toLowerCase() === 'github.com'
      ? url.pathname.split('/').find(Boolean)
      : undefined
  } catch {
    return undefined
  }
}

export function pickedSourceRow(
  b: PwCodeSandboxSourceBody,
  i: number
): PwCodeSourceRow {
  return {
    key: String(i),
    kind: b.kind,
    folder: sourceFolder(b),
    detail:
      b.kind === 'bucket'
        ? `pw://${b.owner}/${b.name}`
        : (b.url ?? b.volume ?? ''),
    branch: b.branch,
    writable: !!b.writable,
    pending: true,
  }
}

/** Why the platform would refuse `source` beside those picked for a new sandbox, in words; undefined when it fits. */
export function sourcePickRefusal(
  picked: readonly PwCodeSandboxSourceBody[],
  source: PwCodeSandboxSourceBody,
  t: Translate
): string | undefined {
  const folder = sourceFolder(source)
  const { kind, detail } = pickedSourceRow(source, 0)
  if (
    picked.some(p => {
      const row = pickedSourceRow(p, 0)
      return row.kind === kind && row.detail === detail && row.folder === folder
    })
  ) {
    return t('sources.alreadyPicked')
  }
  const taken = picked
    .map(sourceFolder)
    .find(
      f =>
        f === folder || f.startsWith(`${folder}/`) || folder.startsWith(`${f}/`)
    )
  if (taken !== undefined) {
    return t('sources.folderTaken', { folder: taken })
  }
  const owner = githubOwner(source)?.toLowerCase()
  const other =
    owner && picked.map(githubOwner).find(o => o && o.toLowerCase() !== owner)
  return other ? t('sources.githubOwner', { owner: other }) : undefined
}

/** A source the platform took but couldn't set up, such as a repository that didn't clone, with its reason. */
export class PwCodeSourceSetupFailed {
  readonly folder: string
  readonly reason: string
  constructor(folder: string, reason: string) {
    this.folder = folder
    this.reason = reason
  }
}

/** What a source's row says besides its folder. */
export interface PwCodeSourceRowWords {
  /** Whether the session can push to it or write to it, once that's known. */
  access: string | null
  /** Where it comes from. */
  detail: string
  /** Why it's read-only, when the platform says. */
  readOnly: string | undefined
}

export function sourceRowWords(
  row: PwCodeSourceRow,
  t: Translate
): PwCodeSourceRowWords {
  return {
    access: sourceAccess(row, t),
    detail:
      row.kind === 'volume'
        ? t('sources.volumeDetail')
        : row.branch
          ? t('sources.detailBranch', {
              detail: row.detail,
              branch: row.branch,
            })
          : row.detail,
    readOnly: row.readOnlyReason
      ? t('sources.readOnlyReason', { reason: row.readOnlyReason })
      : undefined,
  }
}

function sourceAccess(row: PwCodeSourceRow, t: Translate): string | null {
  // Whether a repository can be pushed to, or a bucket asked for writing can be written, is known once it's added.
  if (
    row.pending &&
    (row.kind === 'repository' || (row.kind === 'bucket' && row.writable))
  ) {
    return null
  }
  if (!row.writable) {
    return t('sources.readOnly')
  }
  return row.kind === 'repository'
    ? t('sources.canPush')
    : t('sources.canWrite')
}

/** The warning about who else reaches what's added: anyone bound to the namespace with more than view can exec into
 *  the sandbox's pod. Null when the platform found no one. */
export function sourceReachWords(
  reach: PwCodeSandboxReach | undefined,
  t: Translate,
  format: ListFormat
): { title: string; lines: string[] } | null {
  const groups = reach?.groups
  if (!groups) {
    return {
      title: t('sources.uncheckedTitle'),
      lines: [t('sources.uncheckedBody')],
    }
  }
  if (groups.length === 0 && !reach?.others) {
    return null
  }
  return {
    title: t('sources.sharedTitle'),
    lines: [
      ...(groups.length > 0
        ? [t('sources.sharedBody', { groups: format.list(groups) })]
        : []),
      ...(reach?.others ? [t('sources.sharedOthers')] : []),
    ],
  }
}

/** A repository to add, as its form was filled in. */
export function repositorySource(form: {
  url: string
  branch: string
  folder: string
}): PwCodeSandboxSourceBody {
  return {
    kind: 'repository',
    url: form.url.trim(),
    ...(form.branch.trim() ? { branch: form.branch.trim() } : {}),
    ...(form.folder.trim() ? { folder: form.folder.trim() } : {}),
  }
}

/** Picking a bucket to add from those the reader can reach. */
export function useBucketSource(api: Pick<PwCodeApi, 'useBuckets'>) {
  const t = usePwCodeTranslations('agents')
  const { data: buckets, error, isLoading } = api.useBuckets()
  const [picked, setPicked] = useState<string | null>(null)
  const [missing, setMissing] = useState(false)
  const [writable, setWritable] = useState(false)
  const choices = (buckets ?? []).map(b => ({
    value: `${b.namespace}/${b.name}`,
    label: b.name,
    description: `pw://${b.namespace}/${b.name}`,
  }))
  const [owner, name] = picked?.split('/') ?? []
  return {
    choices,
    picked,
    pick: (value: string | null) => {
      setPicked(value)
      setMissing(false)
    },
    writable,
    setWritable,
    /** The buckets couldn't be listed, for the host's error message. */
    error,
    /** Said under the field once the form was sent without a bucket. */
    required: missing ? t('sources.bucketRequired') : undefined,
    placeholder: isLoading
      ? t('sources.bucketsLoading')
      : !error && choices.length === 0
        ? t('sources.noBuckets')
        : t('sources.bucketPlaceholder'),
    /** The bucket to add, or undefined, saying it's required, without one. */
    submit: (): PwCodeSandboxSourceBody | undefined => {
      if (owner && name) {
        return { kind: 'bucket', owner, name, writable }
      }
      setMissing(true)
      return undefined
    },
  }
}

/** Picking one of a namespace's shared volumes for a new sandbox, the first to begin with. */
export function useVolumeSource(volumes: readonly PwCodeSharedVolume[]) {
  const t = usePwCodeTranslations('agents')
  const [picked, setPicked] = useState<string | null>(
    volumes[0]?.claimName ?? null
  )
  const [writable, setWritable] = useState(false)
  const volume = volumes.find(v => v.claimName === picked)
  const canWrite = !!volume?.writable
  const writing = canWrite && writable
  return {
    choices: volumes.map(v => ({
      value: v.claimName,
      label: v.claimName,
      description: v.writable
        ? t('sources.volumeShared')
        : t('sources.volumeSharedReadOnly'),
    })),
    picked,
    pick: setPicked,
    canWrite,
    writable: writing,
    setWritable,
    /** Why it can't be written to, beside the switch. */
    readOnly: canWrite ? undefined : t('sources.volumeSharedReadOnly'),
    /** Said once the session is to write to a volume others share. */
    warning: writing ? t('sources.volumeWritableWarning') : undefined,
    submit: (): PwCodeSandboxSourceBody | undefined =>
      picked
        ? { kind: 'volume', volume: picked, writable: writing }
        : undefined,
  }
}

export interface PwCodeUpload {
  name: string
  done: boolean
  error?: unknown
  /** How far it is, in words; undefined once it failed, for the host's error message. */
  text: string | undefined
}

/** Uploading files to a running sandbox's work directory, one at a time, into a folder of it. `put` sends one file
 *  to the URL given, rejecting when it fails. */
export function useSandboxUpload<F extends { name: string }>({
  machine,
  put,
  notify,
}: {
  machine: string
  put: (url: string, file: F) => Promise<unknown>
  notify: (text: string) => void
}) {
  const t = usePwCodeTranslations('agents')
  const [folder, setFolder] = useState('')
  const [uploads, setUploads] = useState<Omit<PwCodeUpload, 'text'>[]>([])
  const [busy, setBusy] = useState(false)
  const upload = async (files: readonly F[]) => {
    setBusy(true)
    setUploads(files.map(f => ({ name: f.name, done: false })))
    let sent = 0
    for (const [i, file] of files.entries()) {
      const path = sandboxUploadPath(folder, file.name)
      const failed = await put(sandboxFilesPath(machine, path), file).then(
        () => undefined,
        (e: unknown) => e
      )
      if (!failed) {
        sent++
      }
      setUploads(current =>
        current.map((u, j) =>
          j === i
            ? { ...u, done: true, ...(failed ? { error: failed } : {}) }
            : u
        )
      )
    }
    setBusy(false)
    if (sent > 0) {
      notify(t('sources.uploaded', { count: sent }))
    }
  }
  return {
    folder,
    setFolder,
    busy,
    upload,
    uploads: uploads.map(
      (u): PwCodeUpload => ({
        ...u,
        text: u.error
          ? undefined
          : u.done
            ? t('sources.uploadDone')
            : t('sources.uploadSending'),
      })
    ),
  }
}

export type PwCodeSourceView =
  | 'list'
  | 'repository'
  | 'bucket'
  | 'volume'
  | 'upload'

/** A source as the list offers it: what it says, where its folder downloads from, and whether it can come off. */
export interface PwCodeSourceItem {
  row: PwCodeSourceRow
  words: PwCodeSourceRowWords
  /** Where its folder downloads from; undefined while it can't be downloaded. */
  download: string | undefined
  removable: boolean
}

export interface SourceListOptions {
  rows: readonly PwCodeSourceRow[]
  /** Adds the source, resolving to a refusal, or nothing once it's in; undefined while nothing can be added. */
  onAdd?: ((source: PwCodeSandboxSourceBody) => Promise<unknown>) | undefined
  onRemove: (row: PwCodeSourceRow) => Promise<unknown>
  /** The namespace's shared volumes, offered only when the sandbox starts. */
  volumes?: readonly PwCodeSharedVolume[] | undefined
  /** The running sandbox, whose folders download and take uploads; undefined for one that hasn't started. */
  machine?: string | undefined
  confirm: PwCodeSandboxConfirm
  notify: (text: string) => void
  /** Back on the list from a form, as after an add, so the host can put focus back where it was. */
  onBackToList?: (() => void) | undefined
}

/** A sandbox's sources and adding them: to a running sandbox when `machine` is set, or to the list a new one starts
 *  with. A form left before its add answered neither shows the refusal nor closes on success. */
export function useSourceList({
  rows,
  onAdd,
  onRemove,
  volumes,
  machine,
  confirm,
  notify,
  onBackToList,
}: SourceListOptions) {
  const t = usePwCodeTranslations('agents')
  const [picked, setView] = useState<PwCodeSourceView>('list')
  // A sandbox that stops while a form is open can't take the source any more.
  const view: PwCodeSourceView = onAdd ? picked : 'list'
  // The folder of the add in flight, whose row can't be removed or downloaded before it's in.
  const [adding, setAdding] = useState<string | null>(null)
  const pending = adding !== null
  const [error, setError] = useState<unknown>(null)
  const visit = useRef(0)
  const backToList = useRef(onBackToList)
  backToList.current = onBackToList
  const leave = useCallback(() => {
    visit.current++
    setError(null)
    setView('list')
  }, [])
  const back = () => {
    backToList.current?.()
    leave()
  }
  const addable = onAdd !== undefined
  useEffect(() => {
    if (!addable) {
      leave()
    }
  }, [addable, leave])

  const add = async (source: PwCodeSandboxSourceBody) => {
    if (!onAdd || pending) {
      return
    }
    const folder = sourceFolder(source)
    setAdding(folder)
    setError(null)
    const sent = visit.current
    const refused = await onAdd(source)
      .catch((e: unknown) => e)
      .finally(() => setAdding(null))
    const stillOpen = sent === visit.current
    if (refused) {
      if (stillOpen) {
        setError(refused)
      }
      return
    }
    if (machine) {
      notify(t('sources.added', { folder }))
    }
    if (stillOpen) {
      back()
    }
  }
  const remove = (row: PwCodeSourceRow) => {
    // A pick for a sandbox that hasn't started is only a draft.
    if (row.pending) {
      void onRemove(row)
      return
    }
    void confirm({
      title: t('sources.removeTitle', { folder: row.folder }),
      description: t('sources.removeDescription'),
      confirmLabel: t('sources.remove'),
      destructive: true,
      onConfirm: async () => {
        const refused = await onRemove(row)
        if (refused) {
          throw refused
        }
        notify(t('sources.removed', { folder: row.folder }))
      },
    })
  }

  const titles: Record<PwCodeSourceView, string> = {
    list: t('sources.title'),
    repository: t('sources.addRepository'),
    bucket: t('sources.addBucket'),
    volume: t('sources.addVolume'),
    upload: t('sources.upload'),
  }
  const addOptions: {
    view: Exclude<PwCodeSourceView, 'list'>
    label: string
    description: string
  }[] = onAdd
    ? [
        {
          view: 'repository',
          label: t('sources.menuRepository'),
          description: t('sources.menuRepositoryDescription'),
        },
        {
          view: 'bucket',
          label: t('sources.menuBucket'),
          description: t('sources.menuBucketDescription'),
        },
        ...(volumes && volumes.length > 0
          ? [
              {
                view: 'volume' as const,
                label: t('sources.menuVolume'),
                description: t('sources.menuVolumeDescription'),
              },
            ]
          : []),
        ...(machine
          ? [
              {
                view: 'upload' as const,
                label: t('sources.menuFiles'),
                description: t('sources.menuFilesDescription'),
              },
            ]
          : []),
      ]
    : []

  return {
    view,
    title: titles[view],
    show: setView,
    back,
    /** Leaves any form, as when the list closes. */
    leave,
    add,
    remove,
    /** An add is under way, which holds the form. */
    pending,
    /** Why the last add was refused, for the form still open. */
    error,
    addOptions,
    /** Picks for a new sandbox go to whoever else reaches the namespace it starts in, which can change after them. */
    picksShared: rows.some(row => row.pending && row.kind !== 'volume'),
    items: rows.map((row): PwCodeSourceItem => {
      const inFlight = !row.pending && row.folder === adding
      return {
        row,
        words: sourceRowWords(row, t),
        download:
          machine &&
          !row.pending &&
          !inFlight &&
          row.kind !== 'bucket' &&
          !row.error
            ? sandboxFilesPath(machine, row.folder)
            : undefined,
        removable: !inFlight,
      }
    }),
  }
}

/** A running or stopped sandbox's sources, and adding to and taking from them while it runs; null for any other
 *  machine. Who else reaches it is asked only while `open`, and adding waits for that answer, so the warning shows
 *  before anything is handed over. `update` lists the sandbox as a change answered with it. */
export function useSandboxSources({
  api,
  machine,
  open,
  recheck,
  update,
}: {
  api: Pick<
    PwCodeApi,
    'useSandboxTargets' | 'addSandboxSources' | 'removeSandboxSource'
  >
  machine: PwCodeMachine | undefined
  open: boolean
  recheck: () => void
  update: (changed: Schemas['AgentMachine']) => void
}) {
  const t = usePwCodeTranslations('agents')
  const sandbox = machine && isSandbox(machine) ? machine.sandbox : undefined
  const { data: targets, error: targetsError } = api.useSandboxTargets(
    open && !!sandbox
  )
  if (!machine || !sandbox) {
    return null
  }
  // A failed request, or a namespace the targets don't list, leaves who else reaches the sandbox unknown.
  const reach = sandboxTargets(targets?.clusters).find(
    target =>
      target.cluster === sandbox.cluster &&
      target.namespace === sandbox.namespace
  )
  const running = sandbox.state === 'running'
  const answered = !!(targets || targetsError)
  const changed = (data: Schemas['AgentMachine'] | undefined) =>
    data ? update(data) : recheck()
  const add = async (source: PwCodeSandboxSourceBody) => {
    const { data, error } = await api.addSandboxSources(machine.id, [source])
    changed(data)
    if (error) {
      return error
    }
    // A repository that doesn't clone is still added, with git's reason.
    const folder = sourceFolder(source)
    const failed = data?.sandbox?.sources?.find(s => s.folder === folder)?.error
    return failed ? new PwCodeSourceSetupFailed(folder, failed) : undefined
  }
  return {
    rows: (sandbox.sources ?? []).map(sandboxSourceRow),
    reach,
    /** The sandbox runs, so its folders download and take uploads. */
    running,
    add: running && answered ? add : undefined,
    /** Adding waits on who else reaches the sandbox. */
    addLoading: running && !answered,
    /** Why nothing can be added now. */
    addHint: running ? undefined : t('sources.addWhileRunning'),
    remove: async (row: PwCodeSourceRow) => {
      const { data, error } = await api.removeSandboxSource(machine.id, row.key)
      changed(data)
      return error
    },
  }
}
