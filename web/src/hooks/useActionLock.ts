import { useCallback, useRef, useState } from 'react'

/**
 * Synchronous ref-guarded flight-lock hook for preventing <30ms double-click /
 * rapid Enter-key race conditions across async mutations.
 *
 * Uses a synchronous `useRef<Set<string>>()` check-and-set BEFORE invoking `fn()`,
 * mirrors active lock keys into React state so `disabled` and loading spinners
 * update immediately, and guarantees cleanup in `finally`.
 */
export function useActionLock(): {
  isLocked: (key: string) => boolean
  isAnyLocked: (prefix?: string) => boolean
  runLocked: <T>(key: string, fn: () => Promise<T>) => Promise<T | undefined>
} {
  const locksRef = useRef<Set<string>>(new Set())
  const [lockedKeys, setLockedKeys] = useState<ReadonlySet<string>>(() => new Set())

  const isLocked = useCallback(
    (key: string): boolean => {
      return lockedKeys.has(key) || locksRef.current.has(key)
    },
    [lockedKeys]
  )

  const isAnyLocked = useCallback(
    (prefix?: string): boolean => {
      if (!prefix) {
        return lockedKeys.size > 0 || locksRef.current.size > 0
      }
      for (const k of locksRef.current) {
        if (k.startsWith(prefix)) return true
      }
      for (const k of lockedKeys) {
        if (k.startsWith(prefix)) return true
      }
      return false
    },
    [lockedKeys]
  )

  const runLocked = useCallback(
    async <T,>(key: string, fn: () => Promise<T>): Promise<T | undefined> => {
      if (locksRef.current.has(key)) {
        return undefined
      }
      locksRef.current.add(key)
      setLockedKeys(new Set(locksRef.current))
      try {
        return await fn()
      } finally {
        locksRef.current.delete(key)
        setLockedKeys(new Set(locksRef.current))
      }
    },
    []
  )

  return { isLocked, isAnyLocked, runLocked }
}
