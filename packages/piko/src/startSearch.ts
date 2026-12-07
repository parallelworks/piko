/** What a start page's address asks for: a session to open, named by the
 *  link pw code's /rc prints, or a chat to hand to a new session. */
export interface PwCodeStartSearch {
  session?: string | undefined
  fromChat?: string | undefined
}

/** The start page's parameters from its parsed query; any that is not a
 *  single string is left out. */
export function startSearch(
  search: Record<string, unknown>
): PwCodeStartSearch {
  const text = (value: unknown) =>
    typeof value === 'string' ? value : undefined
  return {
    session: text(search['session']),
    fromChat: text(search['fromChat']),
  }
}
