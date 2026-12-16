import { type ChildProcess, spawn } from 'node:child_process'
import { once } from 'node:events'
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import {
  createServer as createHttpServer,
  type Server,
  type ServerResponse,
} from 'node:http'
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
  tab?: { tabId: number; url: string; title: string }
  error?: string
  code?: string
  host?: string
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
    input: object = {},
    checked: { tabId?: number; site?: string } = {}
  ): Promise<Message> {
    this.send({
      type: 'tool_use',
      client: 1,
      id,
      session,
      tool,
      input,
      ...checked,
    })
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

function pngSize(base64: string): [number, number] {
  const png = Buffer.from(base64, 'base64')
  return [png.readUInt32BE(16), png.readUInt32BE(20)]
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
  '/read.html': `<!doctype html><title>Cart</title>
<nav>Home</nav>
<main>
  <h1>Your cart</h1>
  <p>Total: <b>$5</b></p>
  <p hidden>hidden words</p>
  <button>Buy</button>
  <label>Email <input name="email"></label>
</main>
<script>
  console.log('ready', 2)
  console.error('boom')
  fetch('/data.json?token=abc&q=1')
</script>`,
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

      const routes: Record<string, (res: ServerResponse) => void> = {
        // Never answers, so a load waits until piko cancels it.
        '/hang': () => undefined,
        '/to-file': res => res.writeHead(302, { location: '/file.txt' }).end(),
        '/file.txt': res =>
          res
            .writeHead(200, {
              'content-type': 'text/plain',
              'content-disposition': 'attachment; filename="file.txt"',
            })
            .end('file'),
        '/to-denied': res =>
          res
            .writeHead(302, { location: `http://localhost:${port}/page2.html` })
            .end(),
      }
      web = createHttpServer((req, res) => {
        const route = routes[req.url ?? '']
        if (route) {
          route(res)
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
      web?.closeAllConnections()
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

    it('lists no tabs, and opens no window, before the first page', async () => {
      piko.session('s1', 'working')
      expect((await piko.tool('s1', '1', 'BrowserTabs')).result).toEqual([])
      expect(await groupTitles()).toEqual([])
    })

    let pageTab: number
    it("opens a session's parallel first pages in one window and group, with the debugger attached", async () => {
      const [a, b] = await Promise.all([
        piko.tool(
          's1',
          '2a',
          'BrowserOpen',
          { url: `${site}/index.html` },
          { site: '127.0.0.1' }
        ),
        piko.tool(
          's1',
          '2b',
          'BrowserOpen',
          { url: `${site}/page2.html` },
          { site: '127.0.0.1' }
        ),
      ])
      expect(a.tab).toMatchObject({
        title: 'Test page',
        url: `${site}/index.html`,
      })
      expect(await groupTitles()).toEqual(['s1 · working'])
      expect((await debuggedTabs()).sort()).toEqual([
        `${site}/index.html`,
        `${site}/page2.html`,
      ])
      pageTab = a.tab!.tabId

      const closed = await piko.tool(
        's1',
        '3',
        'BrowserClose',
        {},
        { tabId: b.tab!.tabId }
      )
      expect(closed.result).toBe(`Closed tab ${b.tab!.tabId}.`)
      expect((await groupTabs()).map(t => t.url)).toEqual([
        `${site}/index.html`,
      ])
    })

    it('loads a page in a tab and goes back to the one before', async () => {
      const ahead = await piko.tool(
        's1',
        '4a',
        'BrowserNavigate',
        { url: `${site}/page2.html` },
        { tabId: pageTab, site: '127.0.0.1' }
      )
      expect(ahead.tab).toMatchObject({
        title: 'Page two',
        url: `${site}/page2.html`,
      })
      const back = await piko.tool(
        's1',
        '4b',
        'BrowserNavigate',
        { url: 'back' },
        { tabId: pageTab, site: '127.0.0.1' }
      )
      expect(back.tab).toMatchObject({
        title: 'Test page',
        url: `${site}/index.html`,
      })
    })

    it('names only the host of a site that piko did not check', async () => {
      const forward = await piko.tool(
        's1',
        '5a',
        'BrowserNavigate',
        { url: 'forward' },
        { tabId: pageTab, site: 'other.example' }
      )
      expect(forward).toMatchObject({
        code: 'site_changed',
        tabId: pageTab,
        host: '127.0.0.1',
      })
      expect(JSON.stringify(forward)).not.toContain('page2')
      const load = await piko.tool(
        's1',
        '5b',
        'BrowserNavigate',
        { url: `${site}/page2.html` },
        { tabId: pageTab, site: 'other.example' }
      )
      expect(load.error).toBe(
        'piko checked other.example, but the URL goes to 127.0.0.1.'
      )
      expect(
        await inWorker(`chrome.tabs.get(${pageTab}).then(t => t.url)`)
      ).toBe(`${site}/index.html`)
    })

    it('stops waiting for a page when piko cancels the call', async () => {
      piko.send({
        type: 'tool_use',
        client: 1,
        id: '6',
        session: 's1',
        tool: 'BrowserNavigate',
        input: { url: `${site}/hang` },
        tabId: pageTab,
        site: '127.0.0.1',
      })
      piko.send({ type: 'cancel', client: 1, id: '6' })
      expect(
        (await piko.next(m => m.type === 'tool_result' && m.id === '6')).error
      ).toBe('piko canceled the call.')
      const back = await piko.tool(
        's1',
        '6b',
        'BrowserNavigate',
        { url: `${site}/index.html` },
        { tabId: pageTab, site: '127.0.0.1' }
      )
      expect(back.tab).toMatchObject({ url: `${site}/index.html` })
    })

    it('never runs a call that piko canceled while it waited in the queue', async () => {
      const navigate = (id: string, url: string) =>
        piko.send({
          type: 'tool_use',
          client: 1,
          id,
          session: 's1',
          tool: 'BrowserNavigate',
          input: { url },
          tabId: pageTab,
          site: '127.0.0.1',
        })
      navigate('6c', `${site}/hang`)
      navigate('6d', `${site}/page2.html`)
      piko.send({ type: 'cancel', client: 1, id: '6d' })
      piko.send({ type: 'cancel', client: 1, id: '6c' })
      for (const id of ['6c', '6d']) {
        expect(
          (await piko.next(m => m.type === 'tool_result' && m.id === id)).error
        ).toBe('piko canceled the call.')
      }
      expect(
        await inWorker(`chrome.tabs.get(${pageTab}).then(t => t.url)`)
      ).not.toBe(`${site}/page2.html`)
      const back = await piko.tool(
        's1',
        '6e',
        'BrowserNavigate',
        { url: `${site}/index.html` },
        { tabId: pageTab, site: '127.0.0.1' }
      )
      expect(back.tab).toMatchObject({ url: `${site}/index.html` })
    })

    it('lists the page that a tab shows, not one that it still loads', async () => {
      await inWorker(
        `chrome.tabs.update(${pageTab}, { url: '${site}/hang' }).then(() => null)`
      )
      const tabs = await piko.tool('s1', '6f', 'BrowserTabs')
      expect(tabs.result).toContainEqual(
        expect.objectContaining({
          tabId: pageTab,
          url: `${site}/index.html`,
          title: 'Test page',
        })
      )
      await piko.tool(
        's1',
        '6g',
        'BrowserNavigate',
        { url: `${site}/index.html` },
        { tabId: pageTab, site: '127.0.0.1' }
      )
    })

    it('ends a load that a redirect turns into a download', async () => {
      const load = await piko.tool(
        's1',
        '6h',
        'BrowserNavigate',
        { url: `${site}/to-file` },
        { tabId: pageTab, site: '127.0.0.1' }
      )
      expect(load.error).toBe("The page didn't load: net::ERR_ABORTED.")
    })

    let readTab: number
    it('reads a page as elements with refs, and as text, without hidden text or the indicator', async () => {
      const opened = await piko.tool(
        's1',
        '7a',
        'BrowserOpen',
        { url: `${site}/index.html` },
        { site: '127.0.0.1' }
      )
      readTab = opened.tab!.tabId
      // The log starts when piko attaches, after the first page loads.
      await piko.tool(
        's1',
        '7b',
        'BrowserNavigate',
        { url: `${site}/read.html` },
        { tabId: readTab, site: '127.0.0.1' }
      )
      const tree = await piko.tool(
        's1',
        '7c',
        'BrowserSnapshot',
        { filter: 'interactive' },
        { tabId: readTab, site: '127.0.0.1' }
      )
      expect(tree.result).toMatch(
        /^- button "Buy" \[e\d+\]\n- textbox "Email" \[e\d+\]$/
      )
      expect(tree.tab).toMatchObject({ url: `${site}/read.html` })
      const text = await piko.tool(
        's1',
        '7d',
        'BrowserPageText',
        {},
        { tabId: readTab, site: '127.0.0.1' }
      )
      expect(text.result).toBe('Your cart\nTotal: $5\nBuy Email')
    })

    it('keeps what the page logged and loaded, without secrets in addresses', async () => {
      const network = await vi.waitFor(async () => {
        const r = await piko.tool(
          's1',
          `7e${Math.random()}`,
          'BrowserNetwork',
          { urlPattern: 'data.json' },
          { tabId: readTab, site: '127.0.0.1' }
        )
        expect(r.result).toContain('404')
        return r
      }, waitLong)
      expect(network.result).toBe(
        `GET 404 Fetch ${site}/data.json?token=REDACTED&q=1`
      )
      const errors = await piko.tool(
        's1',
        '7f',
        'BrowserConsole',
        { onlyErrors: true, pattern: 'boom|data' },
        { tabId: readTab, site: '127.0.0.1' }
      )
      expect(errors.result).toBe(
        [
          '[error] boom',
          `[error] Failed to load resource: the server responded with a status of 404 (Not Found) (${site}/data.json?token=REDACTED&q=1)`,
        ].join('\n')
      )
      const all = await piko.tool(
        's1',
        '7g',
        'BrowserConsole',
        { pattern: '^ready' },
        { tabId: readTab, site: '127.0.0.1' }
      )
      expect(all.result).toBe('[log] ready 2')
    })

    it('takes a screenshot of the view or of a region', async () => {
      const shot = await piko.tool(
        's1',
        '7h',
        'BrowserScreenshot',
        {},
        { tabId: readTab, site: '127.0.0.1' }
      )
      const { image, text } = shot.result as { image: string; text: string }
      const [width, height] = pngSize(image)
      expect(text).toBe(
        `Screenshot of tab ${readTab}: ${width}×${height} page pixels, one image pixel for each.`
      )
      const region = await piko.tool(
        's1',
        '7i',
        'BrowserScreenshot',
        { region: [10, 20, 110, 70] },
        { tabId: readTab, site: '127.0.0.1' }
      )
      const cropped = region.result as { image: string; text: string }
      expect(pngSize(cropped.image)).toEqual([200, 100])
      expect(cropped.text).toBe(
        `Region (10, 20) to (110, 70) of tab ${readTab}, shown at 2×: page x = 10 + image x ÷ 2, page y = 20 + image y ÷ 2.`
      )
      const small = await piko.tool(
        's1',
        '7i2',
        'BrowserScreenshot',
        { scale: 0.5 },
        { tabId: readTab, site: '127.0.0.1' }
      )
      const half = small.result as { image: string; text: string }
      // The browser's debugging bar can change the view's size between shots.
      const size =
        /^Screenshot of tab \d+: (\d+)×(\d+) page pixels, shown at 0\.5×: divide image coordinates by 0\.5 for the action tools\.$/.exec(
          half.text
        )
      expect(size, half.text).not.toBeNull()
      const [w, h] = pngSize(half.image)
      expect(Math.abs(w - Number(size![1]) / 2)).toBeLessThanOrEqual(0.5)
      expect(Math.abs(h - Number(size![2]) / 2)).toBeLessThanOrEqual(0.5)
    })

    it("doesn't read a tab that shows another site than piko checked", async () => {
      const read = await piko.tool(
        's1',
        '7j',
        'BrowserPageText',
        {},
        { tabId: readTab, site: 'other.example' }
      )
      expect(read).toMatchObject({ code: 'site_changed', host: '127.0.0.1' })
      expect(JSON.stringify(read)).not.toContain('cart')
      await piko.tool('s1', '7k', 'BrowserClose', {}, { tabId: readTab })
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
        const [tab] = await inWorker<{ id: number }[]>(
          'chrome.tabs.query({}).then(t => t.filter(x => x.openerTabId !== undefined).map(x => ({id: x.id})))'
        )
        expect(tab).toBeDefined()
        return tab!
      }, waitLong)
      // The extension takes the tab out of the group as it joins, the rules
      // block the page if they cover the tab in time, and otherwise the
      // extension sends the tab away once the page commits.
      await vi.waitFor(async () => {
        const groupId = await inWorker<number>(
          `chrome.tabs.get(${opened.id}).then(t => t.groupId)`
        )
        const frame = await inWorker<{ url: string; errorOccurred: boolean }>(
          `chrome.webNavigation.getFrame({tabId: ${opened.id}, frameId: 0})`
        )
        expect(
          groupId < 0 || frame.url === 'about:blank' || frame.errorOccurred,
          JSON.stringify({ groupId, frame })
        ).toBe(true)
      }, waitLong)
      await inWorker(`chrome.tabs.remove(${opened.id}).then(() => true)`)
    })

    it("doesn't load a site piko denies in the session's tabs", async () => {
      const result = await piko.tool(
        's1',
        '7',
        'BrowserOpen',
        { url: `http://localhost:${port}/page2.html` },
        { site: 'localhost' }
      )
      expect(result.error).toBe(denied)
      const page = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/index.html`
      )
      expect(
        await devtools.evaluate(
          page,
          `fetch('http://localhost:${port}/page2.html').then(r => r.status, () => 'blocked')`
        )
      ).toBe('blocked')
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
      const result = await piko.tool(
        's2',
        '8',
        'BrowserOpen',
        { url: `${site}/to-denied` },
        { site: '127.0.0.1' }
      )
      expect(result.error).toBe(denied)
    })

    it('hands pages back without the debugger when piko leaves', async () => {
      await piko.tool(
        's2',
        '9',
        'BrowserOpen',
        { url: `${site}/index.html` },
        { site: '127.0.0.1' }
      )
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
      const result = await piko.tool('s3', '10', 'BrowserTabs')
      expect(result.error).toBe(
        'piko sent no state for session s3 before its tool call.'
      )
      expect(await groupTitles()).toEqual([])
    })

    it("says which tools this version doesn't run", async () => {
      piko.session('s3', 'working')
      const result = await piko.tool('s3', '11', 'BrowserClick')
      expect(result.error).toBe(
        "This version of the extension doesn't run BrowserClick. Update the extension."
      )
    })

    it('stops every session and lets go of its tabs when the helper exits', async () => {
      await piko.tool(
        's3',
        '12',
        'BrowserOpen',
        { url: `${site}/index.html` },
        { site: '127.0.0.1' }
      )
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
