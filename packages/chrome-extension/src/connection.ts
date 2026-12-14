import {
  type HelloMessage,
  type Incoming,
  type Outgoing,
  helperName,
  protocolVersion,
} from './protocol'

export type ConnectionStatus =
  | 'connecting'
  | 'connected'
  | 'no_helper'
  | 'disconnected'

export const reconnectAlarm = 'reconnect-helper'

/**
 * The browser keeps the service worker alive while the port to the helper is
 * open. After a failure the worker may stop, so only an alarm is sure to
 * reconnect; the first retry also runs sooner while the worker still runs.
 */
export function retryDelayMinutes(failures: number): number {
  return Math.min(0.5 * 2 ** Math.max(0, failures - 1), 1)
}

/** The extension's one connection to the local helper. */
export class HelperConnection {
  #port: chrome.runtime.Port | undefined
  #status: ConnectionStatus = 'disconnected'
  #failures = 0
  #helperVersion = ''

  constructor(
    private readonly onMessage: (msg: Incoming) => void,
    private readonly hello: () => Promise<
      Omit<HelloMessage, 'type' | 'protocol'>
    >,
    private readonly onClose: () => void
  ) {}

  get status(): ConnectionStatus {
    return this.#status
  }

  get helperVersion(): string {
    return this.#helperVersion
  }

  connect(): void {
    if (this.#port) {
      return
    }
    this.#status = 'connecting'
    const port = chrome.runtime.connectNative(helperName)
    this.#port = port
    port.onMessage.addListener((msg: Incoming) => {
      if (msg.type === 'helper') {
        this.#failures = 0
        this.#helperVersion = msg.version
        this.#status = 'connected'
        void this.hello().then(fields =>
          this.send({ type: 'hello', protocol: protocolVersion, ...fields })
        )
      }
      this.onMessage(msg)
    })
    port.onDisconnect.addListener(() => {
      const error = chrome.runtime.lastError?.message ?? ''
      this.#port = undefined
      this.#status = error.includes('not found') ? 'no_helper' : 'disconnected'
      this.onClose()
      this.#failures++
      void chrome.alarms.create(reconnectAlarm, {
        delayInMinutes: retryDelayMinutes(this.#failures),
      })
      if (this.#failures === 1) {
        setTimeout(() => this.connect(), 1000)
      }
    })
  }

  /** Reports whether the message went to the helper. */
  send(msg: Outgoing): boolean {
    if (!this.#port || this.#status !== 'connected') {
      return false
    }
    this.#port.postMessage(msg)
    return true
  }
}
