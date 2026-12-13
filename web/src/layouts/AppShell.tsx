import * as React from 'react'
import { NavLink, Outlet, useLocation } from 'react-router-dom'
import {
  AlertTriangle,
  ClipboardList,
  Globe,
  HeartPulse,
  LayoutDashboard,
  ListChecks,
  Loader2,
  LogOut,
  Menu,
  MessageCircle,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  QrCode,
  RefreshCw,
  Search,
  Settings,
  ShoppingBag,
  Smartphone,
  Sun,
  Truck,
  Zap,
  type LucideIcon,
} from 'lucide-react'
import type { Account } from '@/types/index'
import type { UseOnboardingResult } from '@/hooks/useOnboarding'
import { useActionLock } from '@/hooks/useActionLock'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Separator } from '@/components/ui/separator'
import { Sheet, SheetContent, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

export interface NavItem {
  to: string
  label: string
  hint?: string
  icon: LucideIcon
  badge?: number
  matchPrefixes?: string[]
}

export interface NavGroup {
  label: string
  items: NavItem[]
}

interface MobileBottomNavItem {
  to: string
  label: string
  icon: LucideIcon
  matchPrefixes: string[]
  badgeKey?: string
}

const MOBILE_BOTTOM_NAV_ITEMS: MobileBottomNavItem[] = [
  {
    to: '/dashboard',
    label: '概览',
    icon: LayoutDashboard,
    matchPrefixes: ['/dashboard', '/overview'],
  },
  {
    to: '/orders',
    label: '订单',
    icon: ClipboardList,
    matchPrefixes: ['/orders'],
    badgeKey: '/orders',
  },
  {
    to: '/chat',
    label: '会话',
    icon: MessageCircle,
    matchPrefixes: ['/chat', '/rules', '/autoreply'],
  },
  {
    to: '/items',
    label: '商品',
    icon: ShoppingBag,
    matchPrefixes: ['/items', '/publish', '/cards'],
  },
  {
    to: '/delivery/rules',
    label: '发货',
    icon: Truck,
    matchPrefixes: ['/delivery'],
  },
]

export const APP_NAV_GROUPS: NavGroup[] = [
  {
    label: '日常经营',
    items: [
      {
        to: '/dashboard',
        label: '概览',
        hint: '经营数据、近期订单与店铺状态',
        icon: LayoutDashboard,
        matchPrefixes: ['/dashboard', '/overview'],
      },
      {
        to: '/orders',
        label: '订单',
        hint: '全渠道订单、补发、提醒收货与证据包',
        icon: ClipboardList,
        matchPrefixes: ['/orders'],
      },
      {
        to: '/chat',
        label: '客服会话',
        hint: '买家私信会话、关键词自动回复与 AI 客服',
        icon: MessageCircle,
        matchPrefixes: ['/chat', '/rules', '/autoreply'],
      },
    ],
  },
  {
    label: '商品与履约',
    items: [
      {
        to: '/items',
        label: '商品管理',
        hint: '闲鱼在售商品与标价、曝光擦亮、发布商品与模板',
        icon: ShoppingBag,
        matchPrefixes: ['/items', '/publish', '/cards'],
      },
      {
        to: '/delivery/rules',
        label: '自动发货',
        hint: '拍下发什么：发货规则、卡密库存、自动货源与缺货保护',
        icon: Truck,
        matchPrefixes: ['/delivery'],
      },
      {
        to: '/hub',
        label: '多渠道发卡',
        hint: '多渠道接入、自助提卡码与利润试算',
        icon: Globe,
        matchPrefixes: ['/hub', '/channels'],
      },
    ],
  },
  {
    label: '店铺配置',
    items: [
      {
        to: '/accounts',
        label: '账号与设置',
        hint: '闲鱼账号连接、消息通知、AI 与系统设置',
        icon: Settings,
        matchPrefixes: ['/accounts', '/settings'],
      },
    ],
  },
]

const THEME_STORAGE_KEY = 'xyhub_theme_daylight'
const SIDEBAR_STORAGE_KEY = 'xyhub_sidebar_collapsed'
const LEADING_EMOJI_RE = /^(?:[\u2600-\u27BF]|[\uD83C-\uDBFF][\uDC00-\uDFFF])[\uFE0F\u200D\s]*/

function matchesPrefixes(pathname: string, prefixes: string[]): boolean {
  if (pathname === '/' && prefixes.includes('/dashboard')) return true
  return prefixes.some(
    (prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`)
  )
}

function isNavItemActive(pathname: string, item: NavItem): boolean {
  const prefixes =
    item.matchPrefixes && item.matchPrefixes.length > 0 ? item.matchPrefixes : [item.to]
  return matchesPrefixes(pathname, prefixes)
}

export function useTheme() {
  const [dark, setDark] = React.useState<boolean>(() => {
    try {
      return localStorage.getItem(THEME_STORAGE_KEY) === 'dark'
    } catch {
      return false
    }
  })

  React.useEffect(() => {
    const root = document.documentElement
    root.classList.toggle('dark', dark)
    try {
      localStorage.setItem(THEME_STORAGE_KEY, dark ? 'dark' : 'light')
    } catch {
      // ignore storage errors
    }
  }, [dark])

  const toggle = React.useCallback(() => setDark((prev) => !prev), [])
  return { dark, setDark, toggle }
}

export interface AppShellProps {
  username?: string
  automationEnabled?: boolean
  automationBusy?: boolean
  onToggleAutomation?: (next: boolean) => void | Promise<void>
  syncing?: boolean
  onQuickSync?: () => void | Promise<void>
  onLogout?: () => void | Promise<void>
  badges?: Partial<Record<string, number>>
  onboarding?: Pick<
    UseOnboardingResult,
    'isCompleted' | 'isLoading' | 'completedCount' | 'progressPct' | 'steps'
  >
  realtimeConnected?: boolean
  onOpenCommandPalette?: () => void
  offlineAccounts?: Account[]
  keepaliveBusy?: boolean
  onQuickKeepalive?: (accounts: Account[]) => void | Promise<void>
  onOpenQrRecovery?: () => void
  onOpenMobileRelogin?: (account: Account) => void | Promise<void>
  children?: React.ReactNode
}

export function AppShell({
  username = 'admin',
  automationEnabled = false,
  automationBusy = false,
  onToggleAutomation,
  syncing = false,
  onQuickSync,
  onLogout,
  badges,
  onboarding,
  realtimeConnected = false,
  onOpenCommandPalette,
  offlineAccounts = [],
  keepaliveBusy = false,
  onQuickKeepalive,
  onOpenQrRecovery,
  onOpenMobileRelogin,
  children,
}: AppShellProps) {
  const location = useLocation()
  const { dark, toggle: toggleTheme } = useTheme()
  const { isLocked, runLocked } = useActionLock()
  const [mobileOpen, setMobileOpen] = React.useState(false)

  const isAutomationLocked = automationBusy || isLocked('shell:automation')
  const isSyncLocked = syncing || isLocked('shell:sync')
  const isKeepaliveLocked = keepaliveBusy || isLocked('shell:keepalive')
  const isMobileReloginLocked = isLocked('shell:mobile-relogin')
  const isLogoutLocked = isLocked('shell:logout')

  const [collapsed, setCollapsed] = React.useState<boolean>(() => {
    try {
      return localStorage.getItem(SIDEBAR_STORAGE_KEY) === '1'
    } catch {
      return false
    }
  })

  const toggleCollapsed = () => {
    setCollapsed((prev) => {
      const next = !prev
      try {
        localStorage.setItem(SIDEBAR_STORAGE_KEY, next ? '1' : '0')
      } catch {
        // ignore
      }
      return next
    })
  }

  const normalizedPathname = React.useMemo(() => {
    if (location.pathname === '/' || location.pathname === '/overview') return '/dashboard'
    return location.pathname
  }, [location.pathname])

  const activeEntry = React.useMemo(() => {
    for (const group of APP_NAV_GROUPS) {
      for (const item of group.items) {
        if (isNavItemActive(normalizedPathname, item)) {
          return { group, item }
        }
      }
    }
    return null
  }, [normalizedPathname])

  const isOnQuickstart =
    normalizedPathname === '/quickstart' || normalizedPathname.startsWith('/quickstart/')

  const breadcrumbGroup = isOnQuickstart
    ? '店铺配置'
    : activeEntry?.group.label || '工作台'

  const breadcrumbPage = React.useMemo(() => {
    if (isOnQuickstart) return '开店向导'
    if (normalizedPathname === '/publish' || normalizedPathname.startsWith('/publish/')) {
      return '发布商品'
    }
    return activeEntry?.item.label || 'xyhub'
  }, [activeEntry, isOnQuickstart, normalizedPathname])

  React.useEffect(() => {
    document.title = breadcrumbPage
      ? `${breadcrumbPage} · xyhub`
      : 'xyhub · 自动履约工作台'
  }, [breadcrumbPage])

  const showOnboardingCard = Boolean(
    onboarding && !onboarding.isCompleted && !onboarding.isLoading
  )

  const nextPendingStep = React.useMemo(
    () => onboarding?.steps.find((s) => !s.done) ?? null,
    [onboarding?.steps]
  )

  const renderOnboardingCard = (isCollapsed: boolean, onItemClick?: () => void) => {
    if (!showOnboardingCard || !onboarding) return null

    const cleanNextLabel = nextPendingStep
      ? nextPendingStep.shortLabel.replace(LEADING_EMOJI_RE, '')
      : ''

    if (isCollapsed) {
      return (
        <div className="px-2 pt-2.5 pb-1">
          <Tooltip>
            <TooltipTrigger asChild>
              <NavLink
                to="/quickstart"
                onClick={onItemClick}
                aria-current={isOnQuickstart ? 'page' : undefined}
                aria-label={`开店向导，已完成 ${onboarding.completedCount}/4`}
                className={cn(
                  'flex size-9 mx-auto items-center justify-center rounded-md border transition-colors',
                  isOnQuickstart
                    ? 'border-primary/30 bg-primary/[0.09] text-primary shadow-2xs dark:border-blue-400/30 dark:bg-primary/18 dark:text-blue-300'
                    : 'border-blue-200/75 bg-blue-50/50 text-primary hover:bg-blue-50/90 dark:border-blue-400/20 dark:bg-blue-500/10 dark:text-blue-300 dark:hover:bg-blue-500/18'
                )}
              >
                <ListChecks className="size-4 shrink-0" />
              </NavLink>
            </TooltipTrigger>
            <TooltipContent side="right">
              <div className="font-medium">
                开店向导（{onboarding.completedCount}/4）
              </div>
              {cleanNextLabel && (
                <div className="text-[11px] opacity-80">下一步：{cleanNextLabel}</div>
              )}
            </TooltipContent>
          </Tooltip>
        </div>
      )
    }

    return (
      <div className="px-2.5 pt-2.5 pb-1">
        <NavLink
          to="/quickstart"
          onClick={onItemClick}
          aria-current={isOnQuickstart ? 'page' : undefined}
          className={cn(
            'group block rounded-lg border p-2.5 transition-colors',
            isOnQuickstart
              ? 'border-primary/30 bg-primary/[0.08] text-foreground shadow-2xs dark:border-blue-400/30 dark:bg-primary/18'
              : 'border-blue-200/75 bg-blue-50/45 text-foreground hover:border-primary/35 hover:bg-blue-50/80 dark:border-blue-400/20 dark:bg-blue-500/[0.08] dark:hover:bg-blue-500/14'
          )}
        >
          <div className="flex items-center justify-between gap-2">
            <span className="truncate text-xs font-medium text-foreground">
              开店配置向导
            </span>
            <span className="shrink-0 text-[11px] font-medium text-muted-foreground tabular-nums">
              {onboarding.completedCount}/4
            </span>
          </div>
          <div
            role="progressbar"
            aria-label="开店向导进度"
            aria-valuenow={onboarding.completedCount}
            aria-valuemin={0}
            aria-valuemax={4}
            className="mt-2 h-1 w-full overflow-hidden rounded-full bg-muted"
          >
            <div
              className="h-full rounded-full bg-primary transition-[width] duration-300"
              style={{ width: `${Math.max(8, onboarding.progressPct)}%` }}
            />
          </div>
          {cleanNextLabel && (
            <div className="mt-1.5 truncate text-[11px] text-muted-foreground">
              下一步：{cleanNextLabel}
            </div>
          )}
        </NavLink>
      </div>
    )
  }

  const renderNav = (isCollapsed: boolean, onItemClick?: () => void) => (
    <div>
      {renderOnboardingCard(isCollapsed, onItemClick)}
      <nav aria-label="主导航菜单" className="flex flex-col gap-4 px-2 py-2.5">
        {APP_NAV_GROUPS.map((group) => (
          <div key={group.label} className="space-y-1">
            {!isCollapsed && (
              <div className="px-2.5 pb-0.5 text-[11px] font-medium tracking-wide text-muted-foreground">
                {group.label}
              </div>
            )}
            <div className="space-y-0.5">
              {group.items.map((item) => {
                const Icon = item.icon
                const badgeCount = badges?.[item.to]
                const isAccountsItem = item.to === '/accounts'
                const isItemActive = isNavItemActive(normalizedPathname, item)

                let badgeNode: React.ReactNode = null
                if (badgeCount !== undefined && badgeCount > 0) {
                  badgeNode = (
                    <Badge
                      variant="destructive"
                      className="h-5 min-w-5 px-1.5 text-[11px] tabular-nums"
                    >
                      {badgeCount > 99 ? '99+' : badgeCount}
                    </Badge>
                  )
                } else if (isAccountsItem && offlineAccounts.length > 0) {
                  badgeNode = (
                    <Badge
                      variant="destructive"
                      className="h-5 px-1.5 text-[11px] tabular-nums"
                    >
                      {offlineAccounts.length} 离线
                    </Badge>
                  )
                }

                const link = (
                  <NavLink
                    key={item.to}
                    to={item.to}
                    onClick={onItemClick}
                    aria-current={isItemActive ? 'page' : undefined}
                    className={cn(
                      'group flex min-h-9 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-[13px] transition-colors',
                      isCollapsed && 'size-9 mx-auto justify-center px-0',
                      isItemActive
                        ? 'bg-primary/[0.09] text-primary font-semibold dark:bg-primary/18 dark:text-blue-300'
                        : 'text-slate-600 hover:bg-slate-100/80 hover:text-foreground font-normal dark:text-slate-300 dark:hover:bg-white/5 dark:hover:text-white'
                    )}
                  >
                    <Icon
                      className={cn(
                        'size-4 shrink-0',
                        isItemActive
                          ? 'stroke-[2] text-primary dark:text-blue-300'
                          : 'stroke-[1.75] text-slate-500 group-hover:text-foreground dark:text-slate-400 dark:group-hover:text-white'
                      )}
                    />
                    {!isCollapsed && (
                      <>
                        <span className="flex-1 truncate">{item.label}</span>
                        {badgeNode}
                      </>
                    )}
                  </NavLink>
                )

                if (isCollapsed) {
                  return (
                    <Tooltip key={item.to}>
                      <TooltipTrigger asChild>{link}</TooltipTrigger>
                      <TooltipContent side="right">
                        <div className="font-medium">{item.label}</div>
                        {item.hint && <div className="text-[11px] opacity-80">{item.hint}</div>}
                      </TooltipContent>
                    </Tooltip>
                  )
                }
                return link
              })}
            </div>
          </div>
        ))}
      </nav>
    </div>
  )

  return (
    <TooltipProvider delayDuration={150}>
      <div className="flex h-screen w-full overflow-hidden bg-background text-foreground">
        {/* Desktop Sidebar */}
        <aside
          className={cn(
            'hidden md:flex flex-col border-r border-sidebar-border bg-sidebar text-sidebar-foreground transition-[width] duration-200 shrink-0',
            collapsed ? 'w-14' : 'w-56'
          )}
        >
          <div
            className={cn(
              'flex h-12 shrink-0 items-center border-b border-sidebar-border px-3',
              collapsed ? 'justify-center px-2' : 'justify-between'
            )}
          >
            <div className="flex min-w-0 items-center gap-2">
              <div className="flex size-6.5 shrink-0 items-center justify-center rounded-md bg-primary text-primary-foreground shadow-xs">
                <Zap className="size-3.5" />
              </div>
              {!collapsed && (
                <div className="flex min-w-0 items-baseline gap-1.5">
                  <span className="truncate text-sm font-semibold tracking-tight">xyhub</span>
                  <span className="truncate text-[11px] text-muted-foreground">商家台</span>
                </div>
              )}
            </div>
          </div>

          <ScrollArea className="min-h-0 flex-1">{renderNav(collapsed)}</ScrollArea>

          {/* Sidebar Footer: Collapse Toggle */}
          <div className="border-t border-sidebar-border p-1.5">
            <Button
              type="button"
              variant="ghost"
              size={collapsed ? 'icon-sm' : 'sm'}
              onClick={toggleCollapsed}
              aria-label={collapsed ? '展开侧边栏' : '收起侧边栏'}
              className={cn(
                'h-8 w-full text-xs text-muted-foreground hover:text-foreground',
                !collapsed && 'justify-start px-2'
              )}
              title={collapsed ? '展开侧边栏' : '收起侧边栏'}
            >
              {collapsed ? (
                <PanelLeftOpen className="size-4" />
              ) : (
                <>
                  <PanelLeftClose className="size-3.5" />
                  <span>收起导航</span>
                </>
              )}
            </Button>
          </div>
        </aside>

        {/* Mobile Drawer Sidebar */}
        <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
          <SheetContent side="left" className="flex w-64 flex-col gap-0 bg-sidebar p-0">
            <SheetHeader className="h-12 justify-center border-b border-sidebar-border px-3.5 py-0">
              <SheetTitle className="flex items-center gap-2 text-sm font-semibold">
                <span className="flex size-6 items-center justify-center rounded-md bg-primary text-primary-foreground shadow-xs">
                  <Zap className="size-3.5" />
                </span>
                <span>xyhub 商家台</span>
              </SheetTitle>
            </SheetHeader>
            <ScrollArea className="min-h-0 flex-1">
              {renderNav(false, () => setMobileOpen(false))}
            </ScrollArea>
            {onLogout && (
              <div className="border-t border-sidebar-border p-2.5">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={isLogoutLocked}
                  className="h-9 w-full justify-center gap-2 text-xs"
                  onClick={() => {
                    void runLocked('shell:logout', async () => {
                      setMobileOpen(false)
                      await onLogout()
                    })
                  }}
                >
                  {isLogoutLocked ? (
                    <Loader2 className="size-3.5 animate-spin" />
                  ) : (
                    <LogOut className="size-3.5" />
                  )}
                  <span>退出登录（{username}）</span>
                </Button>
              </div>
            )}
          </SheetContent>
        </Sheet>

        {/* Main Workspace */}
        <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
          {/* Slim h-12 (48px) Top Bar */}
          <header className="h-12 shrink-0 border-b border-border bg-card/90 backdrop-blur-sm">
            <div className="flex h-full items-center justify-between gap-2 px-3 sm:px-4">
              {/* Left: Mobile Menu Trigger + Quiet Single-Line Breadcrumb */}
              <div className="flex min-w-0 items-center gap-1.5">
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  className="size-8 md:hidden"
                  aria-label="打开导航菜单"
                  onClick={() => setMobileOpen(true)}
                >
                  <Menu className="size-4" />
                </Button>
                <nav
                  aria-label="当前位置"
                  className="flex min-w-0 items-center gap-1.5 text-sm"
                >
                  <span className="hidden truncate text-xs text-muted-foreground sm:inline">
                    {breadcrumbGroup}
                  </span>
                  <span
                    aria-hidden="true"
                    className="hidden text-xs text-muted-foreground/45 sm:inline"
                  >
                    /
                  </span>
                  <span className="truncate text-sm font-medium text-foreground">
                    {breadcrumbPage}
                  </span>
                </nav>
              </div>

              {/* Right: Sleek ⌘K Trigger + Combined SSE/Automation Control + Compact Actions */}
              <div className="flex shrink-0 items-center gap-1.5">
                {onOpenCommandPalette && (
                  <>
                    <button
                      type="button"
                      onClick={onOpenCommandPalette}
                      className="hidden h-8 cursor-pointer items-center gap-2 rounded-md border border-border bg-background/80 px-2.5 text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground lg:inline-flex"
                      title="打开全局搜索面板 (⌘K)"
                    >
                      <Search className="size-3.5 shrink-0" />
                      <span>搜索订单、商品或功能...</span>
                      <kbd className="ml-1.5 rounded border border-border bg-muted/70 px-1.5 py-0.5 font-mono text-[10px] leading-none text-muted-foreground">
                        ⌘K
                      </kbd>
                    </button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      onClick={onOpenCommandPalette}
                      aria-label="搜索订单、商品或功能"
                      className="size-8 text-muted-foreground hover:text-foreground lg:hidden"
                    >
                      <Search className="size-4" />
                    </Button>
                  </>
                )}

                {/* Unified Understated Inline Control: SSE Live Dot + Automation Switch */}
                <div className="inline-flex h-8 items-center gap-2 rounded-md border border-border bg-background/70 px-2.5 text-xs">
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <span className="inline-flex items-center gap-1.5 select-none">
                        <span
                          aria-hidden="true"
                          className={cn(
                            'size-1.5 shrink-0 rounded-full',
                            realtimeConnected
                              ? 'bg-emerald-500'
                              : 'bg-muted-foreground/45'
                          )}
                        />
                        <span className="font-medium text-foreground">
                          <span className="hidden sm:inline">自动值守</span>
                          <span className="sm:hidden">值守</span>
                        </span>
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      {realtimeConnected ? '实时推送正常' : '正在连接实时通道'}
                      {' · '}
                      {automationEnabled ? '24小时自动发货开启中' : '自动发货已暂停'}
                    </TooltipContent>
                  </Tooltip>

                  {onToggleAutomation && (
                    isAutomationLocked ? (
                      <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
                    ) : (
                      <Switch
                        checked={automationEnabled}
                        disabled={isAutomationLocked}
                        aria-label={
                          automationEnabled
                            ? '自动值守当前已开启，点击暂停'
                            : '自动值守当前已暂停，点击开启'
                        }
                        className="h-4 w-7 data-[state=checked]:bg-emerald-600 dark:data-[state=checked]:bg-emerald-500 [&_[data-slot=switch-thumb]]:size-3 [&_[data-slot=switch-thumb]]:data-[state=checked]:translate-x-3"
                        onCheckedChange={(next) => {
                          void runLocked('shell:automation', async () => {
                            await onToggleAutomation(next)
                          })
                        }}
                      />
                    )
                  )}
                </div>

                {/* Sync */}
                {onQuickSync && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-8 gap-1.5 px-2 text-xs text-muted-foreground hover:text-foreground"
                        disabled={isSyncLocked}
                        aria-label="同步闲鱼最新数据"
                        onClick={() => {
                          void runLocked('shell:sync', async () => {
                            await onQuickSync()
                          })
                        }}
                      >
                        <RefreshCw className={cn('size-3.5', isSyncLocked && 'animate-spin')} />
                        <span className="hidden xl:inline">同步</span>
                      </Button>
                    </TooltipTrigger>
                    <TooltipContent>同步全部在线闲鱼号的最新订单、商品与消息</TooltipContent>
                  </Tooltip>
                )}

                <Separator orientation="vertical" className="hidden h-4 sm:block" />

                {/* Theme Toggle */}
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-8 gap-1.5 rounded-full border border-border/80 bg-background/80 px-2.5 text-xs font-medium text-slate-600 hover:bg-accent hover:text-foreground dark:text-slate-200"
                      onClick={toggleTheme}
                      aria-label={dark ? '切换到浅色模式' : '切换到深色模式'}
                    >
                      {dark ? (
                        <>
                          <Moon className="size-3.5 text-blue-300" />
                          <span className="hidden sm:inline">深色</span>
                        </>
                      ) : (
                        <>
                          <Sun className="size-3.5 text-amber-600" />
                          <span className="hidden sm:inline">浅色</span>
                        </>
                      )}
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent>
                    {dark ? '当前深色模式 · 点击切换到明亮浅色' : '当前明亮浅色 · 点击切换到柔和深色'}
                  </TooltipContent>
                </Tooltip>

                {/* Logout */}
                {onLogout && (
                  <Tooltip>
                    <TooltipTrigger asChild>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={isLogoutLocked}
                        onClick={() => {
                          void runLocked('shell:logout', async () => {
                            await onLogout()
                          })
                        }}
                        aria-label={`退出登录 (${username})`}
                        className="hidden size-8 text-muted-foreground hover:text-foreground sm:inline-flex"
                      >
                        {isLogoutLocked ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <LogOut className="size-4" />
                        )}
                      </Button>
                    </TooltipTrigger>
                    <TooltipContent>退出登录 ({username})</TooltipContent>
                  </Tooltip>
                )}
              </div>
            </div>
          </header>

          {/* Calm Global Offline Account Alert Bar */}
          {offlineAccounts.length > 0 && (
            <div
              role="alert"
              className="shrink-0 border-b border-rose-200/90 bg-rose-50/80 px-4 py-2 dark:border-rose-500/25 dark:bg-rose-500/10"
            >
              <div className="mx-auto flex w-full max-w-[1440px] flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2 text-xs">
                  <AlertTriangle className="size-3.5 shrink-0 text-rose-700 dark:text-rose-400" />
                  <div className="min-w-0">
                    <span className="font-medium text-rose-800 dark:text-rose-300">
                      {offlineAccounts.length} 个闲鱼账号登录失效：
                    </span>
                    <span className="text-foreground">
                      {offlineAccounts
                        .slice(0, 3)
                        .map((a) => a.nickname || a.account_id)
                        .join('、')}
                      {offlineAccounts.length > 3 ? ` 等 ${offlineAccounts.length} 个` : ''}
                    </span>
                    <span className="hidden text-muted-foreground md:inline">
                      {' '}
                      · 离线期间暂停自动发货与回复
                    </span>
                  </div>
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                  {onQuickKeepalive && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="min-h-11 sm:min-h-0 sm:h-7 px-3 sm:px-2.5 text-xs"
                      disabled={isKeepaliveLocked}
                      onClick={() => {
                        void runLocked('shell:keepalive', async () => {
                          await onQuickKeepalive(offlineAccounts)
                        })
                      }}
                    >
                      {isKeepaliveLocked ? (
                        <Loader2 className="size-3 animate-spin" />
                      ) : (
                        <HeartPulse className="size-3" />
                      )}
                      自动续期
                    </Button>
                  )}
                  {onOpenQrRecovery && (
                    <Button
                      type="button"
                      size="sm"
                      variant="default"
                      className="min-h-11 sm:min-h-0 sm:h-7 px-3 sm:px-2.5 text-xs"
                      onClick={onOpenQrRecovery}
                    >
                      <QrCode className="size-3" />
                      扫码重登
                    </Button>
                  )}
                  {onOpenMobileRelogin && offlineAccounts[0] && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      disabled={isMobileReloginLocked}
                      className="min-h-11 sm:min-h-0 sm:h-7 px-3 sm:px-2.5 text-xs"
                      onClick={() => {
                        const firstAcc = offlineAccounts[0]
                        if (!firstAcc) return
                        void runLocked('shell:mobile-relogin', async () => {
                          await onOpenMobileRelogin(firstAcc)
                        })
                      }}
                    >
                      {isMobileReloginLocked ? (
                        <Loader2 className="size-3 animate-spin" />
                      ) : (
                        <Smartphone className="size-3" />
                      )}
                      远程链接
                    </Button>
                  )}
                </div>
              </div>
            </div>
          )}

          {/* Content Area */}
          <main className="min-w-0 flex-1 overflow-x-hidden overflow-y-auto">
            <div className="mx-auto w-full min-w-0 max-w-[1440px] p-4 pb-20 sm:p-5 sm:pb-20 md:pb-6">
              {children ?? <Outlet />}
            </div>
          </main>
        </div>

        {/* Fixed Mobile Bottom Thumb Navigation Bar (md:hidden) */}
        <nav
          aria-label="底部快捷导航"
          className="pb-safe fixed inset-x-0 bottom-0 z-40 border-t border-border bg-card/95 backdrop-blur-md md:hidden"
        >
          <div className="grid grid-cols-5 items-stretch gap-0.5 px-1.5 py-1">
            {MOBILE_BOTTOM_NAV_ITEMS.map((item) => {
              const Icon = item.icon
              const active = matchesPrefixes(normalizedPathname, item.matchPrefixes)
              const badgeCount = item.badgeKey ? badges?.[item.badgeKey] : undefined

              return (
                <NavLink
                  key={item.to}
                  to={item.to}
                  aria-current={active ? 'page' : undefined}
                  className={cn(
                    'relative flex min-h-12 flex-col items-center justify-center gap-0.5 rounded-md px-1 py-1 text-center transition-colors',
                    active
                      ? 'bg-primary/[0.09] font-semibold text-primary dark:bg-primary/18 dark:text-blue-300'
                      : 'text-slate-600 hover:text-foreground dark:text-slate-300'
                  )}
                >
                  <span className="relative inline-flex items-center justify-center">
                    <Icon
                      className={cn(
                        'size-4.5',
                        active
                          ? 'stroke-[2] text-primary dark:text-blue-300'
                          : 'stroke-[1.75]'
                      )}
                    />
                    {badgeCount !== undefined && badgeCount > 0 && (
                      <span className="absolute -top-1.5 -right-3 inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-destructive px-1 text-[10px] font-semibold leading-none text-destructive-foreground tabular-nums">
                        {badgeCount > 99 ? '99+' : badgeCount}
                      </span>
                    )}
                  </span>
                  <span className="max-w-full truncate text-[11px] leading-tight">
                    {item.label}
                  </span>
                </NavLink>
              )
            })}
          </div>
        </nav>
      </div>
    </TooltipProvider>
  )
}
