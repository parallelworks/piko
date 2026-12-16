// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import { intlWrapper } from '../test/sessionHost'
import { type PwCodeContextGauge, useContextGauge } from './contextGauge'
import type { PwCodeContextUsage } from './types'

function gauge(context: PwCodeContextUsage | undefined) {
  return renderHook(() => useContextGauge(context), { wrapper: intlWrapper() })
    .result.current
}

const window200K = { limit: 200_000, compactAt: 160_000 }

it('is hidden for a daemon that does not report the context', () => {
  expect(gauge(undefined)).toBeNull()
})

it.each<[string, PwCodeContextUsage, PwCodeContextGauge]>([
  [
    'shows the gauge alone while there is room',
    { tokens: 48_000, ...window200K },
    {
      fill: 0.24,
      level: 'room',
      percent: null,
      label: 'Context 24% full',
      tokens: '48K of 200K tokens',
      compacts: 'Compacts automatically at 80%',
    },
  ],
  [
    'shows the percent three quarters of the way to compaction',
    { tokens: 136_000, ...window200K },
    {
      fill: 0.68,
      level: 'near',
      percent: '68%',
      label: 'Context 68% full',
      tokens: '136K of 200K tokens',
      compacts: 'Compacts automatically at 80%',
    },
  ],
  [
    'is due once the context reaches the compaction size',
    { tokens: 174_000, ...window200K },
    {
      fill: 0.87,
      level: 'due',
      percent: '87%',
      label: 'Context 87% full',
      tokens: '174K of 200K tokens',
      compacts: 'Compacts automatically at 80%',
    },
  ],
  [
    'nears compaction against a size set below the window',
    { tokens: 40_000, limit: 200_000, compactAt: 50_000 },
    {
      fill: 0.2,
      level: 'near',
      percent: '20%',
      label: 'Context 20% full',
      tokens: '40K of 200K tokens',
      compacts: 'Compacts automatically at 25%',
    },
  ],
  [
    'marks estimates',
    {
      tokens: 30_000,
      tokensEstimated: true,
      limit: 128_000,
      limitEstimated: true,
      compactAt: 102_400,
    },
    {
      fill: 30_000 / 128_000,
      level: 'room',
      percent: null,
      label: 'Context 23% full',
      tokens: '~30K of ~128K tokens',
      compacts: 'Compacts automatically at 80%',
    },
  ],
  [
    'stays within the window when the context or compaction size passes it',
    { tokens: 140_000, limit: 128_000, compactAt: 500_000 },
    {
      fill: 1,
      level: 'due',
      percent: '100%',
      label: 'Context 100% full',
      tokens: '140K of 128K tokens',
      compacts: 'Compacts automatically at 100%',
    },
  ],
])('%s', (_, context, want) => {
  expect(gauge(context)).toEqual(want)
})
