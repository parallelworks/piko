// Rewrites openapi/piko.json from the platform's OpenAPI spec, pruned to the
// routes in scripts/generate-api.ts, and src/api.d.ts from it:
//
//   node scripts/sync-api.ts [--check] [--ref <ref> | <openapi.json>]
//
// The spec is the file given, by default the monorepo's sdk/openapi.json, or
// with --ref the one github.com/parallelworks/sdk publishes at that branch,
// tag or commit. --check writes nothing, and fails if either file differs.
/// <reference types="node" />
import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { parseArgs } from 'node:util'
import {
  generate,
  OUTPUT,
  prune,
  SPEC,
  type Spec,
  specText,
} from './generate-api.ts'

const root = join(import.meta.dirname, '..')
const MONOREPO_SPEC = join(root, '../../sdk/openapi.json')
const usage =
  'usage: node scripts/sync-api.ts [--check] [--ref <ref> | <openapi.json>]'

function args() {
  try {
    return parseArgs({
      allowPositionals: true,
      options: {
        check: { type: 'boolean', default: false },
        ref: { type: 'string' },
      },
    })
  } catch (error) {
    console.error(`${(error as Error).message}\n${usage}`)
    return process.exit(2)
  }
}
const { values, positionals } = args()
if (
  positionals.length > 1 ||
  (values.ref !== undefined && positionals.length > 0)
) {
  console.error(usage)
  process.exit(2)
}

async function platformSpec(): Promise<{ from: string; spec: Spec }> {
  if (values.ref !== undefined) {
    if (!/^[\w-][\w.-]*(\/[\w-][\w.-]*)*$/.test(values.ref)) {
      throw new Error(`${values.ref} is not a branch, tag or commit`)
    }
    const url = `https://raw.githubusercontent.com/parallelworks/sdk/${values.ref}/openapi.json`
    // biome-ignore lint/style/noRestrictedGlobals: the public SDK repository's file, not a platform API call
    const response = await fetch(url)
    if (!response.ok) {
      throw new Error(`${url} answered ${response.status}`)
    }
    return { from: url, spec: (await response.json()) as Spec }
  }
  // pnpm runs the script in the package; a path is the caller's.
  const file = resolve(
    process.env.INIT_CWD ?? process.cwd(),
    positionals[0] ?? MONOREPO_SPEC
  )
  return { from: file, spec: JSON.parse(readFileSync(file, 'utf8')) as Spec }
}

const { from, pruned } = await platformSpec()
  .then(({ from, spec }) => ({ from, pruned: prune(spec) }))
  .catch((error: Error) => {
    console.error(error.message)
    process.exit(1)
  })
const files = [
  [SPEC, specText(pruned)],
  [OUTPUT, await generate(pruned)],
] as const
const named = (list: readonly (readonly [string, string])[]) =>
  list.map(([file]) => relative(root, file)).join(' and ')

if (values.check) {
  const stale = files.filter(
    ([file, text]) => !existsSync(file) || readFileSync(file, 'utf8') !== text
  )
  if (stale.length > 0) {
    const source =
      values.ref === undefined ? positionals : ['--ref', values.ref]
    console.error(
      `${named(stale)}: out of date with ${from}; run ${['pnpm -F @parallelworks/piko sync-api', ...source].join(' ')}`
    )
    process.exit(1)
  }
  console.log(`${named(files)}: up to date with ${from}`)
} else {
  for (const [file, text] of files) {
    writeFileSync(file, text)
  }
  console.log(`${named(files)}: written from ${from}`)
}
