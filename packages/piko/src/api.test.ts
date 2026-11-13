import { readFileSync } from 'node:fs'
import { generate, OUTPUT } from '../scripts/generate-api'

describe('api.d.ts', () => {
  it('matches the platform spec; run pnpm -F @parallelworks/code generate-api after it changes', async () => {
    expect(readFileSync(OUTPUT, 'utf8')).toBe(await generate())
  })
})
