import type { SessionMessage, SessionState } from './protocol'

export interface Session {
  readonly id: string
  /** The piko connection that last spoke for the session. */
  readonly client: number
  readonly name: string
  readonly state: SessionState
  readonly chatUrl?: string
  readonly blockedSites: readonly string[]
  readonly groupId?: number
  readonly windowId?: number
}

const storageKey = 'sessions'

/**
 * The sessions using this browser. They persist in session storage, so a
 * restarted service worker still knows each session's tab group.
 */
export class Sessions {
  #byId = new Map<string, Session>()

  async load(): Promise<void> {
    const stored = await chrome.storage.session.get(storageKey)
    for (const session of (stored[storageKey] ?? []) as Session[]) {
      this.#byId.set(session.id, session)
    }
  }

  get(id: string): Session | undefined {
    return this.#byId.get(id)
  }

  all(): Session[] {
    return [...this.#byId.values()]
  }

  byGroup(groupId: number): Session | undefined {
    return this.all().find(s => s.groupId === groupId)
  }

  /** Returns the previous state, if the session was known. */
  apply(msg: SessionMessage): SessionState | undefined {
    const previous = this.#byId.get(msg.session)
    this.#put({
      id: msg.session,
      client: msg.client,
      name: msg.name,
      state: msg.state,
      blockedSites: msg.blockedSites ?? [],
      ...(msg.chatUrl === undefined ? {} : { chatUrl: msg.chatUrl }),
      ...(previous?.groupId === undefined
        ? {}
        : { groupId: previous.groupId, windowId: previous.windowId! }),
    })
    return previous?.state
  }

  /** A tool call can arrive before its session's first message. */
  ensure(id: string, client: number): Session {
    const known = this.#byId.get(id)
    if (known) {
      if (known.client !== client) {
        this.#put({ ...known, client })
      }
      return this.#byId.get(id)!
    }
    const session: Session = {
      id,
      client,
      name: 'piko',
      state: 'working',
      blockedSites: [],
    }
    this.#put(session)
    return session
  }

  setGroup(id: string, groupId: number, windowId: number): void {
    const session = this.#byId.get(id)
    if (session) {
      this.#put({ ...session, groupId, windowId })
    }
  }

  forgetGroup(groupId: number): void {
    const session = this.byGroup(groupId)
    if (session) {
      const { groupId: _, windowId: __, ...rest } = session
      this.#put(rest)
    }
  }

  /** Marks every session of a disconnected piko stopped. */
  stopClient(client: number): Session[] {
    const stopped = this.all().filter(s => s.client === client)
    for (const session of stopped) {
      this.#put({ ...session, state: 'stopped' })
    }
    return stopped
  }

  remove(id: string): void {
    this.#byId.delete(id)
    this.#save()
  }

  #put(session: Session): void {
    this.#byId.set(session.id, session)
    this.#save()
  }

  #save(): void {
    void chrome.storage.session.set({ [storageKey]: this.all() })
  }
}
