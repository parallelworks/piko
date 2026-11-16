import { type RefObject, useEffect, useRef } from 'react'

/** Whether the caller is still mounted, for work that finishes after it may have gone. */
export function useMounted(): RefObject<boolean> {
  const mounted = useRef(false)
  // Set again on each mount, since React mounts twice in development.
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  return mounted
}
