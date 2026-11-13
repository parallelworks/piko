// @vitest-environment jsdom
import { renderHook, waitFor } from '@testing-library/react'
import createClient from 'openapi-fetch'
import type { ReactNode } from 'react'
import { SWRConfig, unstable_serialize } from 'swr'
import { fakeApi } from '../test/fakeApi'
import { type PwCodePaths, QUERY_KEY_PREFIX } from './apiClient'
import { createPwCodeApi } from './createPwCodeApi'

type OtherRoutes = {
  '/api/other': {
    parameters: { query?: never; header?: never; path?: never; cookie?: never }
    get: {
      parameters: {
        query?: never
        header?: never
        path?: never
        cookie?: never
      }
      requestBody?: never
      responses: {
        200: {
          headers: { [name: string]: unknown }
          content: { 'application/json': { ok: boolean } }
        }
      }
    }
  }
}

describe('createPwCodeApi', () => {
  it("takes a client typed over the package's routes, or over more", () => {
    createPwCodeApi(createClient<PwCodePaths>())
    createPwCodeApi(createClient<PwCodePaths & OtherRoutes>())
  })

  it('refuses a client whose API types lack a route it calls', () => {
    // @ts-expect-error the client has no /api/code/sessions
    createPwCodeApi(createClient<Omit<PwCodePaths, '/api/code/sessions'>>())
  })

  it('refuses a client whose API types read a route differently', () => {
    type Listing = PwCodePaths['/api/code/sessions']
    type Older = Omit<PwCodePaths, '/api/code/sessions'> & {
      '/api/code/sessions': Omit<Listing, 'get'> & {
        get: Omit<Listing['get'], 'responses'> & {
          responses: {
            200: {
              headers: { [name: string]: unknown }
              content: { 'application/json': { sessions: string[] } }
            }
          }
        }
      }
    }
    // @ts-expect-error the client's listing answers with something else
    createPwCodeApi(createClient<Older>())
  })

  it('caches a read under the key @parallelworks/client/swr gives it', async () => {
    const { client } = fakeApi(() => ({ body: { machines: [], sessions: [] } }))
    const api = createPwCodeApi(client)
    const cache = new Map()
    const wrapper = ({ children }: { children: ReactNode }) => (
      <SWRConfig value={{ provider: () => cache }}>{children}</SWRConfig>
    )
    const { result } = renderHook(() => api.useSessions(), { wrapper })
    await waitFor(() => expect(result.current.data).toBeDefined())
    expect(QUERY_KEY_PREFIX).toBe('api')
    expect(
      cache.get(unstable_serialize(['api', '/api/code/sessions', undefined]))
        ?.data
    ).toEqual({ machines: [], sessions: [] })
  })
})
