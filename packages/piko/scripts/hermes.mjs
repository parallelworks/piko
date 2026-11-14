#!/usr/bin/env node
// Runs JavaScript, such as a Metro bundle, on the Hermes VM React Native 0.88
// ships, in a host that installs only what React Native installs natively
// (timers, microtasks, console logging); see hermes/prelude.js.
//
//   node scripts/hermes.mjs <bundle.js>...
//   node scripts/hermes.mjs --compare <bundle.js>...
//
// --compare also runs the files on Node, in a context holding only what
// Hermes holds, and fails when either run throws or their output differs:
// Node formats as browsers do, so Node's output is what the web shows.
//
// macOS only: Hermes publishes its VM for React Native as Apple frameworks and
// Android libraries, and of those only the macOS framework runs on a
// developer's machine. Its Intl is Apple's, so it shows what iOS shows;
// Android's Intl is Java's and can differ.
import { execFileSync, spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import { HERMES_VERSION, visible } from './hermesSupport.ts'

// The SHA-256 Maven Central publishes for the hermes-ios release tarball of
// HERMES_VERSION, react-native 0.88.1's sdks/hermes-engine/version.properties.
const HERMES_SHA256 =
  '4e137490ffdf5b145bd629c5cabdfe9aee54573308d7c357bc3300ac78d64507'
const HERMES_URL = `https://repo1.maven.org/maven2/com/facebook/hermes/hermes-ios/${HERMES_VERSION}/hermes-ios-${HERMES_VERSION}-hermes-ios-release.tar.gz`

const here = path.dirname(fileURLToPath(import.meta.url))
const hostSource = path.join(here, 'hermes/host.cpp')
const prelude = path.join(here, 'hermes/prelude.js')
const cache = path.join(
  here,
  '../node_modules/.cache/hermes',
  `hermes-${HERMES_VERSION}`
)
const destroot = path.join(cache, 'destroot')
const frameworks = path.join(destroot, 'Library/Frameworks/macosx')

async function fetchHermes() {
  if (existsSync(path.join(frameworks, 'hermesvm.framework'))) {
    return
  }
  console.error(`• downloading Hermes ${HERMES_VERSION} from Maven Central`)
  const response = await fetch(HERMES_URL)
  if (!response.ok) {
    throw new Error(`${HERMES_URL} answered ${response.status}`)
  }
  const tarball = Buffer.from(await response.arrayBuffer())
  const sha256 = createHash('sha256').update(tarball).digest('hex')
  if (sha256 !== HERMES_SHA256) {
    throw new Error(
      `hermes-ios ${HERMES_VERSION} has SHA-256 ${sha256}, expected ${HERMES_SHA256}`
    )
  }
  mkdirSync(cache, { recursive: true })
  // Extracted beside the cache and moved in whole, so an interrupted run
  // leaves no half a framework the next run would take as installed.
  const staging = mkdtempSync(path.join(cache, 'download-'))
  try {
    const file = path.join(staging, 'hermes-ios.tar.gz')
    writeFileSync(file, tarball)
    execFileSync('tar', [
      '-xzf',
      file,
      '-C',
      staging,
      './destroot/include',
      './destroot/Library/Frameworks/macosx',
    ])
    rmSync(destroot, { recursive: true, force: true })
    renameSync(path.join(staging, 'destroot'), destroot)
  } finally {
    rmSync(staging, { recursive: true, force: true })
  }
}

function buildHost() {
  const hash = createHash('sha256')
    .update(readFileSync(hostSource))
    .digest('hex')
    .slice(0, 12)
  const host = path.join(cache, `host-${hash}`)
  if (!existsSync(host)) {
    console.error('• compiling the Hermes host')
    execFileSync('clang++', [
      '-std=c++20',
      '-O2',
      `-I${path.join(destroot, 'include')}`,
      `-F${frameworks}`,
      '-framework',
      'hermesvm',
      `-Wl,-rpath,${frameworks}`,
      hostSource,
      '-o',
      host,
    ])
  }
  return host
}

/** Runs `files` on Hermes; resolves to its exit status and output. */
export async function runOnHermes(files, { echo = false } = {}) {
  if (process.platform !== 'darwin') {
    throw new Error(
      'Hermes for React Native ships as a VM only for Apple platforms and Android; run this on macOS.'
    )
  }
  await fetchHermes()
  const { status, signal, stdout, stderr } = spawnSync(
    buildHost(),
    [prelude, ...files.map(f => path.resolve(f))],
    { encoding: 'utf8', maxBuffer: 256 * 1024 * 1024 }
  )
  if (echo) {
    process.stdout.write(stdout)
    process.stderr.write(stderr)
  }
  return { ok: !signal && status === 0, stdout, stderr }
}

/** Runs `files` on Node with only the globals Hermes has natively. */
export async function runOnNode(files) {
  const stdout = []
  const stderr = []
  const context = vm.createContext({
    TextEncoder,
    TextDecoder,
    atob,
    btoa,
    print: (...args) => stdout.push(args.join(' ')),
    nativeLoggingHook: (message, level) =>
      (level >= 2 ? stderr : stdout).push(String(message)),
  })
  const rejections = []
  const onRejection = (reason, promise) => rejections.push({ reason, promise })
  const onHandled = promise => {
    const i = rejections.findIndex(r => r.promise === promise)
    if (i >= 0) {
      rejections.splice(i, 1)
    }
  }
  process.on('unhandledRejection', onRejection)
  process.on('rejectionHandled', onHandled)
  const settle = () => new Promise(resolve => setImmediate(resolve))
  try {
    vm.runInContext(
      `globalThis.HermesInternal = { enqueueJob: fn => Promise.resolve().then(fn), enablePromiseRejectionTracker: () => {} }`,
      context
    )
    for (const file of [prelude, ...files]) {
      vm.runInContext(readFileSync(file, 'utf8'), context, {
        filename: path.resolve(file),
      })
      await settle()
    }
    const host = context.__hermesHost
    while (host.runNextTimer()) {
      await settle()
    }
    await settle()
    const failures = [
      ...host.failures,
      ...rejections.map(
        r => `unhandled rejection: ${r.reason?.stack ?? r.reason}`
      ),
    ]
    stderr.push(...failures)
    return {
      ok: failures.length === 0,
      stdout: stdout.map(line => `${line}\n`).join(''),
      stderr: stderr.map(line => `${line}\n`).join(''),
    }
  } catch (error) {
    stderr.push(String(error?.stack ?? error))
    return {
      ok: false,
      stdout: stdout.map(line => `${line}\n`).join(''),
      stderr: stderr.map(line => `${line}\n`).join(''),
    }
  } finally {
    process.off('unhandledRejection', onRejection)
    process.off('rejectionHandled', onHandled)
  }
}

/** The lines where Hermes' output differs from Node's. */
function outputDiff(hermes, node) {
  const a = hermes.split('\n')
  const b = node.split('\n')
  const diffs = []
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    if (a[i] !== b[i]) {
      diffs.push({ line: i + 1, hermes: a[i], node: b[i] })
    }
  }
  return diffs
}

/** Runs `files` on Hermes and on Node; true when both finish and agree. */
async function compare(files) {
  const [hermes, node] = [await runOnHermes(files), await runOnNode(files)]
  let ok = true
  for (const [engine, run] of [
    ['Hermes', hermes],
    ['Node', node],
  ]) {
    if (!run.ok) {
      ok = false
      console.error(`✗ the run on ${engine} failed:\n${run.stderr.trimEnd()}`)
    }
  }
  const diffs = outputDiff(hermes.stdout, node.stdout)
  if (diffs.length) {
    ok = false
    console.error(`✗ Hermes printed ${diffs.length} lines Node did not:`)
    for (const d of diffs) {
      console.error(
        `  line ${d.line}\n    hermes: ${d.hermes === undefined ? '(none)' : visible(d.hermes)}\n    node:   ${d.node === undefined ? '(none)' : visible(d.node)}`
      )
    }
  }
  return ok
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2)
  const comparing = args[0] === '--compare'
  const files = comparing ? args.slice(1) : args
  if (files.length === 0 || files.some(f => f.startsWith('-'))) {
    console.error('usage: node scripts/hermes.mjs [--compare] <bundle.js>...')
    process.exit(2)
  }
  try {
    if (comparing) {
      const ok = await compare(files)
      if (ok) {
        console.log('✓ Hermes and Node ran it alike')
      }
      process.exit(ok ? 0 : 1)
    }
    const { ok } = await runOnHermes(files, { echo: true })
    process.exit(ok ? 0 : 1)
  } catch (error) {
    console.error(error.message)
    process.exit(2)
  }
}
