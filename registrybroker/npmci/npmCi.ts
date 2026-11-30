import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { lstat, mkdtemp, open, rm, writeFile } from 'node:fs/promises'
import { get, type IncomingMessage } from 'node:http'
import { tmpdir } from 'node:os'
import { isAbsolute, join } from 'node:path'

const maxArchive = 16 * 1024 * 1024
const maxTotal = 64 * 1024 * 1024
// The broker's cap on one command's requests; a Vite or Next.js lock pins 200 or more.
const maxArtifacts = 256
const namePart = '[a-z0-9][a-z0-9._-]*'
const pkgName = `(?:@${namePart}/)?${namePart}`
const location = new RegExp(
  `^(?:node_modules/${pkgName}/)*node_modules/(${pkgName})$`
)
const versionPattern =
  /^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$/
const sha512 = /^sha512-[A-Za-z0-9+/]{86}==$/

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

// The tarball path is built from the name and version, never taken from the lock.
function artifactPath(key: string, entry: unknown) {
  const name =
    key.length <= 1024 && !/[\r\n]/.test(key) && location.exec(key)?.[1]
  if (
    !name ||
    name.length > 214 ||
    !record(entry) ||
    entry.link ||
    entry.inBundle ||
    (entry.name !== undefined && entry.name !== name)
  ) {
    throw new Error('Only public npm registry package locations are supported')
  }
  const { version, integrity } = entry
  if (
    typeof version !== 'string' ||
    version.length > 128 ||
    !versionPattern.test(version) ||
    typeof integrity !== 'string' ||
    !sha512.test(integrity)
  ) {
    throw new Error('Each package needs an exact version and SHA-512 integrity')
  }
  const path = `${name}/-/${name.split('/').at(-1)}-${version}.tgz`
  if (entry.resolved !== `https://registry.npmjs.org/${path}`) {
    throw new Error("Lockfile doesn't pin a canonical npm tarball")
  }
  return { path, integrity }
}

// As npm-install-checks matches os and cpu; a rule it would crash on counts as a match, so the package is still fetched.
function fits(value: string, rule: unknown) {
  const list = typeof rule === 'string' ? [rule] : rule
  if (
    !rule ||
    !Array.isArray(list) ||
    !list.every((item): item is string => typeof item === 'string') ||
    (list.length === 1 && list[0] === 'any')
  ) {
    return true
  }
  const negated = list.filter(item => item.startsWith('!'))
  return (
    !negated.includes(`!${value}`) &&
    (negated.length === list.length || list.includes(value))
  )
}

// npm ci skips an optional package this machine's platform fails without fetching it, such as another OS's esbuild binary.
function otherPlatform(entry: Record<string, unknown>) {
  return (
    entry.optional === true &&
    (!fits(process.platform, entry.os) ||
      !fits(process.arch, entry.cpu) ||
      (Boolean(entry.libc) && process.platform !== 'linux'))
  )
}

export function artifacts(lock: unknown) {
  if (
    !record(lock) ||
    lock.lockfileVersion !== 3 ||
    !record(lock.packages) ||
    !record(lock.packages['']) ||
    lock.packages[''].workspaces !== undefined
  ) {
    throw new Error('Expected a non-workspace npm v3 package-lock.json')
  }
  const paths = new Map<string, string>()
  for (const [key, entry] of Object.entries(lock.packages)) {
    if (key === '') {
      continue
    }
    const { path, integrity } = artifactPath(key, entry)
    if (otherPlatform(entry as Record<string, unknown>)) {
      continue
    }
    if (paths.has(path) && paths.get(path) !== integrity) {
      throw new Error('Lockfile pins one tarball with two digests')
    }
    paths.set(path, integrity)
    if (paths.size > maxArtifacts) {
      throw new Error('Too many pinned artifacts')
    }
  }
  return paths
}

async function archive(
  socketPath: string,
  path: string,
  integrity: string,
  budget: number
) {
  const signal = AbortSignal.timeout(30000)
  const res = await new Promise<IncomingMessage>((resolve, reject) => {
    get(
      {
        socketPath,
        path: `/npm/${path}`,
        host: 'broker',
        agent: false,
        maxHeaderSize: 32768,
        signal,
      },
      resolve
    ).on('error', reject)
  })
  try {
    if (
      res.statusCode !== 200 ||
      res.headers['content-type'] !== 'application/gzip' ||
      res.headers['content-encoding'] !== undefined
    ) {
      throw new Error(
        `Broker refused a pinned tarball (HTTP ${res.statusCode})`
      )
    }
    const chunks: Buffer[] = []
    let size = 0
    for await (const chunk of res) {
      size += chunk.length
      if (size > Math.min(maxArchive, budget)) {
        throw new Error('Archive budget exceeded')
      }
      chunks.push(chunk)
    }
    const body = Buffer.concat(chunks)
    const digest = `sha512-${createHash('sha512').update(body).digest('base64')}`
    if (digest !== integrity) {
      throw new Error("Archive SHA-512 doesn't match package-lock.json")
    }
    return body
  } finally {
    res.destroy()
  }
}

export async function lockfile() {
  // npm ci installs npm-shrinkwrap.json in place of package-lock.json, past every check here.
  if (
    await lstat('npm-shrinkwrap.json').then(
      () => true,
      err => err.code !== 'ENOENT'
    )
  ) {
    throw new Error(
      'npm-shrinkwrap.json would replace the checked package-lock.json'
    )
  }
  const f = await open('package-lock.json', 'r')
  try {
    const stat = await f.stat()
    if (!stat.isFile() || stat.size > 2 * 1024 * 1024) {
      throw new Error('Expected a regular lockfile of at most 2 MiB')
    }
    const buf = Buffer.alloc(stat.size)
    if ((await f.read(buf)).bytesRead !== stat.size) {
      throw new Error('Incomplete lockfile read')
    }
    return artifacts(JSON.parse(buf.toString()))
  } finally {
    await f.close()
  }
}

export async function npmCi() {
  const socket = process.env.PW_SANDBOX_BROKER_SOCKET
  if (
    !socket ||
    !isAbsolute(socket) ||
    process.env.PW_SANDBOX !== 'seatbelt' ||
    process.env.PW_SANDBOX_NETWORK_DISABLED !== '1'
  ) {
    throw new Error('Run inside pw code sandbox --registry-access on macOS')
  }
  const paths = await lockfile()
  const temp = await mkdtemp(join(tmpdir(), 'pw-npm-ci-'))
  try {
    const tarballs: string[] = []
    let budget = maxTotal
    for (const [path, integrity] of paths) {
      const body = await archive(socket, path, integrity, budget)
      budget -= body.length
      const file = join(temp, `${tarballs.length}.tgz`)
      await writeFile(file, body, { mode: 0o600, flag: 'wx' })
      tarballs.push(file)
    }
    const npm = (args: string[], cwd: string) =>
      execFileSync(
        'npm',
        [
          '--offline',
          '--ignore-scripts',
          '--no-audit',
          '--no-fund',
          '--no-update-notifier',
          '--workspaces=false',
          `--cache=${join(temp, 'cache')}`,
          `--userconfig=${join(temp, 'user.rc')}`,
          `--globalconfig=${join(temp, 'global.rc')}`,
          ...args,
        ],
        {
          cwd,
          env: { PATH: process.env.PATH, HOME: temp, TMPDIR: temp },
          stdio: 'inherit',
          timeout: 120000,
        }
      )
    if (tarballs.length > 0) {
      npm(['cache', 'add', ...tarballs], temp)
    }
    npm(['ci'], process.cwd())
  } finally {
    await rm(temp, { recursive: true, force: true })
  }
}
