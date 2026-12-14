import { readFileSync } from 'node:fs'
import { generate, OUTPUT, prune, readSpec } from '../scripts/generate-api'

describe('api.d.ts', () => {
  const spec = readSpec()

  it('is typed from a spec holding just the routes the package calls; run pnpm -F @parallelworks/piko sync-api <openapi.json> after changing them', () => {
    expect(prune(spec)).toEqual(spec)
  })

  it('matches openapi/piko.json; run pnpm -F @parallelworks/piko generate-api after it changes', async () => {
    expect(readFileSync(OUTPUT, 'utf8')).toBe(await generate(spec))
  })
})
