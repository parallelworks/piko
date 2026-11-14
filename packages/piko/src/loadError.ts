import { ApiError, toApiError } from '@parallelworks/problem'

/** A failed read in `describeError`'s words, by its code alone and never the
 *  server's text; undefined when only "it failed" is known, leaving the
 *  host's own line. */
export function loadErrorMessage(
  error: unknown,
  describeError: (error: unknown) => string
): string | undefined {
  const { status, code, params } = toApiError(error)
  if (code === 'unknown') {
    return undefined
  }
  return describeError(new ApiError({ status, code, params }))
}
