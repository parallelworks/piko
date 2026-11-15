import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  compareSurface,
  type DateDifferences,
  findUnsupported,
  SURFACE_LINE,
  UNSUPPORTED_GLOBALS,
  UNSUPPORTED_METHODS,
  UNSUPPORTED_STATICS,
  UNSUPPORTED_SYNTAX,
  visible,
} from '../scripts/hermesSupport'

const src = path.dirname(fileURLToPath(import.meta.url))

const apis = (source: string) =>
  findUnsupported(source, 'x.ts').map(({ api, line }) => `${line}:${api}`)

it('finds nothing in the package that Hermes lacks', () => {
  const files = readdirSync(src, { recursive: true, encoding: 'utf8' }).filter(
    file => /\.tsx?$/.test(file) && !/\.(test|d)\.tsx?$/.test(file)
  )
  expect(files).toContain('images.ts')
  expect(files).toContain(path.join('locales', 'en.ts'))
  const findings = files.flatMap(file =>
    findUnsupported(
      readFileSync(path.join(src, file), 'utf8'),
      file,
      file.endsWith('.tsx') ? 'tsx' : 'ts'
    )
  )
  expect(findings).toEqual([])
})

it("loads the polyfills in the README's host setup as verify:hermes does", () => {
  const imports = (source: string) => source.match(/^import '[^']+'$/gm) ?? []
  const setup = imports(
    readFileSync(path.join(src, '../scripts/hermes/hostSetup.js'), 'utf8')
  )
  const readme = readFileSync(path.join(src, '../README.md'), 'utf8')
  expect(setup.length).toBeGreaterThan(0)
  expect(imports(readme)).toEqual([...setup, "import 'expo-router/entry'"])
})

it('gives every entry the evidence for it', () => {
  for (const why of [
    ...Object.values(UNSUPPORTED_GLOBALS),
    ...Object.values(UNSUPPORTED_STATICS),
    ...Object.values(UNSUPPORTED_METHODS),
    ...Object.values(UNSUPPORTED_SYNTAX),
  ]) {
    expect(why).toMatch(/Hermes|React Native/)
  }
})

it('finds URL.canParse, however the global is reached', () => {
  expect(
    apis(
      'export const ok = (s: string) => URL.canParse(s)\nglobalThis.URL.canParse("x")\n'
    )
  ).toEqual(['1:URL.canParse', '2:URL.canParse'])
})

it('counts lines past characters outside the basic plane', () => {
  expect(apis('const a = "😀✻"\n\nstructuredClone(a)\n')).toEqual([
    '3:structuredClone',
  ])
})

it.each([
  ['structuredClone(x)', 'structuredClone'],
  ['window.structuredClone(x)', 'structuredClone'],
  ['crypto.randomUUID()', 'crypto'],
  ['document.title', 'document'],
  ['const { language } = navigator', 'navigator'],
  ['xs.toSorted()', '.toSorted'],
  ['new Intl.Segmenter("en")', 'Intl.Segmenter'],
  ['new Intl.RelativeTimeFormat("en")', 'Intl.RelativeTimeFormat'],
  ['format.relativeTime(date)', '.relativeTime'],
  ['format.dateTimeRange(a, b)', '.dateTimeRange'],
  ['DateTime.now().toRelative()', '.toRelative'],
  ['Response.json({})', 'Response.json'],
  ['const r = /[a]/v', 'regexFlagV'],
  ['new RegExp("[a]", "v")', 'regexFlagV'],
  ['const r = /(?i:a)b/', 'regexModifiers'],
  ['const r = /(?<x>a)|(?<x>b)/', 'regexDuplicateNames'],
  ['const r = /\\\\(?i:a)/', 'regexModifiers'],
  ['{ using handle = open() }', 'using'],
  ['const { canParse } = URL', 'URL.canParse'],
  ['const { Segmenter } = globalThis.Intl', 'Intl.Segmenter'],
  ['const { structuredClone: clone } = globalThis', 'structuredClone'],
  ['const { relativeTime } = useFormatter()', '.relativeTime'],
  ['function f(URL: unknown) {}\nURL.canParse("x")', 'URL.canParse'],
  [
    'function f({ document }: { document: unknown }) {}\ndocument.title',
    'document',
  ],
])('finds %s', (source, api) => {
  expect(apis(source).map(found => found.replace(/^\d+:/, ''))).toContain(api)
})

it.each([
  ['a property named like a global', 'const d = { document: 1, window: 2 }'],
  ['a member named like a global', 'answer.document ?? item.window'],
  ['a global a file declares itself', 'function crypto() {}\ncrypto()'],
  [
    'a parameter named like a global',
    'const f = (document: { title: string }) => document.title',
  ],
  [
    'a global a function declares further down',
    'function f() {\n  if (x) document.title\n  var document = { title: "" }\n}',
  ],
  [
    'an import named like one',
    'import { URL } from "whatwg-url"\nURL.canParse("x")',
  ],
  [
    'a mention in a comment or string',
    '/* structuredClone */ const s = "URL.canParse"',
  ],
  ['a type', 'type T = typeof structuredClone\nlet d: Document | undefined'],
  ['a regex Hermes reads', 'const r = /(?:a)(?<x>b)(?<=c)(?<!d)\\(?i:e\\)/u'],
  [
    'what Hermes has',
    'xs.findLast(Boolean)\nxs.toReversed()\nObject.groupBy(xs, f)',
  ],
])('ignores %s', (_name, source) => {
  expect(apis(source)).toEqual([])
})

const line = (call: string, value: string) =>
  `${SURFACE_LINE}${JSON.stringify({ call, owner: 'o', value })}`
const nbsp = String.fromCharCode(0x202f)

it('passes a run that prints what Node prints', () => {
  const out = [line('a', '1'), line('b', 'x')].join('\n')
  expect(compareSurface(out, out, {})).toEqual({
    calls: 2,
    dateDifferences: 0,
    failures: [],
  })
})

it('fails a call that throws on Hermes', () => {
  const hermes = `${SURFACE_LINE}${JSON.stringify({ call: 'a', owner: 'o', error: 'TypeError: nope' })}`
  expect(compareSurface(hermes, line('a', '1'), {}).failures).toEqual([
    'a throws on Hermes (o): TypeError: nope',
  ])
})

it('fails output that differs anywhere but a known date', () => {
  const known: DateDifferences = {
    a: [{ device: `3:30${nbsp}PM`, web: '3:30 PM' }],
  }
  expect(
    compareSurface(
      line('a', `Resets 3:30${nbsp}PM`),
      line('a', 'Resets 3:30 PM'),
      known
    )
  ).toEqual({ calls: 1, dateDifferences: 1, failures: [] })
  expect(
    compareSurface(
      line('a', `Resets in 6 min · 3:30${nbsp}PM`),
      line('a', 'Resets in 6m · 3:30 PM'),
      known
    ).failures
  ).toEqual([
    `a (o) differs\n    hermes: Resets in 6 min · 3:30<U+202F>PM\n    node:   Resets in 6m · 3:30 PM`,
  ])
})

it('replaces a known date inside a longer one only as the longer one', () => {
  const known: DateDifferences = {
    a: [
      { device: '水曜日 12:00', web: '12:00 (水曜日)' },
      { device: '11月4日 水曜日 12:00', web: '11月4日水曜日 12:00' },
    ],
  }
  expect(
    compareSurface(
      line('a', '· 水曜日 12:00 · 11月4日 水曜日 12:00'),
      line('a', '· 12:00 (水曜日) · 11月4日水曜日 12:00'),
      known
    )
  ).toEqual({ calls: 1, dateDifferences: 2, failures: [] })
})

it('fails a known date difference that no longer shows', () => {
  expect(
    compareSurface(line('a', '3:30 PM'), line('a', '3:30 PM'), {
      a: [{ device: `3:30${nbsp}PM`, web: '3:30 PM' }],
      gone: [{ device: 'x', web: 'y' }],
    }).failures
  ).toEqual([
    'a no longer prints 3:30<U+202F>PM; remove it from dateDifferences.json',
    'dateDifferences.json names gone, which the surface no longer calls',
  ])
})

it('refuses a run that prints a call twice', () => {
  const hermes = [
    `${SURFACE_LINE}${JSON.stringify({ call: 'a', owner: 'o', error: 'TypeError: nope' })}`,
    line('a', '1'),
  ].join('\n')
  expect(() => compareSurface(hermes, line('a', '1'), {})).toThrow(
    'the surface printed a twice'
  )
})

it('fails a call only one engine made', () => {
  expect(compareSurface(line('a', '1'), line('b', '1'), {}).failures).toEqual([
    'b never ran on Hermes',
    'a ran only on Hermes',
  ])
})

it('names whitespace that prints as a space', () => {
  expect(visible(`a${nbsp}b c`)).toBe('a<U+202F>b c')
})
