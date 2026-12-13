import type * as React from 'react'
import { Slot } from '@radix-ui/react-slot'
import { cva, type VariantProps } from 'class-variance-authority'
import { cn } from '@/lib/utils'

const badgeVariants = cva(
  'inline-flex items-center justify-center rounded-md border px-2 py-0.5 text-xs font-medium w-fit whitespace-nowrap shrink-0 [&>svg]:size-3 gap-1 [&>svg]:pointer-events-none transition-colors',
  {
    variants: {
      variant: {
        default: 'border-transparent bg-primary text-primary-foreground',
        secondary: 'border-border/80 bg-secondary text-secondary-foreground',
        destructive:
          'border-rose-600/25 bg-rose-500/10 text-rose-800 dark:border-rose-400/30 dark:bg-rose-500/20 dark:text-rose-200',
        success:
          'border-emerald-600/20 bg-emerald-500/10 text-emerald-800 dark:border-emerald-400/30 dark:bg-emerald-500/18 dark:text-emerald-200',
        warning:
          'border-amber-600/25 bg-amber-500/12 text-amber-800 dark:border-amber-400/30 dark:bg-amber-500/18 dark:text-amber-200',
        info:
          'border-blue-600/20 bg-blue-500/10 text-blue-700 dark:border-blue-400/30 dark:bg-blue-500/18 dark:text-blue-200',
        outline: 'text-foreground border-border bg-card/60',
      },
    },
    defaultVariants: {
      variant: 'default',
    },
  }
)

export interface BadgeProps
  extends React.ComponentProps<'span'>,
    VariantProps<typeof badgeVariants> {
  asChild?: boolean
}

function Badge({ className, variant, asChild = false, ...props }: BadgeProps) {
  const Comp = asChild ? Slot : 'span'
  return (
    <Comp
      data-slot="badge"
      className={cn(badgeVariants({ variant }), className)}
      {...props}
    />
  )
}

export { Badge, badgeVariants }
