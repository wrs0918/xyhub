import type * as React from 'react'
import type { LucideIcon } from 'lucide-react'
import { cn } from '@/lib/utils'

export interface StatCardProps {
  label: string
  value: React.ReactNode
  hint?: React.ReactNode
  icon?: LucideIcon
  tone?: 'default' | 'primary' | 'success' | 'warning' | 'destructive'
  onClick?: () => void
  className?: string
}

const toneIconMap: Record<NonNullable<StatCardProps['tone']>, string> = {
  default: 'bg-muted text-muted-foreground',
  primary: 'bg-primary/12 text-primary',
  success: 'bg-emerald-500/12 text-emerald-600 dark:text-emerald-400',
  warning: 'bg-amber-500/15 text-amber-600 dark:text-amber-400',
  destructive: 'bg-destructive/12 text-destructive',
}

export function StatCard({
  label,
  value,
  hint,
  icon: Icon,
  tone = 'default',
  onClick,
  className,
}: StatCardProps) {
  const Comp = onClick ? 'button' : 'div'
  return (
    <Comp
      type={onClick ? 'button' : undefined}
      onClick={onClick}
      className={cn(
        'bg-card text-card-foreground flex items-start justify-between gap-3 rounded-xl border p-4 text-left shadow-xs transition-colors',
        onClick && 'hover:border-primary/40 hover:bg-accent/30 cursor-pointer',
        className
      )}
    >
      <div className="min-w-0 space-y-1">
        <p className="text-xs font-medium text-muted-foreground">{label}</p>
        <div className="text-2xl font-semibold tracking-tight tabular-nums">{value}</div>
        {hint && <p className="text-xs text-muted-foreground truncate">{hint}</p>}
      </div>
      {Icon && (
        <div
          className={cn(
            'flex size-9 shrink-0 items-center justify-center rounded-lg',
            toneIconMap[tone]
          )}
        >
          <Icon className="size-4" />
        </div>
      )}
    </Comp>
  )
}
