import * as React from 'react'
import { ArrowRight, BookOpen, Check, ChevronRight, X } from 'lucide-react'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'

export interface NoviceGuideStep {
  title: string
  description?: string
  done?: boolean
  actionLabel?: string
  onClick?: () => void
}

export interface NoviceGuideCardProps {
  storageKey: string
  title?: string
  subtitle?: string
  steps: NoviceGuideStep[]
  className?: string
}

export function NoviceGuideCard({
  storageKey,
  title = '配置引导',
  subtitle,
  steps,
  className,
}: NoviceGuideCardProps) {
  const [collapsed, setCollapsed] = React.useState<boolean>(() => {
    try {
      return localStorage.getItem(storageKey) === '1'
    } catch {
      return false
    }
  })

  const setDismissed = (next: boolean) => {
    setCollapsed(next)
    try {
      if (next) {
        localStorage.setItem(storageKey, '1')
      } else {
        localStorage.removeItem(storageKey)
      }
    } catch {
      // ignore storage errors
    }
  }

  const hasDoneTracking = steps.some((s) => typeof s.done === 'boolean')
  const doneCount = steps.filter((s) => s.done).length

  if (collapsed) {
    return (
      <div className={cn('flex items-center', className)}>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="h-8 gap-1.5 border-dashed px-3 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => setDismissed(false)}
        >
          <BookOpen className="size-3.5" />
          <span>展开{title}</span>
          {hasDoneTracking && (
            <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-foreground tabular-nums">
              {doneCount}/{steps.length}
            </span>
          )}
        </Button>
      </div>
    )
  }

  return (
    <section
      aria-label={title}
      className={cn(
        'rounded-lg border border-border bg-card px-4 py-3 shadow-2xs',
        className
      )}
    >
      <div className="flex flex-wrap items-center justify-between gap-2 pb-2.5">
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
            <BookOpen className="size-3.5 shrink-0 text-primary dark:text-blue-300" />
            <span>{title}</span>
          </span>
          {hasDoneTracking && (
            <span
              className={cn(
                'inline-flex items-center rounded px-1.5 py-0.5 text-[11px] font-medium tabular-nums',
                doneCount === steps.length
                  ? 'bg-emerald-500/12 text-emerald-800 dark:text-emerald-200'
                  : 'bg-blue-50 text-blue-700 dark:bg-blue-500/15 dark:text-blue-200'
              )}
            >
              {doneCount}/{steps.length}
            </span>
          )}
          {subtitle && <span className="text-muted-foreground">{subtitle}</span>}
        </div>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
          onClick={() => setDismissed(true)}
          aria-label="收起配置引导"
        >
          <span>收起</span>
          <X className="size-3.5" />
        </Button>
      </div>

      <div
        className={cn(
          'grid gap-2',
          steps.length >= 4
            ? 'sm:grid-cols-2 lg:grid-cols-4'
            : steps.length === 2
              ? 'sm:grid-cols-2'
              : 'sm:grid-cols-3'
        )}
      >
        {steps.map((step, idx) => {
          const stepNumber = idx + 1
          const isLast = idx === steps.length - 1
          const isInteractive = typeof step.onClick === 'function'

          const inner = (
            <>
              <span
                className={cn(
                  'flex size-5 shrink-0 items-center justify-center rounded text-[11px] font-semibold tabular-nums',
                  step.done
                    ? 'bg-emerald-500/14 text-emerald-800 dark:text-emerald-200'
                    : 'bg-blue-50 text-blue-700 ring-1 ring-inset ring-blue-600/15 dark:bg-blue-500/15 dark:text-blue-200 dark:ring-blue-400/25'
                )}
              >
                {step.done ? <Check className="size-3 stroke-[2.5]" /> : stepNumber}
              </span>
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-xs font-medium leading-snug text-foreground">
                    {step.title}
                  </span>
                  {step.done && (
                    <span className="text-[11px] text-emerald-700 dark:text-emerald-300">
                      已完成
                    </span>
                  )}
                </div>
                {step.description && (
                  <div className="text-xs leading-relaxed text-muted-foreground">
                    {step.description}
                  </div>
                )}
                {(step.actionLabel || isInteractive) && (
                  <div className="pt-0.5">
                    <span className="inline-flex items-center gap-1 text-xs font-medium text-primary group-hover:underline dark:text-blue-300">
                      <span>{step.actionLabel || (step.done ? '查看' : '前往配置')}</span>
                      <ArrowRight className="size-3" />
                    </span>
                  </div>
                )}
              </div>
            </>
          )

          return (
            <div key={idx} className="relative flex items-stretch gap-2">
              {isInteractive ? (
                <button
                  type="button"
                  onClick={step.onClick}
                  className={cn(
                    'group flex min-h-12 flex-1 cursor-pointer items-start gap-2.5 rounded-md border border-border bg-background/60 px-3 py-2.5 text-left transition-colors hover:border-primary/35 hover:bg-blue-50/35 dark:hover:border-blue-400/35 dark:hover:bg-blue-500/[0.08]'
                  )}
                >
                  {inner}
                </button>
              ) : (
                <div className="flex flex-1 items-start gap-2.5 rounded-md border border-border bg-background/45 px-3 py-2.5">
                  {inner}
                </div>
              )}
              {!isLast && (
                <ChevronRight className="hidden size-3.5 shrink-0 self-center text-muted-foreground/40 lg:block" />
              )}
            </div>
          )
        })}
      </div>
    </section>
  )
}
