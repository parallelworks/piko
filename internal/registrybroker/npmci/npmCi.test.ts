import assert from 'node:assert/strict'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { artifacts, lockfile } from './npmCi.ts'

const integrity = `sha512-${Buffer.alloc(64).toString('base64')}`
const path = '@example/widget/-/widget-1.0.0.tgz'
const entry = {
  version: '1.0.0',
  integrity,
  resolved: `https://registry.npmjs.org/${path}`,
}
const lock = (packages: Record<string, unknown>) => ({
  lockfileVersion: 3,
  packages: { '': {}, ...packages },
})
const key = 'node_modules/@example/widget'

test('nested and scoped copies of a pinned public artifact require one read', () => {
  assert.deepEqual(
    artifacts(lock({ [key]: entry, [`node_modules/example/${key}`]: entry })),
    new Map([[path, integrity]])
  )
})

test("fetch up to the broker's 256 requests a command may make", () => {
  const pins = (count: number) =>
    lock(
      Object.fromEntries(
        Array.from({ length: count }, (_, i) => [
          `node_modules/p${i}`,
          {
            ...entry,
            resolved: `https://registry.npmjs.org/p${i}/-/p${i}-1.0.0.tgz`,
          },
        ])
      )
    )
  assert.equal(artifacts(pins(256)).size, 256)
  assert.throws(() => artifacts(pins(257)), /Too many pinned artifacts/)
})

test("skip only the optional packages npm ci skips on this machine's platform", () => {
  const other = `!${process.platform}`
  const pinned = (props: Record<string, unknown>) =>
    artifacts(lock({ [key]: { ...entry, ...props } })).size
  for (const props of [
    { optional: true, os: [other] },
    { optional: true, os: other },
    { optional: true, cpu: [`!${process.arch}`] },
    { optional: true, os: ['no-such-os'] },
    { optional: true, os: [other, process.platform] },
  ]) {
    assert.equal(pinned(props), 0, JSON.stringify(props))
  }
  for (const props of [
    { os: [other] },
    { optional: true },
    { optional: true, os: [process.platform], cpu: [process.arch] },
    { optional: true, os: ['!no-such-os'] },
    { optional: true, os: ['any'] },
    { optional: true, os: [] },
    { optional: true, os: [other.slice(1), 1] },
  ]) {
    assert.equal(pinned(props), 1, JSON.stringify(props))
  }
  assert.equal(
    pinned({ optional: true, libc: ['glibc'] }),
    process.platform === 'linux' ? 1 : 0
  )
  assert.throws(() =>
    artifacts(
      lock({ [key]: { ...entry, optional: true, os: [other], link: true } })
    )
  )
})

test('refuse a project whose npm-shrinkwrap.json npm ci would install instead', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'npm-ci-test-'))
  const cwd = process.cwd()
  try {
    process.chdir(dir)
    await writeFile('package-lock.json', JSON.stringify(lock({ [key]: entry })))
    assert.deepEqual(await lockfile(), new Map([[path, integrity]]))
    await writeFile('npm-shrinkwrap.json', JSON.stringify(lock({})))
    await assert.rejects(lockfile(), /npm-shrinkwrap\.json/)
  } finally {
    process.chdir(cwd)
    await rm(dir, { recursive: true, force: true })
  }
})

test('refuse unsupported sources and inconsistent pins before fetching', () => {
  for (const props of [
    { version: 'latest' },
    { resolved: `https://example.org/${path}` },
    { resolved: `${entry.resolved}?x=1` },
    { resolved: 'file:./widget' },
    { resolved: 'https://registry.npmjs.org/example/-/example-1.0.0.tgz' },
    { integrity: 'sha1-weak' },
    { integrity: undefined },
    { name: 'alias' },
    { inBundle: true },
    { link: true },
  ]) {
    assert.throws(() => artifacts(lock({ [key]: { ...entry, ...props } })))
  }
  for (const other of [
    '../node_modules/widget',
    'packages/widget',
    'node_modules/@example%2fwidget',
  ]) {
    assert.throws(() => artifacts(lock({ [other]: entry })))
  }
  assert.throws(() =>
    artifacts(
      lock({
        [key]: entry,
        [`node_modules/other/${key}`]: {
          ...entry,
          integrity: `sha512-${Buffer.alloc(64, 1).toString('base64')}`,
        },
      })
    )
  )
  assert.throws(() => artifacts(lock({ '': { workspaces: ['packages/*'] } })))
  assert.throws(() => artifacts({ lockfileVersion: 2, packages: {} }))
})
