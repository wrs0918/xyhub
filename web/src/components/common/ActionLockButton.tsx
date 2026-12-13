import * as React from 'react'
import { Loader2 } from 'lucide-react'
import { Button } from '@/components/ui/button'

/**
 * Module-shared synchronous flight-lock registry keyed by `lockKey`.
 * Prevents <30ms race conditions even across two sibling buttons sharing the same `lockKey`.
 */
const activeButtonLocks = new Set<string>()
const lockSubscribers = new Map<string, Set<(locked: boolean) => void>>()

function notifyLockChange(key: string, locked: boolean): void {
  const subs = lockSubscribers.get(key)
  if (!subs) return
  for (const listener of subs) {
    listener(locked)
  }
}

function subscribeLockKey(key: string, listener: (locked: boolean) => void): () => void {
  let subs = lockSubscribers.get(key)
  if (!subs) {
    subs = new Set()
    lockSubscribers.set(key, subs)
  }
  subs.add(listener)
  return () => {
    const current = lockSubscribers.get(key)
    if (!current) return
    current.delete(listener)
    if (current.size === 0) {
      lockSubscribers.delete(key)
    }
  }
}

export interface ActionLockButtonProps extends Omit<React.ComponentProps<typeof Button>, 'onClick'> {
  lockKey: string
  onAction: (e: React.MouseEvent<HTMLButtonElement>) => Promise<unknown> | void
  loadingText?: React.ReactNode
  externalLoading?: boolean
}

export function ActionLockButton({
  lockKey,
  onAction,
  loadingText,
  externalLoading = false,
  disabled,
  children,
  type = 'button',
  ...rest
}: ActionLockButtonProps): React.JSX.Element {
  const localLockRef = React.useRef(false)
  const [locked, setLocked] = React.useState<boolean>(() => activeButtonLocks.has(lockKey))

  React.useEffect(() => {
    setLocked(activeButtonLocks.has(lockKey))
    return subscribeLockKey(lockKey, setLocked)
  }, [lockKey])

  const handleClick = async (e: React.MouseEvent<HTMLButtonElement>) => {
    if (disabled || externalLoading || localLockRef.current || activeButtonLocks.has(lockKey)) {
      e.preventDefault()
      return
    }
    localLockRef.current = true
    activeButtonLocks.add(lockKey)
    notifyLockChange(lockKey, true)
    try {
      await onAction(e)
    } finally {
      localLockRef.current = false
      activeButtonLocks.delete(lockKey)
      notifyLockChange(lockKey, false)
    }
  }

  const busy = locked || externalLoading

  return (
    <Button
      type={type}
      disabled={Boolean(disabled) || busy}
      aria-busy={busy || undefined}
      onClick={handleClick}
      {...rest}
    >
      {busy ? <Loader2 className="size-3.5 animate-spin" /> : null}
      {busy && loadingText !== undefined ? loadingText : children}
    </Button>
  )
}
