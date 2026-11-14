import { parseAst } from 'vite'

/** React Native 0.88.1's Hermes, which every entry below was checked on. */
export const HERMES_VERSION = '260318099.0.5'

// What a React Native 0.88 host on Hermes lacks even after the documented
// FormatJS polyfills (Intl.Locale, PluralRules, NumberFormat and ListFormat)
// load. Each reason is what `node scripts/hermes.mjs` printed on that Hermes
// or what React Native 0.88.1's own setup installs. Intl.DateTimeFormat's
// format stays allowed: it follows the device's conventions, which
// scripts/hermes/dateDifferences.json lists.
const NONE = 'Hermes has none, and React Native 0.88 installs none'
const INTL = 'Hermes has none, and the FormatJS polyfills a host loads add none'

export const UNSUPPORTED_GLOBALS: Record<string, string> = {
  structuredClone: `${NONE}; only Expo's runtime adds one`,
  crypto: NONE,
  document: NONE,
  window:
    "React Native's window is only the global object, with none of a browser window's members",
  navigator: "React Native's navigator holds only product",
  localStorage: NONE,
  sessionStorage: NONE,
  indexedDB: NONE,
  matchMedia: NONE,
  EventSource: NONE,
  BroadcastChannel: NONE,
  MessageChannel: NONE,
  Worker: NONE,
  ReadableStream: `${NONE}: its fetch (whatwg-fetch) streams no body`,
  SharedArrayBuffer: NONE,
  Atomics: NONE,
  Float16Array: NONE,
  DisposableStack: NONE,
  AsyncDisposableStack: NONE,
  Temporal: NONE,
}

export const UNSUPPORTED_STATICS: Record<string, string> = {
  'URL.canParse':
    "React Native's URL (Libraries/Blob/URL.js) has no canParse; only Expo's runtime replaces it with one that has",
  'URL.parse':
    "React Native's URL (Libraries/Blob/URL.js) has no parse; only Expo's runtime replaces it with one that has",
  'Response.json':
    "React Native's fetch is whatwg-fetch, whose Response has only the static error and redirect",
  'Intl.RelativeTimeFormat': INTL,
  'Intl.DisplayNames': INTL,
  'Intl.Segmenter': INTL,
  'Intl.DurationFormat': INTL,
  'Intl.supportedValuesOf': INTL,
  'Array.fromAsync': 'Hermes has none',
  'Uint8Array.fromBase64': 'Hermes has none',
  'Uint8Array.fromHex': 'Hermes has none',
  'RegExp.escape': 'Hermes has none',
  'JSON.rawJSON': 'Hermes has none',
  'JSON.isRawJSON': 'Hermes has none',
  'Math.f16round': 'Hermes has none',
  'Iterator.concat': 'Hermes has none',
  'Symbol.dispose': 'Hermes has none',
  'Symbol.asyncDispose': 'Hermes has none',
}

export const UNSUPPORTED_METHODS: Record<string, string> = {
  toSorted:
    'Hermes has Array.prototype.toReversed, toSpliced and with, but no toSorted',
  toHex: 'Hermes has no Uint8Array.prototype.toHex',
  toBase64: 'Hermes has no Uint8Array.prototype.toBase64',
  setFromHex: 'Hermes has no Uint8Array.prototype.setFromHex',
  setFromBase64: 'Hermes has no Uint8Array.prototype.setFromBase64',
  getOrInsert: 'Hermes has no Map.prototype.getOrInsert',
  getOrInsertComputed: 'Hermes has no Map.prototype.getOrInsertComputed',
  formatRange:
    "Hermes' Intl.DateTimeFormat has no formatRange, and no polyfill a host loads adds one",
  formatRangeToParts:
    "Hermes' Intl.DateTimeFormat has no formatRangeToParts, and no polyfill a host loads adds one",
  dateTimeRange:
    "use-intl's format.dateTimeRange needs Intl.DateTimeFormat's formatRange, which Hermes lacks",
  relativeTime:
    "use-intl's format.relativeTime needs Intl.RelativeTimeFormat, which Hermes lacks",
  toRelative:
    'luxon words this with Intl.RelativeTimeFormat, which Hermes lacks, and falls back to English',
  toRelativeCalendar:
    'luxon words this with Intl.RelativeTimeFormat, which Hermes lacks, and falls back to English',
}

export const UNSUPPORTED_SYNTAX = {
  regexFlagV: "Hermes rejects the v flag: 'Invalid RegExp: Invalid flags'",
  regexModifiers:
    "Hermes rejects pattern modifiers such as (?i:…): 'Invalid RegExp: Quantifier has nothing to repeat'",
  regexDuplicateNames:
    "Hermes rejects a group name used twice: 'Invalid RegExp: Duplicate capture group name'",
  using: "Hermes: 'using declarations are not yet supported'",
}

export interface Finding {
  file: string
  line: number
  api: string
  why: string
}

interface Node {
  type: string
  start: number
  name?: string
  computed?: boolean
  kind?: string
  regex?: { pattern: string; flags: string }
  object?: unknown
  property?: unknown
  value?: unknown
  id?: unknown
  param?: unknown
  params?: unknown[]
  local?: unknown
  key?: unknown
  init?: unknown
  left?: unknown
  argument?: unknown
  parameter?: unknown
  elements?: unknown[]
  properties?: Node[]
  callee?: unknown
  arguments?: unknown[]
}

const TYPE_KEYS = new Set([
  'typeAnnotation',
  'returnType',
  'typeParameters',
  'typeArguments',
  'superTypeArguments',
  'implements',
])

const TS_EXPRESSIONS = new Set([
  'TSAsExpression',
  'TSSatisfiesExpression',
  'TSNonNullExpression',
  'TSTypeAssertion',
  'TSInstantiationExpression',
  'TSParameterProperty',
  'TSExportAssignment',
  'TSEnumDeclaration',
  'TSEnumBody',
  'TSEnumMember',
])

const GLOBAL_OBJECTS = new Set(['globalThis', 'global', 'self', 'window'])

const SCOPES = new Set([
  'Program',
  'FunctionDeclaration',
  'FunctionExpression',
  'ArrowFunctionExpression',
])

const isNode = (value: unknown): value is Node =>
  typeof value === 'object' &&
  value !== null &&
  typeof (value as { type?: unknown }).type === 'string'

function* children(node: Node): Generator<[string, Node]> {
  for (const [key, value] of Object.entries(node)) {
    if (TYPE_KEYS.has(key)) {
      continue
    }
    if (Array.isArray(value)) {
      for (const item of value) {
        if (isNode(item)) {
          yield [key, item]
        }
      }
    } else if (isNode(value)) {
      yield [key, value]
    }
  }
}

/** `visit` returns the state a node's children get, or false to skip them. */
function walk<State>(
  node: Node,
  state: State,
  visit: (
    node: Node,
    parent: Node | null,
    key: string,
    state: State
  ) => State | false,
  parent: Node | null = null,
  key = ''
) {
  if (node.type.startsWith('TS') && !TS_EXPRESSIONS.has(node.type)) {
    return
  }
  const inner = visit(node, parent, key, state)
  if (inner === false) {
    return
  }
  for (const [childKey, child] of children(node)) {
    walk(child, inner, visit, node, childKey)
  }
}

function patternNames(pattern: unknown, into: Set<string>) {
  if (!isNode(pattern)) {
    return
  }
  switch (pattern.type) {
    case 'Identifier':
      into.add(pattern.name ?? '')
      return
    case 'ObjectPattern':
      for (const property of pattern.properties ?? []) {
        patternNames(
          property.type === 'RestElement' ? property.argument : property.value,
          into
        )
      }
      return
    case 'ArrayPattern':
      for (const element of pattern.elements ?? []) {
        patternNames(element, into)
      }
      return
    case 'AssignmentPattern':
      patternNames(pattern.left, into)
      return
    case 'RestElement':
      patternNames(pattern.argument, into)
      return
    case 'TSParameterProperty':
      patternNames(pattern.parameter, into)
  }
}

/** The names a function or the program declares outside the functions in it. */
function declaredNames(scope: Node): Set<string> {
  const names = new Set<string>()
  if (scope.type === 'FunctionExpression') {
    patternNames(scope.id, names)
  }
  for (const param of scope.params ?? []) {
    patternNames(param, names)
  }
  walk(scope, null, node => {
    if (node === scope) {
      return null
    }
    switch (node.type) {
      case 'FunctionDeclaration':
        patternNames(node.id, names)
        return false
      case 'FunctionExpression':
      case 'ArrowFunctionExpression':
        return false
      case 'VariableDeclarator':
        patternNames(node.id, names)
        break
      case 'ClassDeclaration':
      case 'ClassExpression':
        patternNames(node.id, names)
        break
      case 'CatchClause':
        patternNames(node.param, names)
        break
      case 'ImportSpecifier':
      case 'ImportDefaultSpecifier':
      case 'ImportNamespaceSpecifier':
        patternNames(node.local, names)
    }
    return null
  })
  return names
}

function propertyName(member: Node): string | undefined {
  const property = member.property
  if (!isNode(property)) {
    return undefined
  }
  if (!member.computed && property.type === 'Identifier') {
    return property.name
  }
  if (property.type === 'Literal' && typeof property.value === 'string') {
    return property.value
  }
  return undefined
}

/** The global a member's object names: URL in URL.canParse or globalThis.URL.canParse. */
function globalName(
  object: unknown,
  declared: Set<string>
): string | undefined {
  if (!isNode(object)) {
    return undefined
  }
  if (object.type === 'Identifier') {
    const name = object.name ?? ''
    return declared.has(name) ? undefined : name
  }
  if (object.type === 'MemberExpression') {
    const inner = globalName(object.object, declared)
    return inner && GLOBAL_OBJECTS.has(inner) ? propertyName(object) : undefined
  }
  return undefined
}

function isReference(parent: Node | null, key: string): boolean {
  switch (parent?.type) {
    case 'MemberExpression':
      return key !== 'property' || Boolean(parent.computed)
    case 'Property':
    case 'MethodDefinition':
    case 'PropertyDefinition':
    case 'AccessorProperty':
      return key !== 'key' || Boolean(parent.computed)
    case 'LabeledStatement':
    case 'BreakStatement':
    case 'ContinueStatement':
      return key !== 'label'
    case 'ExportSpecifier':
      return key !== 'exported'
    case 'ImportSpecifier':
      return key !== 'imported'
    case 'MetaProperty':
      return false
  }
  return true
}

const MODIFIERS = /(?:^|[^\\])(?:\\\\)*\(\?(?:[ims]+(?:-[ims]*)?|-[ims]+):/
const GROUP_NAME = /(?:^|[^\\])(?:\\\\)*\(\?<([A-Za-z_$][\w$]*)>/g

function regexProblems(
  pattern: string,
  flags: string
): (keyof typeof UNSUPPORTED_SYNTAX)[] {
  const problems: (keyof typeof UNSUPPORTED_SYNTAX)[] = []
  if (flags.includes('v')) {
    problems.push('regexFlagV')
  }
  if (MODIFIERS.test(pattern)) {
    problems.push('regexModifiers')
  }
  const names = [...pattern.matchAll(GROUP_NAME)].map(m => m[1])
  if (new Set(names).size !== names.length) {
    problems.push('regexDuplicateNames')
  }
  return problems
}

const stringLiteral = (node: unknown): string | undefined =>
  isNode(node) && node.type === 'Literal' && typeof node.value === 'string'
    ? node.value
    : undefined

type Problem = [api: string, why: string]

const syntaxProblems = (
  problems: (keyof typeof UNSUPPORTED_SYNTAX)[]
): Problem[] => problems.map(problem => [problem, UNSUPPORTED_SYNTAX[problem]])

function memberProblems(node: Node, declared: Set<string>): Problem[] {
  const property = propertyName(node)
  if (!property) {
    return []
  }
  const object = globalName(node.object, declared)
  const problems: Problem[] = []
  const globalWhy =
    object && GLOBAL_OBJECTS.has(object)
      ? UNSUPPORTED_GLOBALS[property]
      : undefined
  if (globalWhy) {
    problems.push([property, globalWhy])
  }
  const staticWhy = object && UNSUPPORTED_STATICS[`${object}.${property}`]
  if (staticWhy) {
    problems.push([`${object}.${property}`, staticWhy])
  }
  const methodWhy = UNSUPPORTED_METHODS[property]
  if (methodWhy) {
    problems.push([`.${property}`, methodWhy])
  }
  return problems
}

function regExpProblems(node: Node, declared: Set<string>): Problem[] {
  if (node.regex) {
    return syntaxProblems(regexProblems(node.regex.pattern, node.regex.flags))
  }
  const callee = node.callee
  const args = node.arguments ?? []
  const pattern = stringLiteral(args[0])
  if (
    !isNode(callee) ||
    callee.type !== 'Identifier' ||
    callee.name !== 'RegExp' ||
    declared.has('RegExp') ||
    pattern === undefined
  ) {
    return []
  }
  return syntaxProblems(regexProblems(pattern, stringLiteral(args[1]) ?? ''))
}

/** `const { canParse } = URL` takes what URL.canParse reads. */
function destructuredProblems(node: Node, declared: Set<string>): Problem[] {
  if (!isNode(node.id) || node.id.type !== 'ObjectPattern' || !node.init) {
    return []
  }
  return (node.id.properties ?? []).flatMap(property =>
    property.type === 'Property'
      ? memberProblems(
          {
            type: 'MemberExpression',
            start: property.start,
            object: node.init,
            property: property.key,
            computed: property.computed === true,
          },
          declared
        )
      : []
  )
}

function problemsAt(
  node: Node,
  parent: Node | null,
  key: string,
  declared: Set<string>
): Problem[] {
  switch (node.type) {
    case 'Identifier': {
      const name = node.name ?? ''
      const why = UNSUPPORTED_GLOBALS[name]
      return why && !declared.has(name) && isReference(parent, key)
        ? [[name, why]]
        : []
    }
    case 'MemberExpression':
      return memberProblems(node, declared)
    case 'Literal':
    case 'NewExpression':
    case 'CallExpression':
      return regExpProblems(node, declared)
    case 'VariableDeclaration':
      return node.kind?.includes('using') ? syntaxProblems(['using']) : []
    case 'VariableDeclarator':
      return destructuredProblems(node, declared)
  }
  return []
}

/** What `source` uses that Hermes in a React Native 0.88 host lacks. */
export function findUnsupported(
  source: string,
  file: string,
  lang: 'js' | 'ts' | 'tsx' = 'ts'
): Finding[] {
  const program = parseAst(source, { lang }, file) as unknown as Node
  const lineStarts = [0]
  for (let i = 0; i < source.length; i++) {
    if (source[i] === '\n') {
      lineStarts.push(i + 1)
    }
  }
  const findings: Finding[] = []
  walk(program, new Set<string>(), (node, parent, key, outer) => {
    const declared = SCOPES.has(node.type)
      ? new Set([...outer, ...declaredNames(node)])
      : outer
    for (const [api, why] of problemsAt(node, parent, key, declared)) {
      const line = lineStarts.findLastIndex(start => start <= node.start) + 1
      findings.push({ file, line, api, why })
    }
    return declared
  })
  return findings
}

/** A call scripts/hermes/surface.js made, as a run of it printed the call. */
export interface SurfaceCall {
  call: string
  owner: string
  value?: string
  error?: string
}

/** A date the device formats by its own conventions, and the web's for the same call. */
export interface DateDifference {
  device: string
  web: string
}

export type DateDifferences = Record<string, DateDifference[]>

export const SURFACE_LINE = '@@'

export function surfaceCalls(output: string): Map<string, SurfaceCall> {
  const calls = new Map<string, SurfaceCall>()
  for (const line of output.split('\n')) {
    if (line.startsWith(SURFACE_LINE)) {
      const call = JSON.parse(line.slice(SURFACE_LINE.length)) as SurfaceCall
      if (calls.has(call.call)) {
        throw new Error(`the surface printed ${call.call} twice`)
      }
      calls.set(call.call, call)
    }
  }
  return calls
}

const printsAsSpace = (code: number) =>
  code === 0xa0 ||
  code === 0x1680 ||
  (code >= 0x2000 && code <= 0x200f) ||
  (code >= 0x2028 && code <= 0x202f) ||
  code === 0x205f ||
  code === 0x3000 ||
  code === 0xfeff

/** Names whitespace that prints like a space, so a difference in it shows. */
export const visible = (text: string): string =>
  [...text]
    .map(c => {
      const code = c.codePointAt(0) ?? 0
      return printsAsSpace(code)
        ? `<U+${code.toString(16).toUpperCase().padStart(4, '0')}>`
        : c
    })
    .join('')

export interface Comparison {
  calls: number
  dateDifferences: number
  failures: string[]
}

const escapeRegExp = (text: string) =>
  text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

function compareCall(
  name: string,
  expected: SurfaceCall,
  got: SurfaceCall | undefined,
  known: DateDifference[]
): { failures: string[]; dateDifferences: number } {
  if (expected.error !== undefined) {
    const where = got?.error !== undefined ? 'on Node and on Hermes' : 'on Node'
    return {
      failures: [
        `${name} throws ${where} (${expected.owner}): ${expected.error}`,
      ],
      dateDifferences: 0,
    }
  }
  if (!got) {
    return { failures: [`${name} never ran on Hermes`], dateDifferences: 0 }
  }
  if (got.error !== undefined) {
    return {
      failures: [`${name} throws on Hermes (${got.owner}): ${got.error}`],
      dateDifferences: 0,
    }
  }
  const failures: string[] = []
  let dateDifferences = 0
  const webDates = new Map(known.map(date => [date.device, date.web]))
  const seen = new Set<string>()
  // One pass, longest first, so a date inside a longer one is not replaced twice.
  const devices = [...webDates.keys()]
    .sort((a, b) => b.length - a.length)
    .map(escapeRegExp)
  const value = devices.length
    ? (got.value ?? '').replace(new RegExp(devices.join('|'), 'g'), date => {
        seen.add(date)
        dateDifferences++
        return webDates.get(date) ?? date
      })
    : (got.value ?? '')
  for (const date of known) {
    if (!seen.has(date.device)) {
      failures.push(
        `${name} no longer prints ${visible(date.device)}; remove it from dateDifferences.json`
      )
    }
  }
  if (value !== expected.value) {
    failures.push(
      `${name} (${got.owner}) differs\n    hermes: ${visible(got.value ?? '')}\n    node:   ${visible(expected.value ?? '')}`
    )
  }
  return { failures, dateDifferences }
}

/** Holds each call on Hermes to the same call on Node, but for its known date differences. */
export function compareSurface(
  hermes: string,
  node: string,
  known: DateDifferences
): Comparison {
  const web = surfaceCalls(node)
  const device = surfaceCalls(hermes)
  const failures: string[] = []
  let dateDifferences = 0
  for (const [name, expected] of web) {
    const result = compareCall(
      name,
      expected,
      device.get(name),
      known[name] ?? []
    )
    failures.push(...result.failures)
    dateDifferences += result.dateDifferences
  }
  for (const name of device.keys()) {
    if (!web.has(name)) {
      failures.push(`${name} ran only on Hermes`)
    }
  }
  for (const name of Object.keys(known)) {
    if (!web.has(name)) {
      failures.push(
        `dateDifferences.json names ${name}, which the surface no longer calls`
      )
    }
  }
  return { calls: web.size, dateDifferences, failures }
}
