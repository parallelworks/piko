// The globals React Native installs natively, before any of a bundle's
// JavaScript runs. Whatever React Native sets up in JavaScript (fetch, URL,
// AbortController, ...) is the bundle's to bring. Timers run in virtual time:
// each fires as soon as every earlier one has, and the run ends once only
// timers more than a minute of virtual time away are left.
;(global => {
  const settleMs = 60_000
  const failures = []
  let timers = []
  let nextId = 1
  let now = 0

  const schedule = (fn, ms, args, repeat) => {
    const id = nextId++
    const delay = Math.max(0, Number(ms) || 0)
    timers.push({ id, seq: id, fn, args, at: now + delay, repeat, delay })
    return id
  }
  const clear = id => {
    timers = timers.filter(timer => timer.id !== id)
  }

  global.setTimeout = (fn, ms, ...args) => schedule(fn, ms, args, false)
  global.setInterval = (fn, ms, ...args) => schedule(fn, ms, args, true)
  global.setImmediate = (fn, ...args) => schedule(fn, 0, args, false)
  global.requestAnimationFrame = fn => schedule(() => fn(now), 16, [], false)
  global.clearTimeout = clear
  global.clearInterval = clear
  global.clearImmediate = clear
  global.cancelAnimationFrame = clear
  global.queueMicrotask = fn => HermesInternal.enqueueJob(fn)
  // React Native's TurboModule registry asks these; a bundle that reaches a
  // native module finds none.
  global.nativeModuleProxy = {}
  global.__turboModuleProxy = () => null

  HermesInternal.enablePromiseRejectionTracker({
    allRejections: true,
    onUnhandled: (_id, error) => {
      failures.push(`unhandled rejection: ${error?.stack ?? error}`)
    },
    onHandled: () => {},
  })

  global.__hermesHost = {
    failures,
    runNextTimer: () => {
      timers.sort((a, b) => a.at - b.at || a.seq - b.seq)
      const timer = timers[0]
      if (!timer || timer.at > settleMs) {
        return false
      }
      now = timer.at
      if (timer.repeat) {
        timer.at += Math.max(1, timer.delay)
        timer.seq = nextId++
      } else {
        timers.shift()
      }
      timer.fn(...timer.args)
      return true
    },
  }
})(globalThis)
