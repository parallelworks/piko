import { type ChildProcess, spawn } from 'node:child_process'
import { once } from 'node:events'
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { createServer as createHttpServer, type Server } from 'node:http'
import {
  type AddressInfo,
  createServer,
  type Server as NetServer,
  type Socket,
} from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import type { Readable, Writable } from 'node:stream'

// The built extension in a headless browser, with the stub helper in place of
// piko's. The test plays piko on the stub's socket and checks the browser over
// the DevTools pipe.

const { CHROME_PATH, CI } = process.env
const chromePath =
  CHROME_PATH ??
  (process.platform === 'darwin'
    ? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
    : '/usr/bin/google-chrome')
const extensionId = 'afgojbiopafdclcbddngejidjipcdnko'
const dist = resolve(import.meta.dirname, '../dist')
const stub = resolve(import.meta.dirname, 'stub-helper.mjs')

interface Message {
  type: string
  id?: string
  client?: number
  session?: string
  result?: unknown
  error?: string
}

/** piko's side of the stub helper, in native messaging frames. */
class Piko {
  #buffer = Buffer.alloc(0)
  #messages: Message[] = []
  #waiting: (() => void)[] = []

  constructor(private readonly socket: Socket) {
    socket.on('data', (chunk: Buffer) => {
      this.#buffer = Buffer.concat([this.#buffer, chunk])
      while (this.#buffer.length >= 4) {
        const end = 4 + this.#buffer.readUInt32LE(0)
        if (this.#buffer.length < end) {
          break
        }
        this.#messages.push(
          JSON.parse(this.#buffer.subarray(4, end).toString())
        )
        this.#buffer = this.#buffer.subarray(end)
      }
      for (const wake of this.#waiting.splice(0)) {
        wake()
      }
    })
  }

  send(msg: object): void {
    const body = Buffer.from(JSON.stringify(msg))
    const head = Buffer.alloc(4)
    head.writeUInt32LE(body.length)
    this.socket.write(Buffer.concat([head, body]))
  }

  /** Takes the first message that matches, waiting for it if need be. */
  async next(match: (m: Message) => boolean): Promise<Message> {
    for (;;) {
      const i = this.#messages.findIndex(match)
      if (i >= 0) {
        return this.#messages.splice(i, 1)[0]!
      }
      await new Promise<void>(wake => this.#waiting.push(wake))
    }
  }

  async tool(
    session: string,
    id: string,
    tool: string,
    input: object = {}
  ): Promise<Message> {
    this.send({ type: 'tool_use', client: 1, id, session, tool, input })
    return this.next(m => m.type === 'tool_result' && m.id === id)
  }

  close(): void {
    this.socket.destroy()
  }

  /** Sends the session's state, with rules that deny `localhost`. */
  session(session: string, state: string): void {
    this.send({
      type: 'session',
      client: 1,
      session,
      name: session,
      state,
      blockedSites: ['localhost'],
    })
  }
}

interface Reply {
  id: number
  result?: unknown
  error?: unknown
}

interface Target {
  targetId: string
  type: string
  url: string
}

/** The browser's DevTools pipe: JSON messages, each ended by a NUL. */
class DevTools {
  #id = 0
  #pending = new Map<number, (reply: Reply) => void>()
  #buffer = ''

  constructor(
    private readonly input: Writable,
    output: Readable
  ) {
    output.on('data', (chunk: Buffer) => {
      this.#buffer += chunk.toString()
      let end = this.#buffer.indexOf('\0')
      while (end >= 0) {
        const reply: Reply = JSON.parse(this.#buffer.slice(0, end))
        this.#buffer = this.#buffer.slice(end + 1)
        this.#pending.get(reply.id)?.(reply)
        this.#pending.delete(reply.id)
        end = this.#buffer.indexOf('\0')
      }
    })
  }

  send<T>(method: string, params: object = {}, sessionId?: string): Promise<T> {
    const id = ++this.#id
    this.input.write(`${JSON.stringify({ id, method, params, sessionId })}\0`)
    return new Promise((resolve, reject) => {
      this.#pending.set(id, reply =>
        reply.error
          ? reject(new Error(`${method}: ${JSON.stringify(reply.error)}`))
          : resolve(reply.result as T)
      )
    })
  }

  async attach(match: (t: Target) => boolean): Promise<string> {
    const { targetInfos } = await this.send<{ targetInfos: Target[] }>(
      'Target.getTargets'
    )
    const target = targetInfos.find(match)
    if (!target) {
      throw new Error('The browser has no such target yet.')
    }
    const { sessionId } = await this.send<{ sessionId: string }>(
      'Target.attachToTarget',
      { targetId: target.targetId, flatten: true }
    )
    return sessionId
  }

  async evaluate<T>(sessionId: string, expression: string): Promise<T> {
    const r = await this.send<{
      result: { value: T }
      exceptionDetails?: unknown
    }>(
      'Runtime.evaluate',
      { expression, awaitPromise: true, returnByValue: true },
      sessionId
    )
    if (r.exceptionDetails) {
      throw new Error(JSON.stringify(r.exceptionDetails))
    }
    return r.result.value
  }
}

interface DomNode {
  nodeName: string
  backendNodeId: number
  attributes?: string[]
  children?: DomNode[]
  shadowRoots?: DomNode[]
}

const pages: Record<string, string> = {
  '/index.html': '<!doctype html><title>Test page</title><p>test</p>',
  '/page2.html': '<!doctype html><title>Page two</title><p>two</p>',
}

describe.skipIf(!CI && !existsSync(chromePath))(
  'the extension in a browser',
  { timeout: 30_000 },
  () => {
    let dir: string
    let chrome: ChildProcess
    let web: Server
    let helper: NetServer
    let site: string
    let port: number
    let piko: Piko
    let devtools: DevTools
    let worker: string
    const waitLong = { timeout: 10_000, interval: 100 }
    const denied = "piko's rules deny this site, so the browser didn't load it."
    const inWorker = <T>(expression: string) =>
      devtools.evaluate<T>(worker, expression)
    const groupTabs = () =>
      inWorker<{ id: number; url: string }[]>(
        'chrome.tabs.query({}).then(t => t.filter(x => x.groupId >= 0).map(x => ({id: x.id, url: x.url})))'
      )
    const debuggedTabs = () =>
      inWorker<string[]>(
        "chrome.debugger.getTargets().then(t => t.filter(x => x.attached && x.type === 'page').map(x => x.url))"
      )
    const groupTitles = () =>
      inWorker<string[]>(
        'chrome.tabGroups.query({}).then(g => g.map(x => x.title))'
      )

    beforeAll(async () => {
      dir = mkdtempSync(join(tmpdir(), 'piko-ext-'))
      const profile = join(dir, 'profile')
      mkdirSync(join(profile, 'NativeMessagingHosts'), { recursive: true })
      writeFileSync(
        join(profile, 'NativeMessagingHosts', 'com.parallelworks.piko.json'),
        JSON.stringify({
          name: 'com.parallelworks.piko',
          description: 'stub helper',
          path: stub,
          type: 'stdio',
          allowed_origins: [`chrome-extension://${extensionId}/`],
        })
      )

      web = createHttpServer((req, res) => {
        if (req.url === '/to-denied') {
          res.writeHead(302, {
            location: `http://localhost:${port}/page2.html`,
          })
          res.end()
          return
        }
        const page = pages[req.url ?? '']
        res.writeHead(page ? 200 : 404, { 'content-type': 'text/html' })
        res.end(page ?? '')
      })
      web.listen(0, '127.0.0.1')
      await once(web, 'listening')
      port = (web.address() as AddressInfo).port
      site = `http://127.0.0.1:${port}`

      const socketPath = join(dir, 'helper.sock')
      helper = createServer()
      const connected = once(helper, 'connection')
      helper.listen(socketPath)
      await once(helper, 'listening')

      chrome = spawn(
        chromePath,
        [
          `--user-data-dir=${profile}`,
          '--headless=new',
          '--remote-debugging-pipe',
          '--enable-unsafe-extension-debugging',
          '--no-first-run',
          '--no-default-browser-check',
          // Ubuntu runners on GitHub don't allow the sandbox's namespaces.
          ...(CI ? ['--no-sandbox'] : []),
          'about:blank',
        ],
        {
          stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe'],
          env: { ...process.env, PIKO_STUB_SOCKET: socketPath },
        }
      )
      devtools = new DevTools(
        chrome.stdio[3] as Writable,
        chrome.stdio[4] as Readable
      )
      await devtools.send('Extensions.loadUnpacked', { path: dist })

      const [socket] = (await connected) as [Socket]
      piko = new Piko(socket)
      piko.send({ type: 'helper', version: 'test' })
      worker = await vi.waitFor(
        () =>
          devtools.attach(
            t =>
              t.type === 'service_worker' &&
              t.url.startsWith(`chrome-extension://${extensionId}/`)
          ),
        waitLong
      )
    }, 60_000)

    afterAll(async () => {
      if (chrome?.exitCode === null) {
        chrome.kill()
        await once(chrome, 'exit')
      }
      helper?.close()
      web?.close()
      // The browser's helper processes can still write to the profile after it exits.
      rmSync(dir, { recursive: true, force: true, maxRetries: 5 })
    })

    it('says hello once the helper runs', async () => {
      expect(await piko.next(m => m.type === 'hello')).toEqual({
        type: 'hello',
        protocol: 1,
        extension: '0.1.0',
        browser: expect.any(String),
        os: expect.any(String),
      })
    })

    it("opens one window and group for a session's parallel first calls", async () => {
      piko.session('s1', 'working')
      const [a, b] = await Promise.all([
        piko.tool('s1', '1a', 'BrowserTabs'),
        piko.tool('s1', '1b', 'BrowserTabs'),
      ])
      expect(a.result).toEqual([
        expect.objectContaining({ url: 'chrome://newtab/' }),
      ])
      expect(b.result).toEqual(a.result)
      expect(await groupTitles()).toEqual(['s1 · working'])
    })

    it('opens a page in the group with the debugger attached', async () => {
      const result = await piko.tool('s1', '2', 'BrowserOpen', {
        url: `${site}/index.html`,
      })
      expect(result.result).toMatchObject({
        title: 'Test page',
        url: `${site}/index.html`,
      })
      expect((await groupTabs()).map(t => t.url)).toEqual([
        `${site}/index.html`,
      ])
      expect(await debuggedTabs()).toEqual([`${site}/index.html`])
    })

    it("sends Stop on the page's indicator to piko", async () => {
      const page = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/index.html`
      )
      // Stop shows once the indicator has the session's state.
      const [x, y] = await vi.waitFor(async () => {
        const { root } = await devtools.send<{ root: DomNode }>(
          'DOM.getDocument',
          { depth: -1, pierce: true },
          page
        )
        const stop = findNode(root, isStopButton)
        expect(stop).toBeDefined()
        const { quads } = await devtools.send<{ quads: number[][] }>(
          'DOM.getContentQuads',
          { backendNodeId: stop!.backendNodeId },
          page
        )
        expect(quads).not.toEqual([])
        return center(quads[0]!)
      }, waitLong)
      for (const type of ['mouseMoved', 'mousePressed', 'mouseReleased']) {
        await devtools.send(
          'Input.dispatchMouseEvent',
          { type, x, y, button: 'left', clickCount: 1 },
          page
        )
      }
      expect(await piko.next(m => m.type === 'stop')).toEqual({
        type: 'stop',
        client: 1,
        session: 's1',
      })
    })

    it('retitles the group and notifies when the session needs input', async () => {
      piko.session('s1', 'needs_input')
      await vi.waitFor(
        async () => expect(await groupTitles()).toEqual(['s1 · needs input']),
        waitLong
      )
      expect(await inWorker('chrome.notifications.getAll()')).toHaveProperty([
        'session:s1',
      ])
    })

    it("doesn't keep a denied site that a session's page opens in a new tab", async () => {
      const page = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/index.html`
      )
      await devtools.send(
        'Runtime.evaluate',
        {
          expression: `void window.open('http://localhost:${port}/page2.html')`,
          userGesture: true,
        },
        page
      )
      const opened = await vi.waitFor(async () => {
        const [tab] = await inWorker<{ id: number; groupId: number }[]>(
          'chrome.tabs.query({}).then(t => t.filter(x => x.openerTabId !== undefined && x.groupId >= 0).map(x => ({id: x.id, groupId: x.groupId})))'
        )
        expect(tab).toBeDefined()
        return tab!
      }, waitLong)
      // The rules block the page if they cover the tab in time, and otherwise
      // the extension sends the tab away once the page commits.
      await vi.waitFor(async () => {
        const frame = await inWorker<{ url: string; errorOccurred: boolean }>(
          `chrome.webNavigation.getFrame({tabId: ${opened.id}, frameId: 0})`
        )
        expect(
          frame.url === 'about:blank' || frame.errorOccurred,
          JSON.stringify(frame)
        ).toBe(true)
      }, waitLong)
      await inWorker(`chrome.tabs.remove(${opened.id}).then(() => true)`)
    })

    it("doesn't load a site piko denies in the session's tabs", async () => {
      const result = await piko.tool('s1', '3', 'BrowserOpen', {
        url: `http://localhost:${port}/page2.html`,
      })
      expect(result.error).toBe(denied)
      const page = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/index.html`
      )
      expect(
        await devtools.send(
          'Page.navigate',
          { url: `http://localhost:${port}/page2.html` },
          page
        )
      ).toMatchObject({ errorText: 'net::ERR_BLOCKED_BY_CLIENT' })
      expect(
        await inWorker(
          `fetch('http://localhost:${port}/page2.html').then(r => r.status)`
        )
      ).toBe(200)
    })

    it("keeps the session's tabs off the browser's own pages", async () => {
      const [tab] = await groupTabs()
      await inWorker(
        `chrome.tabs.update(${tab!.id}, {url: 'chrome://settings/'}).then(() => true)`
      )
      await vi.waitFor(
        async () =>
          expect(
            await inWorker(`chrome.tabs.get(${tab!.id}).then(t => t.url)`)
          ).toBe('about:blank'),
        waitLong
      )
    })

    it("closes the session's tabs on /clear", async () => {
      expect(await groupTabs()).not.toEqual([])
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's1',
        reason: 'clear',
      })
      await vi.waitFor(
        async () => expect(await groupTabs()).toEqual([]),
        waitLong
      )
    })

    it("doesn't follow a session's first page into a denied site", async () => {
      piko.session('s2', 'working')
      const result = await piko.tool('s2', '4', 'BrowserOpen', {
        url: `${site}/to-denied`,
      })
      expect(result.error).toBe(denied)
    })

    it('hands pages back without the debugger when piko leaves', async () => {
      await piko.tool('s2', '5', 'BrowserOpen', { url: `${site}/index.html` })
      expect(await debuggedTabs()).toEqual([`${site}/index.html`])
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's2',
        reason: 'leave',
      })
      await vi.waitFor(
        async () => expect(await groupTitles()).toEqual([]),
        waitLong
      )
      expect(await debuggedTabs()).toEqual([])
      expect(
        await inWorker(
          `chrome.tabs.query({}).then(t => t.filter(x => x.url === '${site}/index.html').length)`
        )
      ).toBe(1)
    })

    it("refuses a tool call for a session piko hasn't described", async () => {
      const result = await piko.tool('s3', '6', 'BrowserTabs')
      expect(result.error).toBe(
        'piko sent no state for session s3 before its tool call.'
      )
      expect(await groupTitles()).toEqual([])
    })

    it("says which tools this version doesn't run", async () => {
      piko.session('s3', 'working')
      const result = await piko.tool('s3', '7', 'BrowserNavigate', {
        url: `${site}/index.html`,
      })
      expect(result.error).toBe(
        "This version of the extension doesn't run BrowserNavigate. Update the extension."
      )
    })

    it('stops every session and lets go of its tabs when the helper exits', async () => {
      await piko.tool('s3', '8', 'BrowserOpen', { url: `${site}/index.html` })
      expect(await debuggedTabs()).toEqual([`${site}/index.html`])
      piko.close()
      await vi.waitFor(
        async () => expect(await groupTitles()).toEqual(['s3 · stopped']),
        waitLong
      )
      expect(await debuggedTabs()).toEqual([])
    })
  }
)

function isStopButton(n: DomNode): boolean {
  const classAt = n.attributes?.indexOf('class') ?? -1
  return (
    n.nodeName === 'BUTTON' &&
    classAt >= 0 &&
    n.attributes?.[classAt + 1] === 'stop'
  )
}

function findNode(
  node: DomNode,
  match: (n: DomNode) => boolean
): DomNode | undefined {
  if (match(node)) {
    return node
  }
  for (const child of [...(node.children ?? []), ...(node.shadowRoots ?? [])]) {
    const found = findNode(child, match)
    if (found) {
      return found
    }
  }
  return undefined
}

function center(quad: number[]): [number, number] {
  const sum = (offset: number) =>
    quad.filter((_, i) => i % 2 === offset).reduce((a, b) => a + b, 0)
  return [sum(0) / 4, sum(1) / 4]
}
