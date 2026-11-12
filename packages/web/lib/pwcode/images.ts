const SESSION_IMAGES = '/api/agents/machines/'

const GITHUB_ASSET_PATH =
  /^\/user-attachments\/assets\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/

/** The full-size image a session's transcript names by ref. */
export function sessionImageUrl(
  machine: string,
  session: string,
  ref: string
): string {
  return `${SESSION_IMAGES}${encodeURIComponent(machine)}/sessions/${encodeURIComponent(session)}/images/${encodeURIComponent(ref)}`
}

export function isSessionImageUrl(url: string): boolean {
  return url.startsWith(SESSION_IMAGES) && url.includes('/images/')
}

/** The asset id of a file attached on GitHub, which a private repository shows only to its members. */
export function githubAttachmentAsset(src: string): string | undefined {
  if (!URL.canParse(src)) {
    return undefined
  }
  const url = new URL(src)
  if (url.protocol !== 'https:' || url.hostname !== 'github.com') {
    return undefined
  }
  return GITHUB_ASSET_PATH.exec(url.pathname)?.[1]
}

/** A GitHub attachment as the session's machine reads it from a pull request the session opened. */
export function sessionGitHubImageUrl(
  machine: string,
  session: string,
  asset: string
): string {
  return `${SESSION_IMAGES}${encodeURIComponent(machine)}/sessions/${encodeURIComponent(session)}/github-images/${encodeURIComponent(asset)}`
}
