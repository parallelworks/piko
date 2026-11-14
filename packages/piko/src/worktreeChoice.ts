import { useState } from 'react'
import type { Schemas } from './apiClient'
import type { PwCodeApi } from './createPwCodeApi'

type Worktree = Schemas['AgentSessionWorktree']

/** Some of what removing a worktree would delete: the lines its machine
 *  sent, and how many more there are. */
export interface PwCodeWorktreeLines {
  total: number
  lines: string[]
  more: number
}

/** What removing a worktree would delete, as git lists it. */
export interface PwCodeWorktreeWork {
  /** git could not say what the worktree holds. */
  unchecked: boolean
  /** Files changed or not tracked; null for none. */
  files: PwCodeWorktreeLines | null
  /** Commits no other branch holds; null for none. */
  commits: PwCodeWorktreeLines | null
}

function workLines(
  lines: string[] | null | undefined,
  total: number
): PwCodeWorktreeLines | null {
  if (total === 0) {
    return null
  }
  const shown = lines ?? []
  return { total, lines: shown, more: Math.max(total - shown.length, 0) }
}

/** Null when removing the worktree would delete nothing git knows of. */
export function worktreeWork(worktree: Worktree): PwCodeWorktreeWork | null {
  const { fileCount = 0, commitCount = 0, unchecked } = worktree
  if (!unchecked && fileCount === 0 && commitCount === 0) {
    return null
  }
  return {
    unchecked: !!unchecked,
    files: workLines(worktree.files, fileCount),
    commits: workLines(worktree.commits, commitCount),
  }
}

/** The worktree a session works in, for deleting the session, with the
 *  choice to remove it too. It is kept unless removing it is chosen;
 *  `onChange` hears the worktree's root then, and undefined once it is kept. */
export function useWorktreeChoice(
  api: Pick<PwCodeApi, 'useSessionWorktree'>,
  session: Schemas['AgentSession'] | undefined,
  onChange: (removeRoot: string | undefined) => void
): {
  /** The worktree, while the session works in one. */
  worktree: Worktree | undefined
  remove: boolean
  choose: (remove: boolean) => void
} {
  const { data } = api.useSessionWorktree(session)
  const [remove, setRemove] = useState(false)
  const root = data?.root
  return {
    worktree: root ? data : undefined,
    remove,
    choose: next => {
      setRemove(next)
      onChange(next ? root : undefined)
    },
  }
}
