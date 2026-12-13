import * as React from 'react'
import { Check, Copy } from 'lucide-react'
import { toast } from 'sonner'
import { cn, copyToClipboard } from '@/lib/utils'

export type CopyControlSize = 'xs' | 'sm' | 'default'

export interface CopyButtonProps {
  value: string
  label?: string
  buttonText?: string
  copiedText?: string
  className?: string
  size?: CopyControlSize
  variant?: 'ghost' | 'outline' | 'secondary'
  disabled?: boolean
}

export function CopyButton({
  value,
  label,
  buttonText,
  copiedText,
  className,
  size = 'sm',
  variant = 'ghost',
  disabled = false,
}: CopyButtonProps): React.JSX.Element {
  const [copied, setCopied] = React.useState(false)
  const timerRef = React.useRef<number | null>(null)

  React.useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
      }
    }
  }, [])

  const trimmed = (value ?? '').trim()
  const ariaLabel = label ? `复制${label}` : trimmed ? `复制 ${trimmed}` : '复制内容'

  const handleCopy = async (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation()
    if (!trimmed || disabled) return
    const ok = await copyToClipboard(value)
    if (ok) {
      setCopied(true)
      toast.success(label ? `已复制${label}` : '已复制到剪贴板')
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
      }
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null
        setCopied(false)
      }, 1500)
    } else {
      toast.error('复制失败，请手动选中复制')
    }
  }

  const sizeCls =
    size === 'xs'
      ? buttonText
        ? 'min-h-6 px-1.5 py-0.5 text-[11px] gap-1'
        : 'size-6 p-0.5'
      : size === 'sm'
        ? buttonText
          ? 'min-h-7 px-2 py-1 text-xs gap-1'
          : 'size-7 p-1'
        : buttonText
          ? 'min-h-9 px-3 py-1.5 text-xs gap-1.5'
          : 'size-9 p-1.5'

  const variantCls =
    variant === 'outline'
      ? 'border border-input bg-background hover:bg-accent hover:text-accent-foreground shadow-2xs'
      : variant === 'secondary'
        ? 'bg-secondary text-secondary-foreground hover:bg-secondary/80'
        : 'text-muted-foreground hover:bg-muted hover:text-foreground'

  const iconSizeCls = size === 'xs' ? 'size-3' : size === 'sm' ? 'size-3.5' : 'size-4'

  return (
    <button
      type="button"
      disabled={disabled || !trimmed}
      onClick={(e) => {
        void handleCopy(e)
      }}
      onKeyDown={(e) => {
        e.stopPropagation()
      }}
      title={ariaLabel}
      aria-label={ariaLabel}
      className={cn(
        'inline-flex shrink-0 items-center justify-center rounded-md font-medium transition-colors cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-ring/60 disabled:pointer-events-none disabled:opacity-40',
        sizeCls,
        variantCls,
        copied && 'text-emerald-600 dark:text-emerald-400',
        className
      )}
    >
      {copied ? (
        <Check className={cn(iconSizeCls, 'shrink-0 text-emerald-600 dark:text-emerald-400')} />
      ) : (
        <Copy className={cn(iconSizeCls, 'shrink-0')} />
      )}
      {buttonText ? <span>{copied ? (copiedText ?? '已复制') : buttonText}</span> : null}
    </button>
  )
}

export interface CopyableTextProps {
  value: string
  display?: React.ReactNode
  label?: string
  mono?: boolean
  truncateMaxWidth?: string
  className?: string
  textClassName?: string
  iconOnly?: boolean
  size?: CopyControlSize
}

export function CopyableText({
  value,
  display,
  label,
  mono = true,
  truncateMaxWidth,
  className,
  textClassName,
  iconOnly = false,
  size = 'xs',
}: CopyableTextProps): React.JSX.Element {
  const [copied, setCopied] = React.useState(false)
  const timerRef = React.useRef<number | null>(null)

  React.useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
      }
    }
  }, [])

  const trimmed = (value ?? '').trim()
  if (!trimmed) {
    return <span className={cn('text-muted-foreground', className)}>—</span>
  }

  if (iconOnly) {
    return (
      <CopyButton
        value={value}
        label={label}
        size={size}
        className={className}
      />
    )
  }

  const ariaLabel = label ? `复制${label}` : `复制 ${trimmed}`
  const isTailwindMaxW = Boolean(truncateMaxWidth && truncateMaxWidth.startsWith('max-w-'))
  const inlineMaxWidthStyle =
    truncateMaxWidth && !isTailwindMaxW ? { maxWidth: truncateMaxWidth } : undefined

  const handleCopy = async (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation()
    const ok = await copyToClipboard(value)
    if (ok) {
      setCopied(true)
      toast.success(label ? `已复制${label}` : '已复制到剪贴板')
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current)
      }
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null
        setCopied(false)
      }, 1500)
    } else {
      toast.error('复制失败，请手动选中复制')
    }
  }

  const iconSizeCls = size === 'xs' ? 'size-3' : size === 'sm' ? 'size-3.5' : 'size-4'

  return (
    <button
      type="button"
      onClick={(e) => {
        void handleCopy(e)
      }}
      onKeyDown={(e) => {
        e.stopPropagation()
      }}
      title={`${ariaLabel}：${trimmed}`}
      aria-label={ariaLabel}
      className={cn(
        'group/copy inline-flex max-w-full min-w-0 items-center gap-1 rounded px-1 py-0.5 -mx-1 text-left transition-colors hover:bg-muted/80 cursor-pointer outline-none focus-visible:ring-2 focus-visible:ring-ring/60',
        size === 'default' ? 'text-sm' : 'text-xs',
        className
      )}
    >
      <span
        translate={mono ? 'no' : undefined}
        style={inlineMaxWidthStyle}
        className={cn(
          'truncate',
          mono && 'font-mono tabular-nums',
          isTailwindMaxW && truncateMaxWidth,
          textClassName
        )}
      >
        {display ?? value}
      </span>
      {copied ? (
        <Check
          className={cn(iconSizeCls, 'shrink-0 text-emerald-600 dark:text-emerald-400')}
          aria-hidden="true"
        />
      ) : (
        <Copy
          className={cn(
            iconSizeCls,
            'shrink-0 text-muted-foreground/70 transition-opacity group-hover/copy:text-foreground'
          )}
          aria-hidden="true"
        />
      )}
    </button>
  )
}
