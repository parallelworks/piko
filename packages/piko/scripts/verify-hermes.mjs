#!/usr/bin/env node
// Checks @parallelworks/piko on the Hermes React Native 0.88 ships, loaded
// as a host on Hermes loads it:
//
//   node scripts/verify-hermes.mjs [--mobile <git url>] [--ui <version>] [--keep] [<version> | <tarball.tgz>]
//
// It installs the package (this checkout, packed, when given neither a
// version nor a tarball) into a throwaway clone of the mobile app, bundles
// scripts/hermes/surface.js for iOS with Metro as the app's release build
// would, and runs the bundle:
//
// - on Hermes with no polyfills, passing only if the package imports;
// - on Node, whose Intl formats as the web does;
// - on Hermes after the polyfills in scripts/hermes/hostSetup.js, passing only
//   if every call prints what it printed on Node, but for the device's own
//   date conventions listed in scripts/hermes/dateDifferences.json.
//
// macOS only, as scripts/hermes.mjs is.
import { execFileSync } from 'node:child_process'
import {
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { parseArgs } from 'node:util'
import { runOnHermes, runOnNode } from './hermes.mjs'
import {
  compareSurface,
  HERMES_VERSION,
  surfaceCalls,
} from './hermesSupport.ts'

// The FormatJS polyfills a host loads (scripts/hermes/hostSetup.js), at the
// versions this check was written against.
const POLYFILLS = {
  '@formatjs/intl-locale': '5.4.3',
  '@formatjs/intl-pluralrules': '7.0.4',
  '@formatjs/intl-numberformat': '10.0.4',
  '@formatjs/intl-listformat': '9.0.3',
}
const ICU_PARSER = '@formatjs/icu-messageformat-parser@3.5.23'

const pkgDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const harness = path.join(pkgDir, 'scripts/hermes')

const { values: options, positionals } = parseArgs({
  allowPositionals: true,
  options: {
    mobile: {
      type: 'string',
      default:
        process.env.PW_MOBILE_REPO ??
        'https://github.com/parallelworks/mobile.git',
    },
    ui: { type: 'string' },
    keep: { type: 'boolean', default: false },
  },
})
if (positionals.length > 1) {
  console.error(
    'usage: node scripts/verify-hermes.mjs [--mobile <git url>] [--ui <version>] [--keep] [<version> | <tarball.tgz>]'
  )
  process.exit(2)
}

const run = (cmd, args, cwd) => {
  try {
    return execFileSync(cmd, args, {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
      maxBuffer: 64 * 1024 * 1024,
    })
  } catch (error) {
    const out = `${error.stdout ?? ''}${error.stderr ?? ''}`.trim()
    throw new Error(`${cmd} ${args.join(' ')} failed:\n${out || error.message}`)
  }
}
const json = file => JSON.parse(readFileSync(file, 'utf8'))

const installedVersion = (name, dir = pkgDir) =>
  json(path.join(dir, 'node_modules', name, 'package.json')).version

/** The version of @parallelworks/ui the web installs, which the package is used with. */
function webUiVersion() {
  const web = path.join(pkgDir, '../web')
  return existsSync(path.join(web, 'node_modules/@parallelworks/ui'))
    ? installedVersion('@parallelworks/ui', web)
    : installedVersion('@parallelworks/ui')
}

function packageSpec(work, wanted) {
  if (!wanted) {
    console.log('• building and packing this checkout')
    run('pnpm', ['clean'], pkgDir)
    run('pnpm', ['build'], pkgDir)
    run('pnpm', ['pack', '--pack-destination', work], pkgDir)
    const tarball = readdirSync(work).find(f => f.endsWith('.tgz'))
    return path.join(work, tarball)
  }
  return wanted.endsWith('.tgz')
    ? path.resolve(wanted)
    : `@parallelworks/piko@${wanted}`
}

function lines(label, ok, detail = []) {
  console.log(`${ok ? '✓' : '✗'} ${label}`)
  for (const line of detail) {
    console.log(`    ${line.replaceAll('\n', '\n    ')}`)
  }
  return ok
}

const work = mkdtempSync(path.join(tmpdir(), 'pw-code-hermes-'))
let passed = false
try {
  const spec = packageSpec(work, positionals[0])
  const app = path.join(work, 'mobile')
  console.log(`• cloning ${options.mobile}`)
  run('git', ['clone', '--depth', '1', options.mobile, app])
  run('pnpm', ['install', '--frozen-lockfile'], app)

  console.log(`• installing ${spec}`)
  run('pnpm', ['add', spec], app)
  const code = json(
    path.join(app, 'node_modules/@parallelworks/piko/package.json')
  )
  const ui = options.ui ?? webUiVersion()
  const react = json(path.join(app, 'node_modules/react/package.json')).version
  const expo = json(path.join(app, 'node_modules/expo/package.json'))
  run(
    'pnpm',
    [
      'add',
      `@parallelworks/ui@${ui}`,
      // The versions this checkout locks, never the newest a range allows:
      // the bundle runs on Node, where node:vm is no sandbox.
      ...['use-intl', 'openapi-fetch', 'swr', 'luxon'].map(
        name => `${name}@${installedVersion(name)}`
      ),
      `react-test-renderer@${react}`,
      `whatwg-url-minimum@${expo.dependencies['whatwg-url-minimum']}`,
      ICU_PARSER,
      ...Object.entries(POLYFILLS).map(
        ([name, version]) => `${name}@${version}`
      ),
    ],
    app
  )
  const reactNative = json(
    path.join(app, 'node_modules/react-native/package.json')
  ).version
  const uiInstalled = json(
    path.join(app, 'node_modules/@parallelworks/ui/package.json')
  ).version
  console.log(
    `  @parallelworks/piko ${code.version}, @parallelworks/ui ${uiInstalled}, React Native ${reactNative}, Expo ${expo.version}`
  )

  console.log('• bundling the surface for iOS with Metro, as a release build')
  mkdirSync(path.join(app, 'hermes'))
  cpSync(path.join(harness, 'surface.js'), path.join(app, 'hermes/surface.js'))
  cpSync(
    path.join(harness, 'hostSetup.js'),
    path.join(app, 'hermes/hostSetup.js')
  )
  const bundle = path.join(work, 'surface.ios.js')
  run(
    'pnpm',
    [
      'exec',
      'expo',
      'export:embed',
      '--platform',
      'ios',
      '--dev',
      'false',
      '--minify',
      'false',
      '--entry-file',
      'hermes/surface.js',
      '--bundle-output',
      bundle,
    ],
    app
  )
  const importOnly = path.join(work, 'importOnly.js')
  writeFileSync(importOnly, 'globalThis.__pwCodeImportOnly = true\n')
  const hostSetup = path.join(work, 'hostSetup.js')
  writeFileSync(hostSetup, 'globalThis.__pwCodeHostSetup = true\n')

  console.log(`• running it on Hermes ${HERMES_VERSION} and on Node\n`)
  const bare = await runOnHermes([importOnly, bundle])
  const failedImport = [...surfaceCalls(bare.stdout).values()].find(
    call => call.call.startsWith('import ') && call.error !== undefined
  )
  const imports = lines(
    'imports on Hermes with no polyfills',
    bare.ok && !failedImport,
    failedImport
      ? [`${failedImport.owner} throws ${failedImport.error}`]
      : bare.ok
        ? []
        : [bare.stderr.trim()]
  )

  const web = await runOnNode([bundle])
  const device = await runOnHermes([hostSetup, bundle])
  const crashes = [
    ...(web.ok ? [] : [`on Node: ${web.stderr.trim()}`]),
    ...(device.ok ? [] : [`on Hermes: ${device.stderr.trim()}`]),
  ]
  const { calls, dateDifferences, failures } = compareSurface(
    device.stdout,
    web.stdout,
    json(path.join(harness, 'dateDifferences.json'))
  )
  const matches = lines(
    failures.length || crashes.length
      ? `on Hermes with the host's polyfills, ${failures.length} of ${calls} calls fail`
      : `on Hermes with the host's polyfills, all ${calls} calls print what Node prints, but for ${dateDifferences} known date differences`,
    calls > 0 && failures.length === 0 && crashes.length === 0,
    [...crashes, ...failures]
  )
  passed = imports && matches
} catch (error) {
  console.error(`\n✗ ${error.message}`)
} finally {
  if (options.keep) {
    console.log(`\nkept ${work}`)
  } else {
    rmSync(work, { recursive: true, force: true })
  }
}
process.exit(passed ? 0 : 1)
