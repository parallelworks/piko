const pullRequestUrl =
  /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/pull\/(\d+)$/

// A GitLab project sits under any depth of groups, on gitlab.com or a server of the organization's own.
const mergeRequestUrl =
  /^https?:\/\/[a-zA-Z0-9][\w.-]*(?::\d+)?\/([\w.-]+(?:\/[\w.-]+)+)\/-\/merge_requests\/(\d+)$/

/** owner/repo#number, or group/project!number for a GitLab merge request; null for anything but a plain URL of one. */
export function pullRequestLabel(url: string | undefined): string | null {
  const pr = url?.match(pullRequestUrl)
  if (pr) {
    return `${pr[1]}#${pr[2]}`
  }
  const mr = url?.match(mergeRequestUrl)
  return mr ? `${mr[1]}!${mr[2]}` : null
}

const pastedPullRequestUrl =
  /^(?:https?:\/\/)?(?:www\.)?github\.com\/([\w.-]+\/[\w.-]+)\/pull\/(\d+)(?:[/?#]\S*)?$/i

const pastedMergeRequestUrl =
  /^(?:https?:\/\/)?[a-z0-9][\w.-]*(?::\d+)?\/([\w.-]+(?:\/[\w.-]+)+)\/-\/merge_requests\/(\d+)(?:[/?#]\S*)?$/i

/** The `pullRequestLabel` of a pull or merge request link as copied, even one to a comment. */
export function pastedPullRequestLabel(text: string): string | null {
  const pasted = text.trim()
  const pr = pasted.match(pastedPullRequestUrl)
  if (pr) {
    return `${pr[1]}#${pr[2]}`
  }
  const mr = pasted.match(pastedMergeRequestUrl)
  return mr ? `${mr[1]}!${mr[2]}` : null
}

/** repo#number, or project!number, from the `pullRequestLabel`. */
export function pullRequestShortLabel(pr: string): string {
  return pr.slice(pr.lastIndexOf('/') + 1)
}

/** What the forge of a `pullRequestLabel` calls it: GitLab writes a merge request with `!`. */
export function pullRequestKind(pr: string): 'pullRequest' | 'mergeRequest' {
  return pr.includes('!') ? 'mergeRequest' : 'pullRequest'
}
