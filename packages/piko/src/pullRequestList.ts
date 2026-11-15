import type { PwCodeTranslator } from './messages'
import { pullRequestKind, pullRequestLabel } from './pullRequest'

export type PullRequestState = 'open' | 'draft' | 'merged' | 'closed'

const stateOrder: Record<PullRequestState, number> = {
  draft: 0,
  open: 1,
  merged: 2,
  closed: 3,
}

export function isPullRequestState(
  state: string | undefined
): state is PullRequestState {
  return state !== undefined && Object.hasOwn(stateOrder, state)
}

/** A pull or merge request's link and its `pullRequestLabel`. */
export type LabeledPullRequest = { url: string; pr: string }

/** The URLs that are plain GitHub pull requests or GitLab merge requests, each with its `pullRequestLabel`. */
export function labeledPullRequests(
  urls: readonly string[] | null | undefined
): LabeledPullRequest[] {
  return (urls ?? []).flatMap(url => {
    const pr = pullRequestLabel(url)
    return pr ? [{ url, pr }] : []
  })
}

/** A pull request's state by its URL; undefined until one is read. */
export type PullRequestStateOf = (url: string) => string | undefined

/** Reads a state from a session's pull request reads, or from the
 *  `pullRequestStates` a listed session carries. */
export function pullRequestStateOf(
  states:
    | readonly { url: string; state?: string | undefined }[]
    | Readonly<Record<string, string>>
    | null
    | undefined
): PullRequestStateOf {
  if (Array.isArray(states)) {
    return url => states.find(s => s.url === url)?.state
  }
  const byUrl = states as Readonly<Record<string, string>> | null | undefined
  return url => byUrl?.[url]
}

const stateRank = (state: string | undefined) =>
  isPullRequestState(state) ? stateOrder[state] : stateOrder.open

/** Drafts, then open, merged and closed pull requests, the newest first within each; one whose state is unknown counts as open. */
export function orderPullRequests(
  pullRequests: readonly LabeledPullRequest[],
  stateOf: PullRequestStateOf
): LabeledPullRequest[] {
  return pullRequests
    .map((pr, i) => ({ pr, i, rank: stateRank(stateOf(pr.url)) }))
    .sort((a, b) => a.rank - b.rank || b.i - a.i)
    .map(({ pr }) => pr)
}

const isDone = (state: string | undefined) =>
  state === 'merged' || state === 'closed'

/** Whether each pull request folds into the merged-or-closed count rather than the open one. */
export function pullRequestFoldGroups(
  ordered: readonly LabeledPullRequest[],
  stateOf: PullRequestStateOf
): boolean[] {
  return ordered.map(({ url }) => isDone(stateOf(url)))
}

/** Once a listed session's row has this many merged and closed pull requests to fold, they fold into their count even when they fit. */
export const FOLD_DONE_PULL_REQUESTS_FROM = 2

/** How many of `ordered` fold whether or not they fit: its merged and closed ones, which come last, once there are `from` of them to fold; the first stays when every one is merged or closed. */
export function donePullRequestsToFold(
  ordered: readonly LabeledPullRequest[],
  stateOf: PullRequestStateOf,
  from = FOLD_DONE_PULL_REQUESTS_FROM
): number {
  const done = ordered.filter(({ url }) => isDone(stateOf(url))).length
  const foldable = done === ordered.length ? done - 1 : done
  return foldable >= from ? foldable : 0
}

/** Folded pull requests count apart while open or draft and once merged or closed; `all` counts every one, for a line with room for nothing else. */
export type PullRequestFoldGroup = 'open' | 'done' | 'all'

export type PullRequestFold = {
  shown: LabeledPullRequest[]
  groups: {
    group: Exclude<PullRequestFoldGroup, 'all'>
    pullRequests: LabeledPullRequest[]
  }[]
}

/** `ordered` but its last `folded`, which fold into an open count and a merged-or-closed one; a group with none is left out. */
export function foldPullRequests(
  ordered: readonly LabeledPullRequest[],
  folded: number,
  stateOf: PullRequestStateOf
): PullRequestFold {
  const rest = ordered.slice(ordered.length - folded)
  const groups: PullRequestFold['groups'] = [
    {
      group: 'open',
      pullRequests: rest.filter(({ url }) => !isDone(stateOf(url))),
    },
    {
      group: 'done',
      pullRequests: rest.filter(({ url }) => isDone(stateOf(url))),
    },
  ]
  return {
    shown: ordered.slice(0, ordered.length - folded),
    groups: groups.filter(({ pullRequests }) => pullRequests.length > 0),
  }
}

const groupPrecedence: PullRequestState[] = [
  'open',
  'draft',
  'merged',
  'closed',
]

/** The state a folded group shows: open over draft, and merged over closed. */
export function pullRequestGroupState(
  group: readonly LabeledPullRequest[],
  stateOf: PullRequestStateOf
): PullRequestState | undefined {
  const states = new Set(group.map(({ url }) => stateOf(url)))
  return groupPrecedence.find(state => states.has(state))
}

/** Whether each pull request's state differs from the one before it, where a list marks the change. */
export function pullRequestStateBreaks(
  pullRequests: readonly LabeledPullRequest[],
  stateOf: PullRequestStateOf
): boolean[] {
  return pullRequests.map(
    ({ url }, i) =>
      i > 0 &&
      stateRank(stateOf(url)) !==
        stateRank(stateOf(pullRequests[i - 1]?.url ?? ''))
  )
}

/** The tone a pull request's state shows in, as the forges color them: `done`
 *  is their purple for merged work. */
export type PullRequestTone = 'success' | 'muted' | 'done' | 'error'

const stateTones: Record<PullRequestState, PullRequestTone> = {
  open: 'success',
  draft: 'muted',
  merged: 'done',
  closed: 'error',
}

export function pullRequestTone(state: PullRequestState): PullRequestTone {
  return stateTones[state]
}

type Translate = PwCodeTranslator<'agents'>

function stateTitle(t: Translate, pr: string, state: string | undefined) {
  const values = { pr, kind: pullRequestKind(pr) }
  switch (state) {
    case 'open':
      return t('detail.pullRequestOpen', values)
    case 'draft':
      return t('detail.pullRequestDraft', values)
    case 'merged':
      return t('detail.pullRequestMerged', values)
    case 'closed':
      return t('detail.pullRequestClosed', values)
    default:
      return t('detail.pullRequest', values)
  }
}

function groupTitle(t: Translate, group: PullRequestFoldGroup, count: number) {
  switch (group) {
    case 'open':
      return t('detail.pullRequestsMoreOpenTitle', { count })
    case 'done':
      return t('detail.pullRequestsMoreDoneTitle', { count })
    case 'all':
      return t('detail.pullRequestsMoreAllTitle', { count })
  }
}

function groupLabel(
  t: Translate,
  group: Exclude<PullRequestFoldGroup, 'all'>,
  count: number
) {
  switch (group) {
    case 'open':
      return t('detail.pullRequestsShowMoreOpen', { count })
    case 'done':
      return t('detail.pullRequestsShowMoreDone', { count })
  }
}

export interface PullRequestWords {
  /** A pull request's tooltip, naming its state once it is known. */
  title: (pr: string, state: string | undefined) => string
  /** A known state's name, which its icon is labeled with. */
  state: (state: PullRequestState) => string
  /** How many pull requests a count folds away. */
  more: (count: number) => string
  /** What a folded group's list is called. */
  groupTitle: (group: PullRequestFoldGroup, count: number) => string
  /** The control that lists a folded group. */
  showGroup: (
    group: Exclude<PullRequestFoldGroup, 'all'>,
    count: number
  ) => string
}

export function pullRequestWords(t: Translate): PullRequestWords {
  return {
    title: (pr, state) => stateTitle(t, pr, state),
    state: state => t(`detail.pullRequestState.${state}`),
    more: count => t('detail.pullRequestsMore', { count }),
    groupTitle: (group, count) => groupTitle(t, group, count),
    showGroup: (group, count) => groupLabel(t, group, count),
  }
}
