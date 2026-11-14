import {
  type LabeledPullRequest,
  labeledPullRequests,
  orderPullRequests,
  type PullRequestStateOf,
  pullRequestFoldGroups,
  pullRequestStateOf,
} from './pullRequestList'
import type { PwCodeAddedDirectory, PwCodeAllowedDirectory } from './types'

/** What a session's context shows besides its working directory and goal. */
export interface PwCodeContextRow {
  /** The directories added to the session. */
  added: PwCodeAddedDirectory[]
  /** The directories approvals opened for the session. */
  allowed: PwCodeAllowedDirectory[]
  /** In `orderPullRequests` order. */
  pullRequests: LabeledPullRequest[]
  stateOf: PullRequestStateOf
  /** For each of `pullRequests`, whether it folds into the merged-or-closed count. */
  foldGroups: boolean[]
}

/** A session's context from its detail and the states read for its pull
 *  requests, which come from the URLs `labeledPullRequests` keeps. */
export function sessionContextRow({
  added,
  allowed,
  pullRequests,
  states,
}: {
  added: PwCodeAddedDirectory[] | null | undefined
  allowed: PwCodeAllowedDirectory[] | null | undefined
  pullRequests: readonly string[] | null | undefined
  states: readonly { url: string; state?: string | undefined }[] | undefined
}): PwCodeContextRow {
  const stateOf = pullRequestStateOf(states)
  const ordered = orderPullRequests(labeledPullRequests(pullRequests), stateOf)
  return {
    added: added ?? [],
    allowed: allowed ?? [],
    pullRequests: ordered,
    stateOf,
    foldGroups: pullRequestFoldGroups(ordered, stateOf),
  }
}
