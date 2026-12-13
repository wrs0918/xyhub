import * as React from 'react'
import { cn, formatDateTime, formatRelativeTime } from '@/lib/utils'

interface TickerBucket {
  tick: number
  timerId: number | null
  listeners: Set<() => void>
}

const tickerBuckets = new Map<number, TickerBucket>()

function getOrCreateBucket(intervalMs: number): TickerBucket {
  let bucket = tickerBuckets.get(intervalMs)
  if (!bucket) {
    bucket = { tick: 0, timerId: null, listeners: new Set() }
    tickerBuckets.set(intervalMs, bucket)
  }
  return bucket
}

function subscribeTicker(intervalMs: number, listener: () => void): () => void {
  const safeInterval = Math.max(5_000, intervalMs)
  const bucket = getOrCreateBucket(safeInterval)
  bucket.listeners.add(listener)

  if (bucket.timerId === null && typeof window !== 'undefined') {
    bucket.timerId = window.setInterval(() => {
      bucket.tick += 1
      for (const cb of bucket.listeners) {
        cb()
      }
    }, safeInterval)
  }

  return () => {
    bucket.listeners.delete(listener)
    if (bucket.listeners.size === 0 && bucket.timerId !== null) {
      window.clearInterval(bucket.timerId)
      bucket.timerId = null
      tickerBuckets.delete(safeInterval)
    }
  }
}

function getTickerSnapshot(intervalMs: number): number {
  const safeInterval = Math.max(5_000, intervalMs)
  return tickerBuckets.get(safeInterval)?.tick ?? 0
}

export interface RelativeTimeTickerProps {
  value?: string | null
  fallback?: string
  prefix?: string
  suffix?: string
  className?: string
  title?: string
  intervalMs?: number
}

/**
 * Leaf-level relative time label backed by a single shared ref-counted interval
 * so large tables and chat lists never re-render whole pages on clock ticks.
 */
export function RelativeTimeTicker({
  value,
  fallback = '—',
  prefix = '',
  suffix = '',
  className,
  title,
  intervalMs = 30_000,
}: RelativeTimeTickerProps): React.JSX.Element {
  const subscribe = React.useCallback(
    (cb: () => void) => subscribeTicker(intervalMs, cb),
    [intervalMs]
  )
  const getSnapshot = React.useCallback(
    () => getTickerSnapshot(intervalMs),
    [intervalMs]
  )

  // Subscribes only this leaf component to periodic clock ticks
  React.useSyncExternalStore(subscribe, getSnapshot, () => 0)

  if (!value || !value.trim()) {
    return <span className={cn('text-muted-foreground', className)}>{fallback}</span>
  }

  const rel = formatRelativeTime(value)
  const resolvedTitle = title ?? formatDateTime(value)

  return (
    <span title={resolvedTitle} className={cn('tabular-nums', className)}>
      {prefix}
      {rel === '—' ? fallback : rel}
      {suffix}
    </span>
  )
}
