import { useState } from 'react'
import type { PwCodeApi } from './createPwCodeApi'
import type { PwCodeTranslator } from './messages'
import type { PwCodeAddedDirectory, PwCodeAllowedDirectory } from './types'

type Translate = PwCodeTranslator<'agents'>

/** Where a path's last segment starts, at its last separator. */
export const lastSegmentAt = (path: string): number =>
  Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'), 0)

/** The path's segments, each with the separator that ends it. */
export function pathSegments(path: string): string[] {
  return path.match(/[^/\\]*[/\\]|[^/\\]+$/g) ?? []
}

/** The monospace `head`, `full` pixels wide, cut to the whole characters and ellipsis that fit in `room`; null when it fits whole. */
export function cutToFit(
  head: string,
  full: number,
  room: number
): string | null {
  const chars = [...head]
  if (full <= room + 0.5 || chars.length === 0) {
    return null
  }
  const fit = Math.floor(room / (full / chars.length) + 0.01)
  return fit > 0 ? `${chars.slice(0, fit - 1).join('')}…` : ''
}

/** The letter spacing that stretches `cut`, from the monospace `head` `full` pixels wide, across `room`, so the sliver a whole-character cut leaves is spread between its characters rather than left blank beside them; none for a single character. */
export function cutSpacing(
  head: string,
  full: number,
  room: number,
  cut: string
): number {
  const chars = [...head].length
  const shown = [...cut].length
  if (shown < 2 || chars === 0) {
    return 0
  }
  return Math.max(room - shown * (full / chars), 0) / (shown - 1)
}

/** A path cut as far as it goes: the prefix, an ellipsis for what leads to the last segment, and that segment. */
export function shortestPath(path: string, prefix = ''): string {
  const cut = lastSegmentAt(path)
  return `${prefix}${cut > 0 ? '…' : ''}${path.slice(cut)}`
}

const scopes = ['local', 'project', 'user'] as const

/** Where pw code saves a directory it adds for every session. */
export type PwCodeDirectoryScope = (typeof scopes)[number]

const isScope = (scope: string): scope is PwCodeDirectoryScope =>
  (scopes as readonly string[]).includes(scope)

/** A directory saved in settings outlives the session, which cannot remove it. */
export const isSavedDirectory = (dir: PwCodeAddedDirectory): boolean =>
  (dir.scopes ?? []).length > 0

/** The settings a directory is saved in, of those this package knows. */
export function directoryScopes(
  dir: PwCodeAddedDirectory
): PwCodeDirectoryScope[] {
  return (dir.scopes ?? []).filter(isScope)
}

/** What an approval let the session do in a directory, and whether that
 *  reaches below it. */
export function allowedAccess({
  edit,
  subtree,
}: PwCodeAllowedDirectory): 'edit' | 'read' | 'editFolder' | 'readFolder' {
  if (!subtree) {
    return edit ? 'editFolder' : 'readFolder'
  }
  return edit ? 'edit' : 'read'
}

/** A session's working directory as it is written, on its machine. */
export interface PwCodeWorkingDirectoryText {
  /** Stays whole before the path, which may be cut from the middle. */
  prefix: string
  text: string
  /** What a control that opens the session's directories is called. */
  label: string
}

export function workingDirectoryText(
  machineName: string,
  workspace: string,
  t: Translate
): PwCodeWorkingDirectoryText {
  const prefix = `${machineName}:`
  const text = `${prefix}${workspace}`
  return { prefix, text, label: t('detail.workingDirectory', { path: text }) }
}

export interface PwCodeAddedDirectoryRow {
  path: string
  /** Where it is kept, a line each: the session alone, or each settings file it is saved in. */
  scopes: string[]
  /** Only one added for the session alone: one saved in settings outlives it. */
  removable: boolean
  removeLabel: string
}

export interface PwCodeAllowedDirectoryRow {
  path: string
  access: string
}

/** A session's added and allowed directories as they are listed. */
export interface PwCodeSessionDirectories {
  added: PwCodeAddedDirectoryRow[]
  /** How the ones saved in settings are removed instead, while one is listed. */
  savedNote: string | undefined
  allowed: PwCodeAllowedDirectoryRow[]
}

export function sessionDirectories(
  added: readonly PwCodeAddedDirectory[],
  allowed: readonly PwCodeAllowedDirectory[],
  t: Translate
): PwCodeSessionDirectories {
  return {
    added: added.map(dir => ({
      path: dir.path,
      scopes: isSavedDirectory(dir)
        ? directoryScopes(dir).map(scope => t(`detail.directoryScope.${scope}`))
        : [t('detail.directoryScope.session')],
      removable: !isSavedDirectory(dir),
      removeLabel: t('detail.removeDirectory', { path: dir.path }),
    })),
    savedNote: added.some(isSavedDirectory)
      ? t('detail.savedDirectoriesNote')
      : undefined,
    allowed: allowed.map(dir => ({
      path: dir.path,
      access: t(`detail.allowedAccess.${allowedAccess(dir)}`),
    })),
  }
}

/** Removing the directories added for a session only, one request per path at
 *  a time. A refusal puts the path back, so it can be tried again. */
export function useRemoveSessionDirectory(
  api: Pick<PwCodeApi, 'removeSessionDirectory'>,
  machine: string,
  sessionId: string
): {
  /** The paths whose removal is under way. */
  pending: ReadonlySet<string>
  /** Why the last removal failed: the machine's refusal, or what was thrown. */
  error: unknown
  remove: (path: string) => Promise<void>
} {
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set())
  const [error, setError] = useState<unknown>(null)
  const remove = async (path: string) => {
    if (pending.has(path)) {
      return
    }
    setPending(current => new Set(current).add(path))
    setError(null)
    const refusal = await api
      .removeSessionDirectory(machine, sessionId, path)
      .catch((thrown: unknown) => thrown)
    if (refusal) {
      setError(refusal)
      setPending(current => {
        const next = new Set(current)
        next.delete(path)
        return next
      })
    }
  }
  return { pending, error, remove }
}
