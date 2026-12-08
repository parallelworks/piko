import type { Client } from 'openapi-fetch'
import type { SWRResponse } from 'swr'
import type { components, paths } from './api'

/** The routes this package calls, as the platform's OpenAPI spec types them. A
 *  host's client typed over the whole spec has them all. */
export type PwCodePaths = paths
export type PwCodeComponents = components
export type PwCodeClient = Client<PwCodePaths>

export type Schemas = components['schemas']

/** Refuses a client whose API types lack a route this package calls, or type
 *  one differently, naming the routes it lacks. */
export type CoversPwCodeRoutes<P> = [P] extends [PwCodePaths]
  ? unknown
  : { missingPwCodeRoutes: Exclude<keyof PwCodePaths, keyof P> }

/** The body of a refusal: the platform's error, with its stable `code`. */
export type PwCodeApiError = Schemas['Error']

/** A data hook's state, as SWR keeps it. */
export type PwCodeQuery<Data> = SWRResponse<Data, PwCodeApiError>

/** What a call resolves to, as the API client returns it. */
export type PwCodeResult<Data> =
  | { data: Data; error?: never; response: Response }
  | { data?: never; error: PwCodeApiError; response: Response }

/** The key prefix `@parallelworks/client/swr`'s hooks use by default, so a host
 *  that reads these routes through them shares this package's cache entries. */
export const QUERY_KEY_PREFIX = 'api'
