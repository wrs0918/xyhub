import type * as React from 'react'
import type { LucideIcon } from 'lucide-react'
import { NavLink, useLocation } from 'react-router-dom'
import { cn } from '@/lib/utils'

export interface SectionSubNavItem {
  to: string
  label: string
  description?: string
  icon?: LucideIcon
  badge?: string | number
  active?: boolean
}

export interface SectionSubNavProps {
  items: SectionSubNavItem[]
  actions?: React.ReactNode
  className?: string
}

const LEADING_EMOJI_RE = /^(?:[\u2600-\u27BF]|[\uD83C-\uDBFF][\uDC00-\uDFFF])[\uFE0F\u200D\s]*/

function normalizePath(pathname: string): string {
  if (pathname === '/autoreply') return '/rules'
  if (pathname === '/channels') return '/hub'
  if (pathname === '/delivery') return '/delivery/rules'
  return pathname
}

function resolveActiveIndex(
  items: SectionSubNavItem[],
  currentPathname: string,
  currentSearch: string
): number {
  const explicitIdx = items.findIndex((item) => item.active === true)
  if (explicitIdx >= 0) return explicitIdx

  const currentPath = normalizePath(currentPathname)
  const currentParams = new URLSearchParams(currentSearch)

  const parsed = items.map((item, idx) => {
    const [rawPath, rawQuery = ''] = item.to.split('?')
    const targetPath = normalizePath(rawPath || '/')
    const targetParams = new URLSearchParams(rawQuery)
    const pathMatches =
      currentPath === targetPath ||
      (targetPath !== '/' && currentPath.startsWith(`${targetPath}/`))
    return { idx, item, targetPath, targetParams, pathMatches }
  })

  const pathMatching = parsed.filter((p) => p.pathMatches && p.item.active !== false)
  if (pathMatching.length === 0) return -1

  // 1. Prefer items with explicit query params that match current URL query params
  let bestQueryMatch = -1
  let bestQueryParamCount = 0
  for (const candidate of pathMatching) {
    const entries = Array.from(candidate.targetParams.entries())
    if (entries.length === 0) continue
    const allMatch = entries.every(([k, v]) => currentParams.get(k) === v)
    if (allMatch && entries.length > bestQueryParamCount) {
      bestQueryParamCount = entries.length
      bestQueryMatch = candidate.idx
    }
  }
  if (bestQueryMatch >= 0) return bestQueryMatch

  // 2. Otherwise prefer the most specific path-matching item without query params
  const bareMatches = pathMatching.filter(
    (c) => Array.from(c.targetParams.keys()).length === 0
  )
  if (bareMatches.length > 0) {
    bareMatches.sort((a, b) => b.targetPath.length - a.targetPath.length)
    return bareMatches[0]!.idx
  }

  // 3. Fallback when all path-matching items carry query params (e.g. /settings -> /settings?tab=basic)
  const first = pathMatching[0]!
  const hasConflictingParam = Array.from(first.targetParams.keys()).some((k) =>
    currentParams.has(k)
  )
  return hasConflictingParam ? -1 : first.idx
}

export function SectionSubNav({ items, actions, className }: SectionSubNavProps) {
  const location = useLocation()

  if (!items || items.length === 0) return null

  const activeIdx = resolveActiveIndex(items, location.pathname, location.search)

  return (
    <div
      className={cn(
        'flex min-h-10 flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b border-border',
        className
      )}
    >
      <nav
        aria-label="分区导航"
        className="-mb-px flex flex-wrap items-center gap-x-5 gap-y-1"
      >
        {items.map((item, idx) => {
          const Icon = item.icon
          const active = idx === activeIdx
          const showBadge =
            item.badge !== undefined && item.badge !== null && item.badge !== ''
          const cleanLabel = item.label.replace(LEADING_EMOJI_RE, '')

          return (
            <NavLink
              key={item.to}
              to={item.to}
              title={item.description}
              aria-current={active ? 'page' : undefined}
              className={cn(
                'group inline-flex min-h-10 items-center gap-1.5 border-b-2 px-0.5 py-2 text-sm whitespace-nowrap transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1',
                active
                  ? 'border-primary font-semibold text-primary dark:border-blue-400 dark:text-blue-300'
                  : 'border-transparent text-slate-600 hover:border-slate-300 hover:text-foreground dark:text-slate-300 dark:hover:border-slate-600 dark:hover:text-white'
              )}
            >
              {Icon && (
                <Icon
                  className={cn(
                    'size-3.5 shrink-0 transition-colors',
                    active
                      ? 'text-primary dark:text-blue-300'
                      : 'text-slate-400 group-hover:text-foreground dark:text-slate-400 dark:group-hover:text-white'
                  )}
                />
              )}
              <span>{cleanLabel}</span>
              {showBadge && (
                <span
                  className={cn(
                    'inline-flex h-4.5 min-w-4.5 items-center justify-center rounded px-1.5 text-[11px] font-medium tabular-nums leading-none',
                    active
                      ? 'bg-primary/10 text-primary dark:bg-primary/20 dark:text-blue-200'
                      : 'bg-slate-200/75 text-slate-700 dark:bg-slate-700/70 dark:text-slate-200'
                  )}
                >
                  {typeof item.badge === 'number' && item.badge > 99
                    ? '99+'
                    : item.badge}
                </span>
              )}
            </NavLink>
          )
        })}
      </nav>

      {actions && (
        <div className="flex shrink-0 flex-wrap items-center gap-2 py-1">{actions}</div>
      )}
    </div>
  )
}
