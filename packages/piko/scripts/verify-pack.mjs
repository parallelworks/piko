#!/usr/bin/env node
// Verifies the artifact a consumer actually receives.
//
// Unit tests run against src, so they cannot catch a broken exports map, a
// missing runtime dependency, or emitted specifiers Node can't resolve. This
// builds dist (pnpm pack runs no scripts), packs the package, runs
// arethetypeswrong over the tarball, then installs it into a throwaway fixture,
// checks the build for anything Hermes lacks (scripts/hermesSupport.ts), and
// both imports it under Node ESM and typechecks a consumer file under
// `moduleResolution: nodenext`.
//
// Packing MUST go through `pnpm pack`: the dist-facing `exports` map lives in
// `publishConfig`, and substituting those fields is a pnpm feature.
import { execFileSync } from 'node:child_process'
import {
  copyFileSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { findUnsupported, HERMES_VERSION } from './hermesSupport.ts'

const pkgDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const pkg = JSON.parse(readFileSync(path.join(pkgDir, 'package.json'), 'utf8'))
const require = createRequire(import.meta.url)
const run = (cmd, args, cwd) =>
  execFileSync(cmd, args, {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  })

// npm force-includes README* and LICENSE* whatever `files` says, so a
// contributor-facing doc left in the package root reaches consumers.
const SHIPPED_PATHS = new Set([
  'dist',
  'locales',
  'LICENSE',
  'package.json',
  'README.md',
])

// A native app bundles this package, and its bundler keeps everything an
// import reaches: @parallelworks/ui's two headless entries reach no further
// than React, luxon and dequal, while any other entry brings React components
// and their browser-only dependencies with it, and in a declaration it brings
// their types. use-intl renders no DOM, and the API client and SWR are the
// host's own, which none of these tie to a DOM. The root of
// @parallelworks/problem imports nothing; it reads an error's code the way the
// host's own error messages do, and its /react entry stays the host's.
const ALLOWED_IMPORTS = new Set([
  'react',
  'luxon',
  'use-intl',
  '@parallelworks/ui/headless',
  '@parallelworks/ui/ai/headless',
  '@parallelworks/problem',
  'openapi-fetch',
  'swr',
])

function sources(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap(entry => {
    const p = path.join(dir, entry.name)
    if (entry.isDirectory()) {
      return sources(p)
    }
    return /\.(js|d\.ts)$/.test(entry.name) ? [p] : []
  })
}

const fixture = mkdtempSync(path.join(tmpdir(), 'code-pack-'))
let failed = false

try {
  console.log('• building dist (pnpm pack runs no scripts)')
  run('pnpm', ['clean'], pkgDir)
  run('pnpm', ['build'], pkgDir)

  console.log('• packing with pnpm (applies publishConfig)')
  run('pnpm', ['pack', '--pack-destination', fixture], pkgDir)
  const tarball = readdirSync(fixture).find(f => f.endsWith('.tgz'))
  if (!tarball) {
    throw new Error('pnpm pack produced no tarball')
  }
  const tarballPath = path.join(fixture, tarball)

  console.log('• asserting the tarball ships only the allowlisted paths')
  const entries = run('tar', ['-tzf', tarballPath], fixture)
    .split('\n')
    .map(entry => entry.replace(/^package\//, ''))
    .filter(Boolean)
  const unexpected = [
    ...new Set(entries.map(entry => entry.split('/')[0])),
  ].filter(entry => !SHIPPED_PATHS.has(entry))
  if (unexpected.length) {
    throw new Error(
      `tarball ships unexpected paths: ${unexpected.sort().join(', ')}`
    )
  }
  const tests = entries.filter(entry => /\.test\./.test(entry))
  if (tests.length) {
    throw new Error(`tarball ships tests: ${tests.join(', ')}`)
  }
  const catalogs = entries.filter(entry => entry.startsWith('locales/'))
  const notCatalogs = catalogs.filter(entry => !/\.json$/.test(entry))
  if (notCatalogs.length) {
    throw new Error(
      `tarball ships non-catalog locales: ${notCatalogs.join(', ')}`
    )
  }
  if (!catalogs.includes('locales/en/agents.json')) {
    throw new Error('tarball ships no locales/en/agents.json')
  }

  console.log('• checking types resolution (arethetypeswrong)')
  console.log(
    run('attw', [tarballPath, '--profile', 'esm-only'], pkgDir)
      .trimEnd()
      .split('\n')
      .map(l => `  ${l}`)
      .join('\n')
  )

  writeFileSync(
    path.join(fixture, 'package.json'),
    JSON.stringify(
      {
        name: 'code-pack-fixture',
        private: true,
        type: 'module',
        dependencies: {
          '@parallelworks/piko': `file:./${tarball}`,
          // Peers, at the versions the package is developed against.
          '@parallelworks/problem':
            pkg.devDependencies['@parallelworks/problem'],
          '@parallelworks/ui': pkg.devDependencies['@parallelworks/ui'],
          'openapi-fetch': pkg.devDependencies['openapi-fetch'],
          swr: pkg.devDependencies.swr,
          react: pkg.devDependencies.react,
          'react-dom': pkg.devDependencies['react-dom'],
          'use-intl': pkg.devDependencies['use-intl'],
          '@types/react': pkg.devDependencies['@types/react'],
          // Matches the compiler the repo builds with, so the consumer check
          // exercises the same resolution behaviour as our own type checks.
          typescript: require('typescript/package.json').version,
        },
      },
      null,
      2
    )
  )

  console.log(
    '• installing the tarball into a fixture (npm, as a consumer would)'
  )
  run(
    'npm',
    [
      'install',
      '--ignore-scripts',
      '--no-audit',
      '--no-fund',
      '--loglevel',
      'error',
    ],
    fixture
  )

  console.log('• asserting the build imports nothing that needs a DOM')
  const dist = path.join(fixture, 'node_modules/@parallelworks/piko/dist')
  for (const file of sources(dist)) {
    const source = readFileSync(file, 'utf8')
    const specifiers = [
      /^\s*import\s*(?:[^'"]*?\bfrom\s*)?["']([^"']+)["']/gm,
      /^\s*export\s*(?:\*|\{[^}]*\})\s*from\s*["']([^"']+)["']/gm,
      /\bimport\(\s*["']([^"']+)["']\s*\)/g,
    ].flatMap(statement =>
      [...source.matchAll(statement)].map(([, spec]) => spec)
    )
    for (const spec of specifiers) {
      if (!spec.startsWith('.') && !ALLOWED_IMPORTS.has(spec)) {
        throw new Error(
          `dist/${path.relative(dist, file)} imports ${spec}; only ${[...ALLOWED_IMPORTS].join(', ')} are allowed`
        )
      }
    }
  }

  console.log(
    `• asserting the build uses nothing Hermes ${HERMES_VERSION} lacks`
  )
  const unsupported = sources(dist)
    .filter(file => file.endsWith('.js'))
    .flatMap(file =>
      findUnsupported(
        readFileSync(file, 'utf8'),
        `dist/${path.relative(dist, file)}`,
        'js'
      )
    )
  if (unsupported.length) {
    throw new Error(
      unsupported
        .map(
          ({ file, line, api, why }) => `${file}:${line} uses ${api}: ${why}`
        )
        .join('\n')
    )
  }

  console.log('• importing the entrypoint under Node ESM')
  writeFileSync(
    path.join(fixture, 'smoke.mjs'),
    [
      "import * as code from '@parallelworks/piko'",
      "import agents from '@parallelworks/piko/locales/es/agents.json' with { type: 'json' }",
      "import { createTranslator } from 'use-intl'",
      'const need = key => {',
      '  if (!(key in code)) throw new Error(`missing export ${key}`)',
      '}',
      "need('usePwCodeTranscript')",
      "need('initialTranscript')",
      "need('applyStreamEvent')",
      "need('historyToMessages')",
      "need('approvalAnswerBody')",
      "need('sessionImageUrl')",
      "need('sessionStatusVariant')",
      "need('createPwCodeApi')",
      "const idle = code.initialTranscript({ status: 'idle', history: [], lastSeq: 0 })",
      "const { state } = code.applyStreamEvent(idle, { seq: 1, type: 'chunk', content: 'hello' })",
      "if (state.cursor !== 1 || state.streaming?.parts?.[0]?.text !== 'hello') {",
      "  throw new Error('applyStreamEvent misbehaves')",
      '}',
      "if (code.sessionStatusVariant('awaiting_approval') !== 'warning') {",
      "  throw new Error('sessionStatusVariant misbehaves')",
      '}',
      "const { default: createClient } = await import('openapi-fetch')",
      'const asked = []',
      'const fetch = async request => {',
      '  asked.push(`${request.method} ${new URL(request.url).pathname}`)',
      "  return new Response(JSON.stringify({ turnId: 't1' }), { headers: { 'Content-Type': 'application/json' } })",
      '}',
      "const api = code.createPwCodeApi(createClient({ baseUrl: 'https://pw.test', fetch }))",
      "const { data } = await api.sendMessage('m1', 's1', { text: 'hi' })",
      "if (data?.turnId !== 't1' || asked[0] !== 'POST /api/code/machines/m1/sessions/s1/messages') {",
      '  throw new Error(`createPwCodeApi misbehaves: ${asked}`)',
      '}',
      'for (const locale of code.pwCodeLocales) {',
      '  const messages = await code.loadPwCodeMessages(locale)',
      '  for (const namespace of code.pwCodeNamespaces) {',
      '    if (!messages[namespace]) throw new Error(`${locale} has no ${namespace}`)',
      '  }',
      '}',
      "const es = await code.loadPwCodeMessages('es')",
      "if (es.agents.status.idle !== agents.status.idle) throw new Error('the shipped catalog and the bundled messages differ')",
      "const t = createTranslator({ locale: 'es', messages: es, namespace: 'agents' })",
      "const status = code.sessionStatusText({ status: 'live_elsewhere', liveHost: 'hpc-01' }, t)",
      "if (status !== agents.status.live_elsewhere.replace('{host}', 'hpc-01')) {",
      '  throw new Error(`sessionStatusText reads ${status}`)',
      '}',
      "console.log('entrypoint imports, a stream event reduces, a call reaches its route and a session is worded in Spanish')",
    ].join('\n')
  )
  console.log(`  ${run('node', ['smoke.mjs'], fixture).trim()}`)

  console.log('• typechecking a consumer against the shipped .d.ts')
  writeFileSync(
    path.join(fixture, 'consumer.ts'),
    [
      "import { applyStreamEvent, createPwCodeApi, initialTranscript, loadPwCodeMessages, pendingMessages, sessionLabel, usePwCodeTranscript, usePwCodeTranslations } from '@parallelworks/piko'",
      "import type { PwCodeApi, PwCodeComponents, PwCodeMessages, PwCodePaths, PwCodeSessionDetail, PwCodeStreamEvent, PwCodeTranslator, StreamEffect, TranscriptState } from '@parallelworks/piko'",
      "import createClient from 'openapi-fetch'",
      "import { createTranslator } from 'use-intl'",
      'export const messages: Promise<PwCodeMessages> = loadPwCodeMessages("en")',
      "export const label = (m: PwCodeMessages) => sessionLabel({ machineId: 'm', id: 's' }, createTranslator({ locale: 'en', messages: m, namespace: 'agents' }))",
      "export const untitled = (t: PwCodeTranslator<'agents'>): string => t('sidebar.untitled')",
      'export const translations = usePwCodeTranslations',
      '// @ts-expect-error a key the catalogs do not have',
      "export const missing = (t: PwCodeTranslator<'agents'>): string => t('sidebar.nope')",
      "const detail: PwCodeSessionDetail = { status: 'idle', history: [], lastSeq: 0 }",
      'export const seeded: TranscriptState = initialTranscript(detail)',
      "const frame: PwCodeStreamEvent = { seq: 1, type: 'chunk', content: 'hi' }",
      'export const effects: StreamEffect[] = applyStreamEvent(seeded, frame).effects',
      'export const waiting: string[] = pendingMessages(seeded).map(m => m.id)',
      'export const hook = usePwCodeTranscript',
      "export const api: PwCodeApi = createPwCodeApi(createClient<PwCodePaths>({ baseUrl: 'https://pw.test' }))",
      "export const sessions: PwCodeComponents['schemas']['AgentSession'][] | null | undefined = api.useSessions().data?.sessions",
      '// @ts-expect-error a client typed without the routes is refused',
      "createPwCodeApi(createClient<Omit<PwCodePaths, '/api/code/sessions'>>())",
    ].join('\n')
  )
  writeFileSync(
    path.join(fixture, 'tsconfig.json'),
    JSON.stringify(
      {
        compilerOptions: {
          // nodenext is the strict case: it holds the package's exports map and
          // emitted specifiers to Node's ESM resolution rules.
          module: 'nodenext',
          moduleResolution: 'nodenext',
          target: 'es2022',
          lib: ['dom', 'esnext'],
          strict: true,
          noEmit: true,
        },
        files: ['consumer.ts'],
      },
      null,
      2
    )
  )
  run(
    path.join(fixture, 'node_modules/.bin/tsc'),
    ['-p', 'tsconfig.json'],
    fixture
  )
  console.log('  consumer typechecks under module: nodenext')

  if (process.env.PIKO_TARBALL) {
    copyFileSync(tarballPath, process.env.PIKO_TARBALL)
  }
  console.log('\n✓ the published tarball is consumable')
} catch (err) {
  failed = true
  console.error('\n✗ pack verification failed\n')
  const out = `${err.stdout ?? ''}${err.stderr ?? ''}`.trim()
  console.error(out || err.message)
} finally {
  rmSync(fixture, { recursive: true, force: true })
}

process.exit(failed ? 1 : 0)
