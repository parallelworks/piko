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
  /** The tabs that piko opened for the session, which /clear closes. */
  readonly opened: readonly number[]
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
      opened: previous?.opened ?? [],
      ...(msg.chatUrl === undefined ? {} : { chatUrl: msg.chatUrl }),
      ...(previous?.groupId === undefined ? {} : { groupId: previous.groupId }),
    })
    return previous?.state
  }

  setGroup(id: string, groupId: number): void {
    const session = this.#byId.get(id)
    if (session) {
      this.#put({ ...session, groupId })
    }
  }

  addOpened(id: string, tabId: number): void {
    const session = this.#byId.get(id)
    if (session && !session.opened.includes(tabId)) {
      this.#put({ ...session, opened: [...session.opened, tabId] })
    }
  }

  forgetGroup(groupId: number): void {
    const session = this.byGroup(groupId)
    if (session) {
      const { groupId: _, ...rest } = session
      this.#put(rest)
    }
  }

  /** Marks the matching sessions stopped, and returns them as they were. */
  stop(match: (s: Session) => boolean): Session[] {
    const stopping = this.all().filter(s => s.state !== 'stopped' && match(s))
    for (const session of stopping) {
      this.#put({ ...session, state: 'stopped' })
    }
    return stopping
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
