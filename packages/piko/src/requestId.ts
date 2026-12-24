/** Unique across windows, which may each act on one session. `crypto` is not on Hermes. */
export function newRequestId(): string {
  return `${Date.now()}-${Math.random()}`
}
