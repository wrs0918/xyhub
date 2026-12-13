import * as React from 'react'
import { Loader2 } from 'lucide-react'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { buttonVariants } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface ConfirmDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description?: React.ReactNode
  confirmLabel?: string
  cancelLabel?: string
  variant?: 'default' | 'destructive'
  loading?: boolean
  onConfirm: () => void | Promise<void>
}

export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel = '确认',
  cancelLabel = '取消',
  variant = 'default',
  loading = false,
  onConfirm,
}: ConfirmDialogProps) {
  const confirmingRef = React.useRef(false)
  const prevLoadingRef = React.useRef(loading)
  const unlockTimerRef = React.useRef<number | null>(null)
  const [internalLock, setInternalLock] = React.useState(false)

  const clearUnlockTimer = React.useCallback(() => {
    if (unlockTimerRef.current !== null) {
      window.clearTimeout(unlockTimerRef.current)
      unlockTimerRef.current = null
    }
  }, [])

  React.useEffect(() => {
    if (!open) {
      clearUnlockTimer()
      confirmingRef.current = false
      setInternalLock(false)
    }
  }, [open, clearUnlockTimer])

  React.useEffect(() => {
    const wasLoading = prevLoadingRef.current
    prevLoadingRef.current = loading
    if (wasLoading && !loading) {
      clearUnlockTimer()
      confirmingRef.current = false
      setInternalLock(false)
    }
  }, [loading, clearUnlockTimer])

  React.useEffect(() => {
    return () => clearUnlockTimer()
  }, [clearUnlockTimer])

  const busy = loading || internalLock

  const handleConfirmClick = async (e: React.MouseEvent<HTMLButtonElement>) => {
    e.preventDefault()
    if (loading || confirmingRef.current) {
      return
    }
    confirmingRef.current = true
    setInternalLock(true)
    try {
      const result = onConfirm()
      if (result && typeof (result as Promise<void>).then === 'function') {
        await result
        confirmingRef.current = false
        setInternalLock(false)
      } else {
        // Caller invoked synchronous mutation `.mutate()` without returning a Promise:
        // hold synchronous lock across the <30ms double-click race window until `loading`
        // prop takes over or the dialog closes.
        clearUnlockTimer()
        unlockTimerRef.current = window.setTimeout(() => {
          unlockTimerRef.current = null
          confirmingRef.current = false
          setInternalLock(false)
        }, 350)
      }
    } catch {
      confirmingRef.current = false
      setInternalLock(false)
    }
  }

  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (busy && !next) return
        onOpenChange(next)
      }}
    >
      <AlertDialogContent className="overscroll-contain">
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          {description ? (
            typeof description === 'string' ? (
              <AlertDialogDescription>{description}</AlertDialogDescription>
            ) : (
              <AlertDialogDescription asChild>
                <div>{description}</div>
              </AlertDialogDescription>
            )
          ) : null}
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy}>{cancelLabel}</AlertDialogCancel>
          <AlertDialogAction
            disabled={busy}
            aria-busy={busy || undefined}
            onClick={(e) => {
              void handleConfirmClick(e)
            }}
            className={cn(
              variant === 'destructive' && buttonVariants({ variant: 'destructive' })
            )}
          >
            {busy ? <Loader2 className="size-3.5 animate-spin" /> : null}
            {busy ? '处理中…' : confirmLabel}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
