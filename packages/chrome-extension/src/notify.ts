import type { SessionState } from './protocol'

/** The notification a session's change of state shows, if any. */
export function stateNotice(
  state: SessionState,
  previous: SessionState | undefined
): string | undefined {
  if (state === previous) {
    return undefined
  }
  switch (state) {
    case 'needs_input':
      return 'piko needs your input'
    case 'done':
      return 'piko finished'
    default:
      return undefined
  }
}

export const sessionNotification = (sessionId: string) => `session:${sessionId}`

export async function notifyState(
  session: { id: string; name: string; state: SessionState },
  previous: SessionState | undefined
): Promise<void> {
  if (session.state === previous) {
    return
  }
  const id = sessionNotification(session.id)
  const title = stateNotice(session.state, previous)
  if (!title) {
    await chrome.notifications.clear(id)
    return
  }
  await chrome.notifications.create(id, {
    type: 'basic',
    iconUrl: chrome.runtime.getURL('icons/128.png'),
    title,
    message: session.name,
  })
}
