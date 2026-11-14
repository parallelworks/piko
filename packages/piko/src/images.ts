import type { PwCodeTranslator } from './messages'

const SESSION_IMAGES = '/api/code/machines/'

// Read from the text rather than a URL object: React Native's URL neither
// rejects what isn't one nor folds the host's case.
const GITHUB_ORIGIN = /^https:\/\/github\.com(?::443)?(?=[/?#]|$)/i
// Only what a URL parser also strips: trim() takes Unicode spaces too, which
// leave a browser reading the source as a path on this site.
const ENDS_SPACE = /^[\t\n\f\r ]+|[\t\n\f\r ]+$/g
const GITHUB_ASSET_PATH =
  /^\/user-attachments\/assets\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(?:[?#]|$)/

/** The full-size image a session's transcript names by ref. */
export function sessionImageUrl(
  machine: string,
  session: string,
  ref: string
): string {
  return `${SESSION_IMAGES}${encodeURIComponent(machine)}/sessions/${encodeURIComponent(session)}/images/${encodeURIComponent(ref)}`
}

/** The preview of the image `original` serves, as a transcript read with
 *  `PREVIEWS_BY_REF` leaves it to be loaded. */
export function sessionImagePreviewUrl(original: string): string {
  return `${original}?preview=true`
}

/** Asks for a session's transcript with each image that has a ref left
 *  without its preview. Previews are most of what a transcript with pictures
 *  weighs, and the page loads only the ones it draws. A machine whose pw code
 *  predates it sends every preview, which draws as before. */
export const PREVIEWS_BY_REF = 'refs'

export function isSessionImageUrl(url: string): boolean {
  return url.startsWith(SESSION_IMAGES) && url.includes('/images/')
}

/** The asset id of a file attached on GitHub, which a private repository shows only to its members. */
export function githubAttachmentAsset(src: string): string | undefined {
  const url = src.replace(ENDS_SPACE, '')
  const origin = GITHUB_ORIGIN.exec(url)
  if (!origin) {
    return undefined
  }
  return GITHUB_ASSET_PATH.exec(url.slice(origin[0].length))?.[1]
}

/** A GitHub attachment as the session's machine reads it from a pull request the session opened. */
export function sessionGitHubImageUrl(
  machine: string,
  session: string,
  asset: string
): string {
  return `${SESSION_IMAGES}${encodeURIComponent(machine)}/sessions/${encodeURIComponent(session)}/github-images/${encodeURIComponent(asset)}`
}

/** Where a markdown image that is a GitHub attachment loads from, in order,
 *  and what it links to once none of them loads. */
export interface PwCodeMarkdownImage {
  sources: string[]
  link: string
}

/** A private repository's GitHub attachment loads only through the session's
 *  machine, so that comes first, then GitHub itself. Null for any other image,
 *  which loads as it is. */
export function markdownImageSources(
  src: string,
  session?: { machine: string; sessionId: string } | undefined
): PwCodeMarkdownImage | null {
  const asset = githubAttachmentAsset(src)
  if (!asset) {
    return null
  }
  return {
    sources: session
      ? [sessionGitHubImageUrl(session.machine, session.sessionId, asset), src]
      : [src],
    link: src,
  }
}

/** The link a GitHub attachment becomes once none of its sources loads: its
 *  alt text, or the word for an image when it has none. */
export function markdownImageLink(
  alt: string | undefined,
  t: PwCodeTranslator<'agentTranscript'>
): { name: string; title: string } {
  const name = alt || t('markdownImage.untitled')
  return { name, title: t('markdownImage.open', { name }) }
}
