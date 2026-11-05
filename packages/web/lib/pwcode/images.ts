const SESSION_IMAGES = '/api/agents/machines/'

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
