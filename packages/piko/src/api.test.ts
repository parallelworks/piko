import { readFileSync } from 'node:fs'
import { generate, OUTPUT, prune, readSpec } from '../scripts/generate-api'
import type { components } from './api'
import type {
  PwCodeApprovalRequest,
  PwCodeHistoryItem,
  PwCodeSessionDetail,
  PwCodeStreamEvent,
} from './types'

type Schemas = components['schemas']
type Unlisted<Wire, Spec> = Exclude<keyof Wire, keyof Spec>
// The platform's spec is built from the daemon's own types, so a field the package reads that the spec lacks is one
// this copy of it missed.
const listed: [
  | Unlisted<PwCodeApprovalRequest, Schemas['ApprovalRequest']>
  | Unlisted<PwCodeHistoryItem, Schemas['HistoryItem']>
  | Unlisted<PwCodeSessionDetail, Schemas['AgentSessionDetail']>
  | Unlisted<PwCodeStreamEvent, Schemas['AgentStreamEvent']>,
] extends [never]
  ? true
  : false = true

describe('api.d.ts', () => {
  const spec = readSpec()

  it('is typed from a spec holding just the routes the package calls; run pnpm -F @parallelworks/piko sync-api <openapi.json> after changing them', () => {
    expect(prune(spec)).toEqual(spec)
  })

  it('matches openapi/piko.json; run pnpm -F @parallelworks/piko generate-api after it changes', async () => {
    expect(readFileSync(OUTPUT, 'utf8')).toBe(await generate(spec))
  })

  it('lists every field of the session wire types the package reads, which check-types holds it to', () => {
    expect(listed).toBe(true)
  })
})
