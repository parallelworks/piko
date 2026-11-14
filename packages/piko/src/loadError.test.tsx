// @vitest-environment jsdom
import { ApiError } from '@parallelworks/problem'
import { useErrorMessage } from '@parallelworks/problem/react'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { IntlProvider } from 'use-intl'
import { loadErrorMessage } from './loadError'

const apiErrors = {
  agents_unreachable: 'The machine is not answering.',
}

/** How the host words an error: problem's own, over the host's catalog. */
function hostWording() {
  return renderHook(() => useErrorMessage(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <IntlProvider locale='en' timeZone='UTC' messages={{ apiErrors }}>
        {children}
      </IntlProvider>
    ),
  }).result.current
}

describe('loadErrorMessage', () => {
  it('words a refusal by its code, never the text the server wrote', () => {
    const words = hostWording()
    const refusal = new ApiError({
      status: 403,
      code: 'forbidden',
      message: 'raw text from the server',
      language: 'en',
    })
    expect(words(refusal)).toBe('raw text from the server')
    expect(loadErrorMessage(refusal, words)).toBe(
      "You don't have permission to do that."
    )
  })

  it("words the host's own codes from its catalog", () => {
    expect(
      loadErrorMessage(
        {
          status: 502,
          code: 'agents_unreachable',
          message: 'dial tcp: connection refused',
        },
        hostWording()
      )
    ).toBe('The machine is not answering.')
  })

  it('words a body with no code by its status', () => {
    expect(loadErrorMessage({ status: 404 }, hostWording())).toBe(
      "This doesn't exist or was deleted."
    )
  })

  it('says the server could not be reached when the request never completed', () => {
    expect(
      loadErrorMessage(new TypeError('Failed to fetch'), hostWording())
    ).toBe("Couldn't reach the server. Check your connection and try again.")
  })

  it.each([
    new Error('boom'),
    'boom',
    undefined,
    { code: 'agents_unreachable', message: 'a body with no status' },
  ])('leaves %j, of which nothing is known, to the host’s own line', error => {
    const words = vi.fn(hostWording())
    expect(loadErrorMessage(error, words)).toBeUndefined()
    expect(words).not.toHaveBeenCalled()
  })
})
