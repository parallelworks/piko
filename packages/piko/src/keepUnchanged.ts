type Plain = Record<string, unknown>

const isPlain = (value: unknown): value is Plain =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

// Session ids repeat across machines.
function entryKey(value: unknown): string | undefined {
  if (!isPlain(value)) {
    return undefined
  }
  const { id, machineId } = value
  return typeof id === 'string' ? `${String(machineId ?? '')}/${id}` : undefined
}

function keepArray(previous: unknown[], next: unknown[]): unknown[] {
  const byKey = new Map<string, unknown>()
  for (const entry of previous) {
    const key = entryKey(entry)
    if (key !== undefined) {
      byKey.set(key, entry)
    }
  }
  let same = previous.length === next.length
  const kept = next.map((entry, i) => {
    const key = entryKey(entry)
    const was = keepUnchanged(
      key === undefined ? previous[i] : byKey.get(key),
      entry
    )
    same &&= was === previous[i]
    return was
  })
  return same ? previous : kept
}

function keepObject(previous: Plain, next: Plain): Plain {
  const keys = Object.keys(next)
  let same = keys.length === Object.keys(previous).length
  const kept: Plain = {}
  for (const key of keys) {
    const was = keepUnchanged(previous[key], next[key])
    same &&= was === previous[key]
    kept[key] = was
  }
  return same ? previous : kept
}

/** `next`, with each part equal to `previous`'s kept as `previous` had it; list entries match by id. */
export function keepUnchanged<T>(previous: unknown, next: T): T {
  if (Object.is(previous, next)) {
    return next
  }
  if (Array.isArray(previous) && Array.isArray(next)) {
    return keepArray(previous, next) as T
  }
  if (isPlain(previous) && isPlain(next)) {
    return keepObject(previous, next) as T
  }
  return next
}
