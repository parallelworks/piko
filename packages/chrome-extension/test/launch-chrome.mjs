#!/usr/bin/env node
// Starts the browser with the built extension for internal/chrome's end to end
// test, which runs piko's real helper: loading an unpacked extension needs the
// DevTools pipe, which Go can't hand the browser on Windows. Prints "ready"
// once the extension is loaded, and quits the browser when stdin closes.
import { spawn } from 'node:child_process'

const [chromePath, profile, extension] = process.argv.slice(2)
const chrome = spawn(
  chromePath,
  [
    `--user-data-dir=${profile}`,
    '--headless=new',
    '--remote-debugging-pipe',
    '--enable-unsafe-extension-debugging',
    '--no-first-run',
    '--no-default-browser-check',
    // Ubuntu runners on GitHub don't allow the sandbox's namespaces.
    ...(process.platform === 'linux' && process.env.CI ? ['--no-sandbox'] : []),
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe'] }
)

let buffer = ''
chrome.stdio[4].on('data', chunk => {
  buffer += chunk.toString()
  for (let end = buffer.indexOf('\0'); end >= 0; end = buffer.indexOf('\0')) {
    const reply = JSON.parse(buffer.slice(0, end))
    buffer = buffer.slice(end + 1)
    if (reply.error) {
      console.error(JSON.stringify(reply.error))
      chrome.kill()
    } else {
      console.log('ready')
    }
  }
})
chrome.stdio[3].write(
  `${JSON.stringify({ id: 1, method: 'Extensions.loadUnpacked', params: { path: extension } })}\0`
)
chrome.on('exit', code => process.exit(code ?? 1))
process.stdin.on('end', () => chrome.kill())
process.stdin.resume()
