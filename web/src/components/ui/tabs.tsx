import type * as React from 'react'
import * as TabsPrimitive from '@radix-ui/react-tabs'
import { cn } from '@/lib/utils'

function Tabs({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Root>) {
  return (
    <TabsPrimitive.Root
      data-slot="tabs"
      className={cn('flex min-w-0 max-w-full flex-col gap-3', className)}
      {...props}
    />
  )
}

function TabsList({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.List>) {
  return (
    <TabsPrimitive.List
      data-slot="tabs-list"
      className={cn(
        'bg-muted/85 text-muted-foreground inline-flex min-h-9 h-auto w-fit max-w-full flex-wrap items-center justify-start overflow-visible rounded-lg border border-border/60 p-1 gap-1',
        className
      )}
      {...props}
    />
  )
}

function TabsTrigger({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Trigger>) {
  return (
    <TabsPrimitive.Trigger
      data-slot="tabs-trigger"
      className={cn(
        'data-[state=active]:bg-card data-[state=active]:text-primary dark:data-[state=active]:text-blue-300 data-[state=active]:border-border/70 data-[state=active]:font-semibold focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/40 inline-flex shrink-0 items-center justify-center gap-1.5 rounded-md border border-transparent px-3 py-1 text-xs sm:text-sm font-medium whitespace-nowrap transition-colors outline-none cursor-pointer disabled:pointer-events-none disabled:opacity-50 data-[state=active]:shadow-2xs hover:text-foreground [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*="size-"])]:size-3.5',
        className
      )}
      {...props}
    />
  )
}

function TabsContent({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Content>) {
  return (
    <TabsPrimitive.Content
      data-slot="tabs-content"
      className={cn('min-w-0 max-w-full flex-1 outline-none data-[state=inactive]:hidden', className)}
      {...props}
    />
  )
}

export { Tabs, TabsList, TabsTrigger, TabsContent }
