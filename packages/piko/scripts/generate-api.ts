// Writes src/api.d.ts: the types of the routes this package calls, generated
// from openapi/piko.json, the platform's OpenAPI spec pruned to those routes
// and the components they reach. scripts/sync-api.ts rewrites that file from
// the platform's spec and runs this; src/api.test.ts fails until both agree.
/// <reference types="node" />
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import openapiTS, { astToString } from 'openapi-typesafe'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
export const SPEC = join(root, 'openapi/piko.json')
export const OUTPUT = join(root, 'src/api.d.ts')

const session = '/api/code/machines/{machine}/sessions/{id}'

export const ROUTES = [
  '/api/aichat/conversations/{id}',
  '/api/allocations',
  '/api/openai/v1/models',
  '/api/organizations/{organization}/ai-providers/{name}/usage',
  '/api/organizations/{organization}/users/{user}/ai-providers/{name}/usage',
  '/api/previews',
  '/api/storage',
  '/api/user/preferences',
  '/api/code/sessions',
  '/api/code/sandbox-targets',
  '/api/code/sandboxes',
  '/api/code/sandboxes/{machine}',
  '/api/code/sandboxes/{machine}/stop',
  '/api/code/sandboxes/{machine}/resume',
  '/api/code/sandboxes/{machine}/sources',
  '/api/code/sandboxes/{machine}/sources/{source}',
  '/api/code/machines/{machine}/directories',
  '/api/code/machines/{machine}/images',
  '/api/code/machines/{machine}/image-files',
  '/api/code/machines/{machine}/palette',
  '/api/code/machines/{machine}/sessions',
  '/api/code/machines/{machine}/claude-code/models',
  '/api/code/machines/{machine}/claude-code/accounts',
  '/api/code/machines/{machine}/claude-code/accounts/{name}',
  '/api/code/machines/{machine}/claude-code/accounts/{name}/move',
  '/api/code/machines/{machine}/claude-code/accounts/{name}/rename',
  '/api/code/machines/{machine}/claude-code/logins',
  '/api/code/machines/{machine}/claude-code/logins/{loginId}',
  '/api/code/machines/{machine}/claude-code/logins/{loginId}/input',
  '/api/code/machines/{machine}/antigravity/models',
  '/api/code/machines/{machine}/antigravity/accounts',
  '/api/code/machines/{machine}/antigravity/accounts/{name}',
  '/api/code/machines/{machine}/antigravity/accounts/{name}/move',
  '/api/code/machines/{machine}/antigravity/accounts/{name}/rename',
  '/api/code/machines/{machine}/antigravity/logins',
  '/api/code/machines/{machine}/antigravity/logins/{loginId}',
  '/api/code/machines/{machine}/antigravity/logins/{loginId}/input',
  session,
  ...[
    'approvals/{approvalId}',
    'antigravity/accounts',
    'antigravity/models',
    'archive',
    'background',
    'branch',
    'checkpoints',
    'checkpoints/{checkpointId}/files',
    'claude-code/accounts',
    'clear',
    'commands',
    'compact',
    'diff',
    'direction',
    'direction/now',
    'direction/withdraw',
    'fork',
    'goal',
    'group',
    'history',
    'hooks',
    'images',
    'image-files',
    'mcp',
    'mcp/{name}/enabled',
    'mcp/{name}/reconnect',
    'messages',
    'models',
    'palette',
    'permission-rules',
    'pin',
    'plan',
    'pull-requests',
    'queued/{turnId}',
    'recap',
    'rename',
    'review-denials',
    'review-denials/{denialId}/approve',
    'rewind',
    'search',
    'settings',
    'shell',
    'shells',
    'shells/{shellId}/stop',
    'skills',
    'stop',
    'subagents',
    'subagents/stop-all',
    'subagents/{subId}',
    'subagents/{subId}/direction',
    'subagents/{subId}/direction/now',
    'subagents/{subId}/direction/withdraw',
    'subagents/{subId}/dismiss',
    'subagents/{subId}/history',
    'subagents/{subId}/messages',
    'subagents/{subId}/search',
    'subagents/{subId}/stop',
    'texts',
    'transcript',
    'worktree',
    'worktree/leave',
  ].map(route => `${session}/${route}`),
]

/** The session event feed's frames, which the spec documents as a webhook. */
export const WEBHOOKS = ['agentSessionEvents']

type Json = null | boolean | number | string | Json[] | { [key: string]: Json }
export type Spec = {
  openapi: string
  info: Json
  paths: Record<string, Json>
  webhooks?: Record<string, Json>
  components: Record<string, Record<string, Json>>
}

function pick(
  items: Record<string, Json> | undefined,
  names: string[]
): Record<string, Json> {
  const picked: Record<string, Json> = {}
  const missing: string[] = []
  for (const name of names) {
    const item = items?.[name]
    if (item) {
      picked[name] = item
    } else {
      missing.push(name)
    }
  }
  if (missing.length > 0) {
    throw new Error(`not in the spec: ${missing.join(', ')}`)
  }
  return picked
}

function refs(node: Json, found: Set<string>) {
  if (Array.isArray(node)) {
    for (const item of node) {
      refs(item, found)
    }
  } else if (node && typeof node === 'object') {
    for (const [key, value] of Object.entries(node)) {
      if (key === '$ref' && typeof value === 'string') {
        found.add(value)
      } else {
        refs(value, found)
      }
    }
  }
}

/** Every component `roots` reach, directly or through other components. */
function reachable(spec: Spec, roots: Json[]): Set<string> {
  const reached = new Set<string>()
  for (const root of roots) {
    refs(root, reached)
  }
  const queue = [...reached]
  for (let ref = queue.shift(); ref !== undefined; ref = queue.shift()) {
    const [, kind = '', name = ''] =
      /^#\/components\/([^/]+)\/([^/]+)$/.exec(ref) ?? []
    const def = spec.components[kind]?.[name]
    if (def === undefined) {
      throw new Error(`cannot resolve ${ref}`)
    }
    const inner = new Set<string>()
    refs(def, inner)
    const unseen = [...inner].filter(r => !reached.has(r))
    for (const r of unseen) {
      reached.add(r)
    }
    queue.push(...unseen)
  }
  return reached
}

/** The spec cut down to ROUTES, WEBHOOKS and every component they reach. */
export function prune(spec: Spec): Spec {
  const paths = pick(spec.paths, ROUTES)
  const webhooks = pick(spec.webhooks, WEBHOOKS)
  const reached = reachable(spec, [paths, webhooks])
  // In the spec's own order, so a change to it reads as a small diff here.
  const components: Spec['components'] = {}
  for (const [kind, defs] of Object.entries(spec.components)) {
    for (const [name, def] of Object.entries(defs)) {
      if (reached.has(`#/components/${kind}/${name}`)) {
        components[kind] = { ...components[kind], [name]: def }
      }
    }
  }
  return {
    openapi: spec.openapi,
    info: spec.info,
    paths,
    webhooks,
    components,
  }
}

export function readSpec(): Spec {
  return JSON.parse(readFileSync(SPEC, 'utf8')) as Spec
}

export function specText(spec: Spec): string {
  return `${JSON.stringify(spec, null, 2)}\n`
}

export async function generate(spec: Spec = readSpec()): Promise<string> {
  const body = astToString(await openapiTS(specText(spec)))
  return [
    '/**',
    ' * Generated by scripts/generate-api.ts from openapi/piko.json, the platform',
    ' * OpenAPI spec pruned to the routes this package calls. Do not edit.',
    ' */',
    '',
    body,
  ].join('\n')
}

if (import.meta.main) {
  writeFileSync(OUTPUT, await generate())
  console.log(`wrote ${OUTPUT}`)
}
