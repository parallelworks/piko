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

export const lastSocket = () =>
  FakeSocket.all[FakeSocket.all.length - 1] as FakeSocket

/** Opens a FakeSocket where the host would open a WebSocket to `path`. */
export const openFakeSocket = (path: string) =>
  new FakeSocket(path) as unknown as WebSocket
