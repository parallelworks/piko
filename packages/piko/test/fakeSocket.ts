export class FakeSocket extends EventTarget {
  static readonly OPEN = 1
  static all: FakeSocket[] = []
  readonly OPEN = FakeSocket.OPEN
  closed = false
  readyState = 0
  constructor(readonly url: string) {
    super()
    FakeSocket.all.push(this)
  }
  close() {
    if (!this.closed) {
      this.closed = true
      this.readyState = 3
      this.dispatchEvent(new Event('close'))
    }
  }
  open() {
    this.readyState = FakeSocket.OPEN
    this.dispatchEvent(new Event('open'))
  }
  message(data: unknown) {
    this.dispatchEvent(new MessageEvent('message', { data }))
  }
}

const forListing = (socket: FakeSocket) =>
  /\/ws\/code\/sessions(\?|$)/.test(socket.url)

/** The sockets opened for the sessions listing, which a page holds one of beside its session's feed. */
export const listingSockets = () => FakeSocket.all.filter(forListing)

/** Every other socket opened: the feeds of sessions. */
export const feedSockets = () => FakeSocket.all.filter(s => !forListing(s))

/** The last socket opened that is not the listing's. */
export const lastSocket = () => feedSockets().at(-1) as FakeSocket

/** Opens a FakeSocket where the host would open a WebSocket to `path`. */
export const openFakeSocket = (path: string) =>
  new FakeSocket(path) as unknown as WebSocket
