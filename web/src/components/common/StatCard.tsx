import type * as React from 'react'
import { ChevronRight, type LucideIcon } from 'lucide-react'
import { cn } from '@/lib/utils'

export type StatCardTone = 'default' | 'primary' | 'success' | 'warning' | 'destructive'

export interface StatCardProps {
  label: string
  value: React.ReactNode
  hint?: React.ReactNode
  icon?: LucideIcon
  tone?: StatCardTone
  badge?: React.ReactNode
  onClick?: () => void
  className?: string
}

const STAT_TONE_ICON_CLASSES: Record<StatCardTone, string> = {
  default: 'bg-slate-100/80 text-slate-600 dark:bg-slate-800 dark:text-slate-300',
  primary: 'bg-blue-50 text-blue-600 dark:bg-blue-500/15 dark:text-blue-300',
  success: 'bg-emerald-50 text-emerald-600 dark:bg-emerald-500/15 dark:text-emerald-300',
  warning: 'bg-amber-50 text-amber-600 dark:bg-amber-500/15 dark:text-amber-300',
  destructive: 'bg-rose-50 text-rose-600 dark:bg-rose-500/15 dark:text-rose-300',
}

export function StatCard({
  label,
  value,
  hint,
  icon: Icon,
  tone = 'default',
  badge,
  onClick,
  className,
}: StatCardProps) {
  const Comp = onClick ? 'button' : 'div'
  return (
    <Comp
      type={onClick ? 'button' : undefined}
      onClick={onClick}
      className={cn(
        'bg-card text-card-foreground group flex flex-col justify-between rounded-lg border border-border p-4 text-left shadow-2xs transition-all',
        onClick &&
          'w-full cursor-pointer hover:border-primary/35 hover:bg-blue-50/20 hover:shadow-xs dark:hover:border-blue-400/35 dark:hover:bg-blue-500/[0.06] focus-visible:ring-2 focus-visible:ring-ring',
        className
      )}
    >
      <div className="flex w-full items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-xs font-medium text-muted-foreground">
            {label}
          </span>
          {badge}
        </div>
        {Icon ? (
          <span
            aria-hidden="true"
            className={cn(
              'flex size-8 shrink-0 items-center justify-center rounded-lg transition-colors',
              STAT_TONE_ICON_CLASSES[tone]
            )}
          >
            <Icon className="size-4 shrink-0" />
          </span>
        ) : onClick ? (
          <ChevronRight className="size-4 shrink-0 text-muted-foreground/60 transition-transform group-hover:translate-x-0.5 group-hover:text-primary dark:group-hover:text-blue-300" />
        ) : null}
      </div>

      <div className="mt-1.5 text-2xl font-semibold tracking-tight text-foreground tabular-nums">
        {value}
      </div>

      {hint && (
        <div className="mt-1 line-clamp-2 text-xs leading-normal text-muted-foreground">
          {hint}
        </div>
      )}
    </Comp>
  )
}
