import * as React from 'react'
import { NavLink, Outlet, useLocation } from 'react-router-dom'
import {
  Bot,
  ClipboardList,
  Compass,
  Database,
  Globe,
  LayoutDashboard,
  LogOut,
  Menu,
  MessageCircle,
  Moon,
  PackageCheck,
  PanelLeftClose,
  PanelLeftOpen,
  RefreshCw,
  Settings,
  ShoppingBag,
  Sparkles,
  Store,
  Sun,
  Truck,
  Waypoints,
  Zap,
  type LucideIcon,
} from 'lucide-react'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { Badge } from '@/components/ui/badge'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Separator } from '@/components/ui/separator'
import { Sheet, SheetContent, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip'

export interface NavItem {
  to: string
  label: string
  hint?: string
  icon: LucideIcon
  badge?: number
}

export interface NavGroup {
  label: string
  items: NavItem[]
}

export const APP_NAV_GROUPS: NavGroup[] = [
  {
    label: '开始',
    items: [
      { to: '/quickstart', label: '新手引导', hint: '快速完成首次配置', icon: Compass },
      { to: '/dashboard', label: '总览', hint: '核心指标、利润与待办', icon: LayoutDashboard },
    ],
  },
  {
    label: '商品',
    items: [
      { to: '/items', label: '在售商品', hint: '商品列表、上下架、绑定发货规则', icon: ShoppingBag },
      { to: '/cards', label: '商品卡片', hint: '可复用商品模板，一键上架', icon: PackageCheck },
      { to: '/publish', label: '发品与比价', hint: '比价、合规扫描、AI 文案、发布', icon: Sparkles },
    ],
  },
  {
    label: '订单与客服',
    items: [
      { to: '/orders', label: '订单', hint: '全渠道订单、发货与维权证据包', icon: ClipboardList },
      { to: '/chat', label: '客服会话', hint: '买家聊天记录与快捷回复', icon: MessageCircle },
      { to: '/rules', label: '自动回复', hint: '关键词自动回复规则', icon: Bot },
    ],
  },
  {
    label: '全渠道与履约',
    items: [
      { to: '/hub', label: '全渠道中枢', hint: 'SellAuth / Digiseller / 兑换码 / 看门狗', icon: Globe },
      { to: '/delivery/suppliers', label: '货源', hint: '供应商 API 与余额监控', icon: Waypoints },
      { to: '/delivery/rules', label: '发货规则', hint: '买家下单后自动履约策略', icon: Truck },
      { to: '/delivery/stock', label: '卡密库存', hint: '本地卡密导入与消耗追踪', icon: Database },
    ],
  },
  {
    label: '账号与设置',
    items: [
      { to: '/accounts', label: '闲鱼账号', hint: '扫码连接、同步状态、历史导入', icon: Store },
      { to: '/settings', label: '系统与 AI', hint: '自动化、AI、通知、接入密钥', icon: Settings },
    ],
  },
]

const ALL_NAV_ITEMS = APP_NAV_GROUPS.flatMap((g) => g.items)

const THEME_STORAGE_KEY = 'xyhub_theme'
const SIDEBAR_STORAGE_KEY = 'xyhub_sidebar_collapsed'

export function useTheme() {
  const [dark, setDark] = React.useState<boolean>(() => {
    try {
      const saved = localStorage.getItem(THEME_STORAGE_KEY)
      if (saved === 'dark') return true
      if (saved === 'light') return false
      return window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false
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
  children,
}: AppShellProps) {
  const location = useLocation()
  const { dark, toggle: toggleTheme } = useTheme()
  const [mobileOpen, setMobileOpen] = React.useState(false)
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

  const activeNav = React.useMemo(() => {
    return (
      ALL_NAV_ITEMS.find(
        (item) => location.pathname === item.to || location.pathname.startsWith(`${item.to}/`)
      ) ?? null
    )
  }, [location.pathname])

  React.useEffect(() => {
    document.title = activeNav?.label
      ? `${activeNav.label} · xyhub`
      : 'xyhub · 多渠道数字商品履约中枢'
  }, [activeNav?.label])

  const renderNav = (isCollapsed: boolean, onItemClick?: () => void) => (
    <nav className="flex flex-col gap-4 px-2 py-3">
      {APP_NAV_GROUPS.map((group) => (
        <div key={group.label} className="space-y-1">
          {!isCollapsed && (
            <div className="px-2.5 pb-1 text-[11px] font-semibold tracking-wider text-muted-foreground uppercase">
              {group.label}
            </div>
          )}
          <div className="space-y-0.5">
            {group.items.map((item) => {
              const Icon = item.icon
              const badgeCount = badges?.[item.to]
              const link = (
                <NavLink
                  key={item.to}
                  to={item.to}
                  onClick={onItemClick}
                  className={({ isActive }) =>
                    cn(
                      'group flex items-center gap-2.5 rounded-lg px-2.5 py-2 text-sm font-medium transition-colors',
                      isCollapsed && 'justify-center px-2',
                      isActive
                        ? 'bg-sidebar-accent text-sidebar-accent-foreground shadow-2xs'
                        : 'text-sidebar-foreground/80 hover:bg-sidebar-accent/60 hover:text-sidebar-foreground'
                    )
                  }
                >
                  <Icon className="size-4 shrink-0" />
                  {!isCollapsed && (
                    <>
                      <span className="flex-1 truncate">{item.label}</span>
                      {badgeCount !== undefined && badgeCount > 0 && (
                        <Badge variant="destructive" className="h-5 min-w-5 px-1.5 text-[11px]">
                          {badgeCount > 99 ? '99+' : badgeCount}
                        </Badge>
                      )}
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
  )

  return (
    <TooltipProvider delayDuration={150}>
      <div className="flex h-screen w-full overflow-hidden bg-background text-foreground">
        {/* Desktop Sidebar */}
        <aside
          className={cn(
            'hidden md:flex flex-col border-r border-sidebar-border bg-sidebar text-sidebar-foreground transition-[width] duration-200 shrink-0',
            collapsed ? 'w-16' : 'w-60'
          )}
        >
          <div
            className={cn(
              'flex h-14 items-center border-b border-sidebar-border px-3',
              collapsed ? 'justify-center' : 'justify-between'
            )}
          >
            <div className="flex items-center gap-2.5 min-w-0">
              <div className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-primary text-primary-foreground shadow-xs">
                <Zap className="size-4" />
              </div>
              {!collapsed && (
                <div className="min-w-0">
                  <div className="truncate text-sm font-semibold tracking-tight">xyhub</div>
                  <div className="truncate text-[11px] text-muted-foreground">多渠道数字商品中枢</div>
                </div>
              )}
            </div>
          </div>

          <ScrollArea className="flex-1">{renderNav(collapsed)}</ScrollArea>

          <div className="border-t border-sidebar-border p-2">
            <Button
              type="button"
              variant="ghost"
              size={collapsed ? 'icon-sm' : 'sm'}
              onClick={toggleCollapsed}
              className={cn('w-full text-muted-foreground', !collapsed && 'justify-start')}
              title={collapsed ? '展开侧边栏' : '收起侧边栏'}
            >
              {collapsed ? (
                <PanelLeftOpen className="size-4" />
              ) : (
                <>
                  <PanelLeftClose className="size-4" />
                  <span>收起侧边栏</span>
                </>
              )}
            </Button>
          </div>
        </aside>

        {/* Mobile Drawer Sidebar */}
        <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
          <SheetContent side="left" className="w-64 p-0">
            <SheetHeader className="h-14 justify-center border-b px-4 py-0">
              <SheetTitle className="flex items-center gap-2.5 text-sm">
                <span className="flex size-7 items-center justify-center rounded-lg bg-primary text-primary-foreground">
                  <Zap className="size-4" />
                </span>
                <span>xyhub 经营台</span>
              </SheetTitle>
            </SheetHeader>
            <ScrollArea className="h-[calc(100vh-3.5rem)]">
              {renderNav(false, () => setMobileOpen(false))}
            </ScrollArea>
          </SheetContent>
        </Sheet>

        {/* Main Workspace */}
        <div className="flex flex-1 flex-col min-w-0 overflow-hidden">
          {/* Top Bar */}
          <header className="flex h-14 shrink-0 items-center justify-between gap-3 border-b bg-card/80 px-4 backdrop-blur-sm">
            <div className="flex items-center gap-2.5 min-w-0">
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="md:hidden"
                aria-label="打开导航菜单"
                onClick={() => setMobileOpen(true)}
              >
                <Menu className="size-4" />
              </Button>
              <div className="min-w-0">
                <div className="truncate text-sm font-semibold">
                  {activeNav?.label || 'xyhub 控制台'}
                </div>
                {activeNav?.hint && (
                  <div className="hidden sm:block truncate text-xs text-muted-foreground">
                    {activeNav.hint}
                  </div>
                )}
              </div>
            </div>

            <div className="flex items-center gap-2 shrink-0">
              {/* Global Automation Toggle */}
              {onToggleAutomation && (
                <div className="flex items-center gap-2 rounded-lg border bg-background px-2.5 py-1">
                  <span
                    className={cn(
                      'size-2 rounded-full',
                      automationEnabled ? 'bg-emerald-500 animate-pulse' : 'bg-muted-foreground/40'
                    )}
                  />
                  <span className="hidden sm:inline text-xs font-medium">全局自动化</span>
                  <Switch
                    checked={automationEnabled}
                    disabled={automationBusy}
                    onCheckedChange={(checked) => void onToggleAutomation(checked)}
                    aria-label="切换全局自动化总开关"
                  />
                </div>
              )}

              {/* Quick Sync */}
              {onQuickSync && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={syncing}
                      onClick={() => void onQuickSync()}
                    >
                      <RefreshCw className={cn('size-3.5', syncing && 'animate-spin')} />
                      <span className="hidden sm:inline">立即同步</span>
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent>触发全部在线账号即时同步</TooltipContent>
                </Tooltip>
              )}

              <Separator orientation="vertical" className="h-5 hidden sm:block" />

              {/* Theme Toggle */}
              <Tooltip>
                <TooltipTrigger asChild>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    onClick={toggleTheme}
                    aria-label={dark ? '切换到浅色模式' : '切换到深色模式'}
                  >
                    {dark ? <Sun className="size-4" /> : <Moon className="size-4" />}
                  </Button>
                </TooltipTrigger>
                <TooltipContent>{dark ? '切换到浅色模式' : '切换到深色模式'}</TooltipContent>
              </Tooltip>

              {/* User & Logout */}
              {onLogout && (
                <Tooltip>
                  <TooltipTrigger asChild>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => void onLogout()}
                      className="text-muted-foreground hover:text-foreground"
                    >
                      <span className="hidden md:inline text-xs font-medium">{username}</span>
                      <LogOut className="size-4" />
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent>退出登录 ({username})</TooltipContent>
                </Tooltip>
              )}
            </div>
          </header>

          {/* Content Area */}
          <main className="flex-1 overflow-y-auto">
            <div className="mx-auto w-full max-w-[1440px] p-4 sm:p-6">
              {children ?? <Outlet />}
            </div>
          </main>
        </div>
      </div>
    </TooltipProvider>
  )
}
