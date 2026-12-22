// @vitest-environment jsdom
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import en from '../locales/en/agents.json'
import ja from '../locales/ja/agents.json'
import { useUsageLimitWait } from './usageLimit'

function waitIn(locale: 'en' | 'ja', resumeAt: string | null | undefined) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <IntlProvider
      locale={locale}
      messages={{ agents: locale === 'en' ? en : ja }}
      timeZone='UTC'
    >
      {children}
    </IntlProvider>
  )
  return renderHook(() => useUsageLimitWait(resumeAt), { wrapper }).result
    .current
}

describe('useUsageLimitWait', () => {
  it('says when the limit resets once that is known', () => {
    expect(waitIn('en', '2026-11-13T21:30:00Z')).toEqual({
      waiting: 'Waiting for the usage limit to reset at Nov 13, 2026, 9:30 PM',
      retryNow: 'Retry now',
      switchAccount: en.aiAccounts.switch,
    })
  })

  it.each([null, undefined])('waits without a time for %s', resumeAt => {
    expect(waitIn('en', resumeAt).waiting).toBe(
      'Waiting for the usage limit to reset'
    )
  })

  it('says it in the reader’s language', () => {
    expect(waitIn('ja', null)).toMatchObject({
      waiting: ja.detail.waitingForUsageLimit,
      switchAccount: ja.aiAccounts.switch,
    })
  })
})
