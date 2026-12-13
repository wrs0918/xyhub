import * as React from 'react'
import { Slot } from '@radix-ui/react-slot'
import { cva, type VariantProps } from 'class-variance-authority'
import { cn } from '@/lib/utils'

const buttonVariants = cva(
  "inline-flex items-center justify-center gap-1.5 whitespace-nowrap rounded-md text-sm font-medium transition-colors disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-4 shrink-0 [&_svg]:shrink-0 outline-none focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-offset-1 cursor-pointer",
  {
    variants: {
      variant: {
        default:
          'bg-primary text-primary-foreground shadow-[0_1px_2px_rgba(37,99,235,0.22)] hover:bg-primary/92 dark:shadow-[0_1px_2px_rgba(15,23,42,0.35)]',
        destructive:
          'bg-destructive text-destructive-foreground shadow-2xs hover:bg-destructive/90 focus-visible:ring-destructive/40',
        outline:
          'border border-border bg-card text-foreground shadow-2xs hover:border-slate-300 hover:bg-accent/70 hover:text-accent-foreground dark:hover:border-slate-600',
        secondary: 'bg-secondary text-secondary-foreground hover:bg-secondary/80',
        ghost: 'hover:bg-accent hover:text-accent-foreground',
        link: 'text-primary underline-offset-4 hover:underline dark:text-blue-300',
      },
      size: {
        default: 'min-h-11 sm:min-h-0 h-11 sm:h-9 px-3.5 py-2 has-[>svg]:px-3',
        sm: 'min-h-11 sm:min-h-0 h-11 sm:h-8 rounded-md gap-1.5 px-3 sm:px-2.5 text-xs has-[>svg]:px-2.5',
        lg: 'min-h-11 sm:min-h-0 h-11 sm:h-10 rounded-md px-5 has-[>svg]:px-4',
        icon: 'size-11 sm:size-9',
        'icon-sm': 'size-11 sm:size-8',
      },
    },
    defaultVariants: {
      variant: 'default',
      size: 'default',
    },
  }
)

export interface ButtonProps
  extends React.ComponentProps<'button'>,
    VariantProps<typeof buttonVariants> {
  asChild?: boolean
}

function Button({ className, variant, size, asChild = false, ...props }: ButtonProps) {
  const Comp = asChild ? Slot : 'button'
  return (
    <Comp
      data-slot="button"
      className={cn(buttonVariants({ variant, size, className }))}
      {...props}
    />
  )
}

export { Button, buttonVariants }
