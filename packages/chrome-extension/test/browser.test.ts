import { type ChildProcess, spawn } from 'node:child_process'
import { once } from 'node:events'
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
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
  moved?: { tabId: number; host: string }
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
    checked: { tabId?: number; site?: string; frames?: boolean } = {}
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
  '/act.html': `<!doctype html><title>Form</title>
<form>
  <label>Name <input id="who"></label>
  <label>Notes <textarea id="notes"></textarea></label>
  <label>Size <select id="size"><option value="s">Small</option><option value="l">Large</option></select></label>
  <label><input type="checkbox" id="gift"> Gift</label>
  <label><input type="radio" name="pay" id="card" checked> Card</label>
  <label><input type="radio" name="pay" id="cash"> Cash</label>
  <button type="button" id="save">Save</button>
</form>
<label>Order <input id="order" value="A1" readonly></label>
<p id="hover">Hover</p>
<div id="drag" draggable="true" style="width:60px;height:30px">Drag</div>
<div id="drop" style="width:120px;height:60px">Drop</div>
<div id="track" style="width:300px;height:30px"></div>
<a href="/to-denied">Away</a>
<p id="log"></p>
<div style="height:3000px"></div>
<p id="bottom">Bottom</p>
<script>
  const log = t => { document.getElementById('log').textContent += t + ';' }
  save.addEventListener('click', e => log('click ' + e.detail + (e.shiftKey ? ' shift' : '')))
  save.addEventListener('contextmenu', e => { e.preventDefault(); log('menu') })
  who.addEventListener('keydown', e => log('key ' + e.key))
  document.forms[0].addEventListener('submit', e => { e.preventDefault(); log('submit') })
  hover.addEventListener('mouseenter', () => log('hover'))
  drag.addEventListener('dragstart', e => e.dataTransfer.setData('text/plain', 'it'))
  drop.addEventListener('dragover', e => e.preventDefault())
  drop.addEventListener('drop', e => { e.preventDefault(); log('drop ' + e.dataTransfer.getData('text/plain')) })
  let down
  track.addEventListener('mousedown', e => { down = e.clientX })
  addEventListener('mouseup', e => { if (down !== undefined) log('slid ' + Math.round(e.clientX - down)); down = undefined })
  for (const field of [notes, size, gift, cash]) field.addEventListener('change', () => log('change ' + field.id))
</script>`,
  '/upload.html': `<!doctype html><title>Upload</title>
<div><button type="button">Choose a file</button><input type="file" id="one" hidden></div>
<input type="file" id="many" multiple aria-label="Many files">
<div id="zone" style="width:200px;height:100px">Drop here</div>
<p id="log"></p>
<script>
  const log = t => { document.getElementById('log').textContent += t + ';' }
  const show = async (how, files) => { for (const f of files) log([how, f.name, f.type, f.size, (await f.text()).slice(0, 5)].join(' ')) }
  one.addEventListener('change', () => show('one', one.files))
  many.addEventListener('change', () => show('many', many.files))
  zone.addEventListener('dragover', e => e.preventDefault())
  zone.addEventListener('drop', e => { e.preventDefault(); show('drop', e.dataTransfer.files) })
</script>`,
}

describe.skipIf(!CI && !existsSync(chromePath))(
  'the extension in a browser',
  { timeout: 30_000 },
  () => {
    let dir: string
    let downloads: string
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
      // Downloads go to the test's folder, never the user's.
      downloads = join(dir, 'downloads')
      mkdirSync(join(profile, 'Default'))
      writeFileSync(
        join(profile, 'Default', 'Preferences'),
        JSON.stringify({
          download: {
            default_directory: downloads,
            prompt_for_download: false,
          },
        })
      )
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

    let actTab: number
    let actPage: string
    const act = (id: string, tool: string, input: object = {}) =>
      piko.tool('s1', id, tool, input, { tabId: actTab, site: '127.0.0.1' })
    const pageLog = () =>
      devtools.evaluate<string>(
        actPage,
        "document.getElementById('log').textContent"
      )
    const refIn = async (
      call: (id: string, tool: string, input: object) => Promise<Message>,
      name: string
    ) => {
      const tree = await call(`ref${Math.random()}`, 'BrowserSnapshot', {
        filter: 'interactive',
      })
      const ref = new RegExp(`"${name}".*\\[(e\\d+)\\]`).exec(
        tree.result as string
      )?.[1]
      expect(ref, tree.result as string).toBeDefined()
      return ref!
    }
    const refOf = (name: string) => refIn(act, name)
    const centerOf = async (id: string) =>
      devtools.evaluate<[number, number]>(
        actPage,
        `(r => [r.x + r.width / 2, r.y + r.height / 2])(document.getElementById('${id}').getBoundingClientRect())`
      )

    it('clicks by ref or at a point, with modifiers', async () => {
      const opened = await piko.tool(
        's1',
        'a1',
        'BrowserOpen',
        { url: `${site}/act.html` },
        { site: '127.0.0.1' }
      )
      actTab = opened.tab!.tabId
      actPage = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/act.html`
      )
      const save = await refOf('Save')
      const clicked = await act('a2', 'BrowserClick', { ref: save })
      expect(clicked.result).toMatch(
        new RegExp(`^Clicked ${save} at \\(\\d+, \\d+\\)\\.$`)
      )
      expect(clicked.tab).toMatchObject({ url: `${site}/act.html` })
      const [x, y] = await centerOf('save')
      await act('a3', 'BrowserClick', {
        coordinate: [x, y],
        click: 'double',
        modifiers: ['shift'],
      })
      await act('a4', 'BrowserClick', { coordinate: [x, y], click: 'right' })
      expect(await pageLog()).toBe('click 1;click 1 shift;click 2 shift;menu;')
    })

    it('refuses a click by ref on an element that another one covers', async () => {
      const save = await refOf('Save')
      await devtools.evaluate(
        actPage,
        "(document.body.append(Object.assign(document.createElement('div'), { id: 'cover', style: 'position:fixed;inset:0' })), true)"
      )
      const refused = await act('a14', 'BrowserClick', { ref: save })
      await devtools.evaluate(actPage, '(cover.remove(), true)')
      expect(refused.error).toBe(
        `${save} is under another element, such as a dialog or a banner. Take a screenshot to see what covers it.`
      )
      expect(await pageLog()).not.toContain(
        'click 1;click 1 shift;click 2 shift;menu;click'
      )
    })

    it("refuses a click on piko's indicator", async () => {
      const [x, y] = await vi.waitFor(async () => {
        const { root } = await devtools.send<{ root: DomNode }>(
          'DOM.getDocument',
          { depth: -1, pierce: true },
          actPage
        )
        const stop = findNode(root, isStopButton)
        expect(stop).toBeDefined()
        const { quads } = await devtools.send<{ quads: number[][] }>(
          'DOM.getContentQuads',
          { backendNodeId: stop!.backendNodeId },
          actPage
        )
        expect(quads).not.toEqual([])
        return center(quads[0]!)
      }, waitLong)
      const refused = await act('a5', 'BrowserClick', { coordinate: [x, y] })
      expect(refused.error).toMatch(/is on piko's indicator/)
    })

    it('types and presses keys into the focused field', async () => {
      await act('a6', 'BrowserClick', { ref: await refOf('Name') })
      expect((await act('a7', 'BrowserType', { text: 'Ada' })).result).toBe(
        'Typed the text.'
      )
      const all = process.platform === 'darwin' ? 'cmd+a' : 'ctrl+a'
      const pressed = await act('a8', 'BrowserPressKey', {
        keys: `${all} Backspace x Enter`,
        repeat: 2,
      })
      expect(pressed.result).toBe(`Pressed ${all} Backspace x Enter 2 times.`)
      expect(await devtools.evaluate(actPage, 'who.value')).toBe('x')
      expect(await pageLog()).toContain('key x;key Enter;submit;')
    })

    it('fills text fields, selects, checkboxes and radio buttons', async () => {
      const fill = async (name: string, value: string) =>
        act(`f${name}`, 'BrowserFill', { ref: await refOf(name), value })
      expect((await fill('Notes', 'Hi')).result).toMatch(/^Set e\d+ to "Hi"\.$/)
      await fill('Size', 'Large')
      await fill('Gift', 'true')
      await fill('Cash', 'true')
      expect(
        await devtools.evaluate(
          actPage,
          '[notes.value, size.value, gift.checked, cash.checked, card.checked]'
        )
      ).toEqual(['Hi', 'l', true, true, false])
      expect((await fill('Cash', 'false')).error).toMatch(/is a radio button/)
      expect((await fill('Size', 'Huge')).error).toMatch(/has no option "Huge"/)
      expect((await fill('Save', 'x')).error).toMatch(/isn't a text field/)
      expect((await fill('Order', 'B2')).error).toMatch(/is read-only/)
      expect(await pageLog()).toContain(
        'change notes;change size;change gift;change cash;'
      )
    })

    it('moves the pointer, scrolls and drags', async () => {
      await act('a9', 'BrowserHover', { coordinate: await centerOf('hover') })
      const [dx, dy] = await centerOf('drag')
      const [tx, ty] = await centerOf('drop')
      await act('a10', 'BrowserDrag', { from: [dx, dy], to: [tx, ty] })
      const [sx, sy] = await centerOf('track')
      const slid = await act('a11', 'BrowserDrag', {
        from: [sx - 100, sy],
        to: [sx + 50, sy],
      })
      expect(slid.result).toBe(
        `Dragged from (${Math.round(sx - 100)}, ${Math.round(sy)}) to (${Math.round(sx + 50)}, ${Math.round(sy)}).`
      )
      expect(await pageLog()).toContain('hover;drop it;slid 150;')
      await act('a12', 'BrowserScroll', { direction: 'down', amount: 2 })
      await vi.waitFor(
        async () =>
          expect(await devtools.evaluate(actPage, 'scrollY')).toBe(200),
        waitLong
      )
      expect(
        (await act('a13', 'BrowserScroll', { ref: await refOf('Save') })).result
      ).toMatch(/^Scrolled e\d+ into view\.$/)
    })

    it("runs code in the page, and shows what it throws as the page's", async () => {
      const run = async (code: string) =>
        (await act(`e${code}`, 'BrowserEval', { code })).result
      expect(await run('document.title')).toBe('Form')
      expect(await run('const n = await Promise.resolve(2); ({ n })')).toBe(
        '{"n":2}'
      )
      expect(await run('undefined')).toBe('undefined')
      expect(await run("throw new Error('nope')")).toMatch(
        /^The code threw: Error: nope/
      )
    })

    it('waits, until piko cancels the wait', async () => {
      expect(
        (await piko.tool('s1', 'w1', 'BrowserWait', { seconds: 0.1 })).result
      ).toBe('Waited 0.1 seconds.')
      piko.send({
        type: 'tool_use',
        client: 1,
        id: 'w2',
        session: 's1',
        tool: 'BrowserWait',
        input: { seconds: 10 },
      })
      piko.send({ type: 'cancel', client: 1, id: 'w2' })
      expect(
        (await piko.next(m => m.type === 'tool_result' && m.id === 'w2')).error
      ).toBe('piko canceled the call.')
    })

    it('runs a batch of steps on one tab, and refuses a tool that acts elsewhere', async () => {
      const ran = await act('b1', 'BrowserBatch', {
        actions: [
          { tool: 'BrowserClick', input: { ref: await refOf('Save') } },
          { tool: 'BrowserEval', input: { code: 'document.title' } },
          { tool: 'BrowserFill', input: { ref: 'e1', value: 'x' } },
          { tool: 'BrowserEval', input: { code: '1' } },
        ],
      })
      expect(ran.result).toEqual([
        { tool: 'BrowserClick', result: expect.stringMatching(/^Clicked /) },
        { tool: 'BrowserEval', result: 'Form' },
        { tool: 'BrowserFill', error: expect.any(String) },
      ])
      expect(ran.tab).toMatchObject({ url: `${site}/act.html` })
      const refused = await act('b2', 'BrowserBatch', {
        actions: [
          { tool: 'BrowserClick', input: { coordinate: [1, 1] } },
          { tool: 'BrowserOpen', input: { url: `${site}/page2.html` } },
        ],
      })
      expect(refused.error).toBe("A batch can't run BrowserOpen.")
      expect(await pageLog()).not.toContain('click 1;click 1;click 1;')
    })

    it('stops a batch at code that throws', async () => {
      const ran = await act('b3', 'BrowserBatch', {
        actions: [
          {
            tool: 'BrowserEval',
            input: { code: "throw new Error('not ready')" },
          },
          { tool: 'BrowserClick', input: { ref: await refOf('Save') } },
        ],
      })
      expect(ran.result).toEqual([
        {
          tool: 'BrowserEval',
          error: expect.stringMatching(/^The code threw: Error: not ready/),
        },
      ])
    })

    it('resizes only a window that holds no other tabs', async () => {
      const resized = await act('r1', 'BrowserResize', {
        width: 900,
        height: 700,
      })
      expect(resized.result).toMatch(
        /^Resized the session's window to \d+×\d+\.$/
      )
      const other = await inWorker<number>(
        `chrome.tabs.get(${actTab}).then(t => chrome.tabs.create({ windowId: t.windowId, url: 'about:blank' })).then(t => t.id)`
      )
      expect(
        (await act('r2', 'BrowserResize', { width: 900, height: 700 })).error
      ).toBe(
        "The session's tabs share a window with other tabs, so piko doesn't resize it."
      )
      await inWorker(`chrome.tabs.remove(${other}).then(() => true)`)
    })

    let pickedTab: number
    it('moves a tab that the user picks into the group', async () => {
      pickedTab = await inWorker<number>(
        `chrome.tabs.create({ url: '${site}/page2.html' }).then(t => t.id)`
      )
      await vi.waitFor(
        async () =>
          expect(
            await inWorker(`chrome.tabs.get(${pickedTab}).then(t => t.status)`)
          ).toBe('complete'),
        waitLong
      )
      const picking = piko.tool('s1', 'u1', 'BrowserUseTab', {
        hint: 'page two',
      })
      const picker = await vi.waitFor(
        () =>
          devtools.attach(
            t => t.type === 'page' && t.url.endsWith('/picker.html')
          ),
        waitLong
      )
      const button = `document.querySelector('[data-tab="${pickedTab}"]')`
      await vi.waitFor(
        async () =>
          expect(await devtools.evaluate(picker, `!!${button}`)).toBe(true),
        waitLong
      )
      expect(
        await devtools.evaluate(
          picker,
          "document.getElementById('hint').textContent"
        )
      ).toBe('page two')
      await devtools.evaluate(picker, `${button}.click()`)
      expect(await picking).toMatchObject({
        result: `The user picked tab ${pickedTab}.`,
        tab: { tabId: pickedTab, url: `${site}/page2.html` },
      })
      expect(await groupTabs()).toContainEqual({
        id: pickedTab,
        url: `${site}/page2.html`,
      })
    })

    it('stops a batch when the page leaves the site, and names only the new host', async () => {
      piko.send({
        type: 'session',
        client: 1,
        session: 's4',
        name: 's4',
        state: 'working',
      })
      const opened = await piko.tool(
        's4',
        'm1',
        'BrowserOpen',
        { url: `${site}/act.html` },
        { site: '127.0.0.1' }
      )
      const tabId = opened.tab!.tabId
      const tree = await piko.tool(
        's4',
        'm2',
        'BrowserSnapshot',
        { filter: 'interactive' },
        { tabId, site: '127.0.0.1' }
      )
      const away = /link "Away" \[(e\d+)\]/.exec(tree.result as string)![1]
      const ran = await piko.tool(
        's4',
        'm3',
        'BrowserBatch',
        {
          actions: [
            { tool: 'BrowserClick', input: { ref: away } },
            { tool: 'BrowserWait', input: { seconds: 2 } },
            { tool: 'BrowserPageText', input: {} },
          ],
        },
        { tabId, site: '127.0.0.1' }
      )
      expect(ran).toMatchObject({
        result: [
          { tool: 'BrowserClick' },
          { tool: 'BrowserWait', result: 'Waited 2 seconds.' },
          {
            tool: 'BrowserPageText',
            error: expect.stringMatching(/localhost/),
          },
        ],
        moved: { tabId, host: 'localhost' },
      })
      expect(ran).not.toHaveProperty('tab')
      expect(JSON.stringify(ran)).not.toContain('Page two')
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's4',
        reason: 'clear',
      })
    })

    it('returns what a batch did when it closes its tab', async () => {
      piko.send({
        type: 'session',
        client: 1,
        session: 's6',
        name: 's6',
        state: 'working',
      })
      const opened = await piko.tool(
        's6',
        'c1',
        'BrowserOpen',
        { url: `${site}/act.html` },
        { site: '127.0.0.1' }
      )
      const tabId = opened.tab!.tabId
      await inWorker(
        `(chrome.tabs.onUpdated.addListener(function closer(id, change) { if (id === ${tabId} && change.title === 'close me') { chrome.tabs.onUpdated.removeListener(closer); void chrome.tabs.remove(id) } }), true)`
      )
      const ran = await piko.tool(
        's6',
        'c2',
        'BrowserBatch',
        {
          actions: [
            {
              tool: 'BrowserEval',
              input: { code: "document.title = 'close me'" },
            },
            { tool: 'BrowserWait', input: { seconds: 2 } },
          ],
        },
        { tabId, site: '127.0.0.1' }
      )
      expect(ran.error).toBeUndefined()
      expect(ran.moved).toEqual({ tabId, host: '' })
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's6',
        reason: 'clear',
      })
    })

    it('stops pressing keys when the page leaves the site', async () => {
      piko.send({
        type: 'session',
        client: 1,
        session: 's5',
        name: 's5',
        state: 'working',
      })
      const on = { site: '127.0.0.1' }
      const opened = await piko.tool(
        's5',
        'k1',
        'BrowserOpen',
        { url: `${site}/act.html` },
        on
      )
      const tabId = opened.tab!.tabId
      await piko.tool(
        's5',
        'k2',
        'BrowserEval',
        { code: "document.querySelector('a').focus()" },
        { tabId, ...on }
      )
      const pressed = await piko.tool(
        's5',
        'k3',
        'BrowserPressKey',
        { keys: `Enter${' a'.repeat(300)}` },
        { tabId, ...on }
      )
      expect(pressed).toMatchObject({
        result: expect.stringMatching(
          /^Pressed \d+ of 301 keys, then the tab left 127\.0\.0\.1\.$/
        ),
        moved: { tabId, host: 'localhost' },
      })
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's5',
        reason: 'clear',
      })
    })

    let uploadTab: number
    let uploadPage: string
    const upload = (id: string, tool: string, input: object = {}) =>
      piko.tool('s6', id, tool, input, { tabId: uploadTab, site: '127.0.0.1' })
    const framed = (id: string, tool: string, input: object = {}) =>
      piko.tool('s6', id, tool, input, {
        tabId: uploadTab,
        site: '127.0.0.1',
        frames: true,
      })
    const sendFile = (id: string, file: number, data: string) =>
      piko.send({ type: 'blob', client: 1, id, file, data })
    const text = (name: string) => ({ name, type: 'text/plain' })
    const uploadRef = (name: string) => refIn(upload, name)
    const uploadLog = () =>
      devtools.evaluate<string>(
        uploadPage,
        "document.getElementById('log').textContent"
      )

    it('puts files into the file input nearest a ref, from their parts', async () => {
      piko.session('s6', 'working')
      const opened = await piko.tool(
        's6',
        'u1',
        'BrowserOpen',
        { url: `${site}/upload.html` },
        { site: '127.0.0.1' }
      )
      uploadTab = opened.tab!.tabId
      uploadPage = await devtools.attach(
        t => t.type === 'page' && t.url === `${site}/upload.html`
      )
      const choose = await uploadRef('Choose a file')
      sendFile('u2', 0, 'aGVs')
      sendFile('u2', 0, 'bG8=')
      expect(
        (
          await upload('u2', 'BrowserUpload', {
            ref: choose,
            files: [text('notes.txt')],
          })
        ).result
      ).toBe(`Put 1 file into the file input nearest ${choose}.`)
      const many = await uploadRef('Many files')
      sendFile('u3', 0, 'YQ==')
      sendFile('u3', 1, 'Yg==')
      expect(
        (
          await upload('u3', 'BrowserUpload', {
            ref: many,
            files: [text('a.txt'), text('b.txt')],
          })
        ).result
      ).toBe(`Put 2 files into ${many}.`)
      await vi.waitFor(
        async () =>
          expect(await uploadLog()).toBe(
            'one notes.txt text/plain 5 hello;many a.txt text/plain 1 a;many b.txt text/plain 1 b;'
          ),
        waitLong
      )
    })

    it('drops files at a coordinate', async () => {
      const [x, y] = await devtools.evaluate<[number, number]>(
        uploadPage,
        '(r => [r.x + r.width / 2, r.y + r.height / 2])(zone.getBoundingClientRect())'
      )
      sendFile('u4', 0, 'cG5n')
      const dropped = await upload('u4', 'BrowserUpload', {
        coordinate: [x, y],
        files: [{ name: 'shot.png', type: 'image/png' }],
      })
      expect(dropped.result).toMatch(/^Dropped 1 file at \(\d+, \d+\)\.$/)
      await vi.waitFor(
        async () =>
          expect(await uploadLog()).toContain('drop shot.png image/png 3 png;'),
        waitLong
      )
    })

    it('puts a file of many parts into the page', async () => {
      const many = await uploadRef('Many files')
      const big = Buffer.alloc(3 << 20, 'a').toString('base64')
      for (let i = 0; i < big.length; i += 512 << 10) {
        sendFile('u8', 0, big.slice(i, i + (512 << 10)))
      }
      expect(
        (
          await upload('u8', 'BrowserUpload', {
            ref: many,
            files: [text('big.txt')],
          })
        ).result
      ).toBe(`Put 1 file into ${many}.`)
      await vi.waitFor(
        async () =>
          expect(await uploadLog()).toContain(
            `many big.txt text/plain ${3 << 20} aaaaa;`
          ),
        waitLong
      )
    })

    it('refuses an upload that the file input or the page has no room for', async () => {
      const choose = await uploadRef('Choose a file')
      sendFile('u5', 0, 'YQ==')
      sendFile('u5', 1, 'Yg==')
      expect(
        (
          await upload('u5', 'BrowserUpload', {
            ref: choose,
            files: [text('a.txt'), text('b.txt')],
          })
        ).error
      ).toBe(`The file input at ${choose} takes one file.`)
      expect(
        (
          await upload('u6', 'BrowserUpload', {
            ref: choose,
            files: [text('a.txt')],
          })
        ).error
      ).toBe("piko sent an upload whose files don't match its call.")
      const save = await refOf('Save')
      sendFile('u7', 0, 'YQ==')
      expect(
        (
          await act('u7', 'BrowserUpload', {
            ref: save,
            files: [text('a.txt')],
          })
        ).error
      ).toBe(
        `${save} has no file input near it. Drop the files at a coordinate, if the page takes them by drag and drop.`
      )
      expect(await pageLog()).not.toContain('a.txt')
    })

    it('records the actions and screenshots that piko lets it keep as a GIF that plays', async () => {
      expect(
        (await upload('g1', 'BrowserRecord', { action: 'start' })).result
      ).toBe('Recording: each action and screenshot adds a frame.')
      await framed('g2', 'BrowserScreenshot')
      await framed('g3', 'BrowserClick', { coordinate: [50, 50] })
      await upload('g3a', 'BrowserClick', { coordinate: [50, 50] })
      await framed('g4', 'BrowserDrag', { from: [10, 10], to: [120, 60] })
      expect(
        (await upload('g5', 'BrowserRecord', { action: 'stop' })).result
      ).toBe('Stopped recording, with 3 frames.')
      await framed('g6', 'BrowserClick', { coordinate: [50, 50] })
      const made = (await upload('g7', 'BrowserRecord', { action: 'export' }))
        .result as { gif: string; text: string }
      expect(made.text).toMatch(/^Made a GIF of 3 frames, \d+×\d+\.$/)
      expect(
        await devtools.evaluate<number>(
          uploadPage,
          `(async () => {
            const data = Uint8Array.from(atob('${made.gif}'), c => c.charCodeAt(0))
            const decoder = new ImageDecoder({ data, type: 'image/gif' })
            await decoder.tracks.ready
            return decoder.tracks.selectedTrack.frameCount
          })()`
        )
      ).toBe(3)
    })

    it('downloads a GIF in the browser, and refuses to export no frames', async () => {
      const downloaded = await upload('g8', 'BrowserRecord', {
        action: 'export',
        download: true,
        filename: 'demo.gif',
      })
      expect(downloaded.result).toMatch(
        /^Made a GIF of 3 frames, \d+×\d+\. The browser downloads it as demo\.gif\.$/
      )
      await vi.waitFor(
        () =>
          expect(
            readFileSync(join(downloads, 'demo.gif')).subarray(0, 6).toString()
          ).toBe('GIF89a'),
        waitLong
      )
      await upload('g9', 'BrowserRecord', { action: 'clear' })
      expect(
        (await upload('g10', 'BrowserRecord', { action: 'export' })).error
      ).toBe(
        'The recording has no frames. Start it, then act or take a screenshot.'
      )
      piko.send({
        type: 'session_end',
        client: 1,
        session: 's6',
        reason: 'clear',
      })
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

    it("closes the session's tabs on /clear, and hands back the user's", async () => {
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
      expect(
        await inWorker(`chrome.tabs.get(${pickedTab}).then(t => t.groupId)`)
      ).toBe(-1)
      await inWorker(`chrome.tabs.remove(${pickedTab}).then(() => true)`)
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
      const result = await piko.tool('s3', '11', 'BrowserTeleport')
      expect(result.error).toBe(
        "This version of the extension doesn't run BrowserTeleport. Update the extension."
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
