import { useEffect, useRef } from 'react'

/** The worktree a session works in, as its actions take it, and a way to read it again. */
export type PwCodeWorktreeRef = { root: string; refresh: () => void }

/** The worktree `useSessionWorktree` read, read again whenever the live
 *  session reports it moved; undefined while the session works where it
 *  launched. */
export function useFollowedWorktree(
  worktree: {
    data?: { root?: string | undefined } | undefined
    mutate: () => Promise<unknown>
  },
  liveWorktree: string | undefined
): PwCodeWorktreeRef | undefined {
  const { data, mutate } = worktree
  // The read itself asks the machine as the session opens, so only a move is read again for.
  const followed = useRef(liveWorktree)
  useEffect(() => {
    if (followed.current !== liveWorktree) {
      followed.current = liveWorktree
      void mutate()
    }
  }, [liveWorktree, mutate])
  return data?.root
    ? { root: data.root, refresh: () => void mutate() }
    : undefined
}
