import type * as React from 'react'
import type { LucideIcon } from 'lucide-react'
import { Inbox } from 'lucide-react'
import { cn } from '@/lib/utils'

export interface EmptyStateProps {
  icon?: LucideIcon
  title: string
  description?: React.ReactNode
  action?: React.ReactNode
  className?: string
}

export function EmptyState({
  icon: Icon = Inbox,
  title,
  description,
  action,
  className,
}: EmptyStateProps) {
  return (
    <div
      className={cn(
        'flex flex-col items-center justify-center rounded-lg border border-dashed border-border bg-card/80 px-6 py-10 text-center',
        className
      )}
    >
      <div className="mb-3 flex size-10 items-center justify-center rounded-xl border border-blue-100 bg-blue-50/75 text-primary dark:border-blue-400/20 dark:bg-blue-500/15 dark:text-blue-300">
        <Icon className="size-4.5" />
      </div>
      <h2 className="text-sm font-medium tracking-tight text-foreground">{title}</h2>
      {description && (
        <div className="mt-1 max-w-md text-xs leading-relaxed text-muted-foreground">
          {description}
        </div>
      )}
      {action && (
        <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
          {action}
        </div>
      )}
    </div>
  )
}
