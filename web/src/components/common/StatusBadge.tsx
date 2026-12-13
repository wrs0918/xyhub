import type * as React from 'react'
import {
  STATUS_DOT_CLASSES,
  STATUS_TONE_CLASSES,
  type StatusTone,
} from '@/lib/status-tokens'
import { cn } from '@/lib/utils'

export type { StatusTone }

export interface StatusBadgeProps {
  tone: StatusTone
  label: React.ReactNode
  dot?: boolean
  pulse?: boolean
  icon?: React.ReactNode
  title?: string
  className?: string
}

const LEADING_EMOJI_RE = /^(?:[\u2600-\u27BF]|[\uD83C-\uDBFF][\uDC00-\uDFFF])[\uFE0F\u200D\s]*/

export function StatusBadge({
  tone,
  label,
  dot = false,
  pulse = false,
  icon,
  title,
  className,
}: StatusBadgeProps): React.JSX.Element {
  const showDot = (dot || pulse) && !icon
  const cleanLabel =
    typeof label === 'string' ? label.replace(LEADING_EMOJI_RE, '') : label

  return (
    <span
      data-slot="status-badge"
      data-tone={tone}
      title={title}
      className={cn(
        'inline-flex w-fit shrink-0 items-center justify-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium whitespace-nowrap transition-colors [&>svg]:size-3 [&>svg]:shrink-0 [&>svg]:pointer-events-none',
        STATUS_TONE_CLASSES[tone],
        className
      )}
    >
      {icon}
      {showDot && (
        <span aria-hidden="true" className="relative inline-flex size-1.5 shrink-0">
          {pulse && (
            <span
              className={cn(
                'absolute inline-flex size-full rounded-full opacity-70 motion-safe:animate-ping',
                STATUS_DOT_CLASSES[tone]
              )}
            />
          )}
          <span
            className={cn(
              'relative inline-flex size-1.5 rounded-full',
              STATUS_DOT_CLASSES[tone]
            )}
          />
        </span>
      )}
      <span>{cleanLabel}</span>
    </span>
  )
}
