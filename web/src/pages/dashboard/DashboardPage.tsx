import { lazy, Suspense, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowRight,
  Check,
  ClipboardList,
  DollarSign,
  Loader2,
  QrCode,
  RefreshCw,
  ShieldAlert,
  ShoppingBag,
  Store,
  TrendingUp,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatCurrency,
  formatDateTime,
  formatPercent,
  formatPrice,
  getChannelMeta,
} from '@/lib/utils'
import { getOrderStatusToneMeta } from '@/lib/status-tokens'
import { useActionLock } from '@/hooks/useActionLock'
import { useOnboarding } from '@/hooks/useOnboarding'
import { useRealtimeConnected } from '@/hooks/useRealtimeEvents'
import type { OrderRecord } from '@/types/index'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatCard } from '@/components/common/StatCard'
import { StatusBadge } from '@/components/common/StatusBadge'
import {
  getConciseErrorTag,
  getFulfillmentStatusMeta,
  getOrderPriorityMeta,
  type OpenChatTarget,
} from '@/pages/orders/orderHelpers'

const QrLoginDialog = lazy(() =>
  import('@/pages/accounts/QrLoginDialog').then((m) => ({ default: m.QrLoginDialog }))
)
const OrderDrawer = lazy(() =>
  import('@/pages/orders/OrderDrawer').then((m) => ({ default: m.OrderDrawer }))
)
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Skeleton } from '@/components/ui/skeleton'

const AUDIT_ACTION_LABELS: Record<string, string> = {
  auto_fulfill: '自动发货',
  order_fulfill: '手动发货',
  order_ship: '标记发货',
  item_polish: '商品擦亮',
  polish_batch: '批量擦亮',
  auto_reply: '自动回复',
  auto_rate: '自动回评',
  confirm_nudge: '提醒收货',
  keepalive: '会话续期',
  watchdog_protect: '缺货保护',
  watchdog_restore: '恢复原价',
  settings_update: '更新设置',
}

function humanizeAuditAction(action: string): string {
  if (!action) return '系统记录'
  return AUDIT_ACTION_LABELS[action] || action
}

interface AttentionItem {
  id: string
  tone: 'destructive' | 'warning'
  title: string
  detail?: string
  previewOrders?: OrderRecord[]
  actionLabel: string
  onAction: () => void
  actionLoading?: boolean
  secondaryLabel?: string
  onSecondary?: () => void
}

export function DashboardPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const onboarding = useOnboarding()
  const { isLocked, runLocked } = useActionLock()
  const sseConnected = useRealtimeConnected()

  const [periodDays, setPeriodDays] = useState<number>(30)
  const [bottomTab, setBottomTab] = useState<'channels' | 'audits'>('channels')
  const [qrOpen, setQrOpen] = useState(false)
  const [drawerOrderSnapshot, setDrawerOrderSnapshot] = useState<OrderRecord | null>(null)

  const runningWatchdog = isLocked('dashboard:watchdog')
  const syncingCost = isLocked('dashboard:sync-cost')
  const refreshingAll = isLocked('dashboard:refresh')

  const dashboardQuery = useQuery({
    queryKey: ['dashboard'],
    queryFn: () => apiClient.dashboard(),
  })

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })

  const profitQuery = useQuery({
    queryKey: ['analytics-profit', periodDays],
    queryFn: () => apiClient.getProfitAnalytics({ days: periodDays }),
  })

  const watchdogQuery = useQuery({
    queryKey: ['watchdog-status'],
    queryFn: () => apiClient.getWatchdogStatus(),
  })

  const refundOrdersQuery = useQuery({
    queryKey: ['orders-refunding-preview'],
    queryFn: () => apiClient.listOrders({ status: 'refund', limit: 20 }),
  })

  const recentOrdersQuery = useQuery({
    queryKey: ['orders', 'dashboard-recent'],
    queryFn: () => apiClient.listOrders({ sort: 'abnormal_first', limit: 8 }),
    refetchInterval: sseConnected ? 120_000 : 30_000,
  })

  const itemsQuery = useQuery({
    queryKey: ['items'],
    queryFn: () => apiClient.listItems(),
  })

  const deletedItemsQuery = useQuery({
    queryKey: ['items', 'deleted'],
    queryFn: () => apiClient.listItems({ status: 'deleted' }),
  })

  const enableAutomationMutation = useMutation({
    mutationFn: () => apiClient.patchSettings({ automation_enabled: true }),
    onSuccess: (updated) => {
      queryClient.setQueryData(['settings'], updated)
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success('已开启自动发货总开关')
    },
    onError: (err) => {
      toast.error(errorMessage(err, '开启自动发货失败'))
    },
  })

  const dashboard = dashboardQuery.data
  const accounts = accountsQuery.data ?? []
  const profit = profitQuery.data
  const watchdog = watchdogQuery.data
  const recentOrders = recentOrdersQuery.data ?? []
  const nowMs = recentOrdersQuery.dataUpdatedAt || Date.now()

  const unboundOnlineCount = useMemo(
    () =>
      (itemsQuery.data ?? []).filter((i) => i.status === 'online' && !i.product_id).length,
    [itemsQuery.data]
  )

  const recentRemovedItems = useMemo(() => {
    const cutoffMs = Date.now() - 7 * 24 * 3600 * 1000
    return (deletedItemsQuery.data ?? []).filter((i) => {
      const tsRaw = i.removed_at || i.synced_at
      if (!tsRaw) return false
      const ts = Date.parse(tsRaw)
      return !Number.isNaN(ts) && ts >= cutoffMs
    })
  }, [deletedItemsQuery.data])

  const refundingOrders = useMemo(
    () =>
      (refundOrdersQuery.data ?? []).filter((o) => {
        const s = (o.status || '').trim().toLowerCase()
        if (s === 'refunded' || s === '已退款') return false
        return /refund|dispute|after_sale|aftersale|退款|退货|售后/i.test(s)
      }),
    [refundOrdersQuery.data]
  )

  const urgentAttentionOrders = useMemo(
    () =>
      recentOrders.filter((o) => {
        const prio = getOrderPriorityMeta(o, nowMs)
        return prio.tier <= 4 && prio.tier !== 2
      }),
    [recentOrders, nowMs]
  )

  const knownOrdersByNo = useMemo(() => {
    const map = new Map<string, OrderRecord>()
    for (const o of refundOrdersQuery.data ?? []) {
      if (o.order_no) map.set(o.order_no, o)
    }
    for (const o of recentOrders) {
      if (o.order_no) map.set(o.order_no, o)
    }
    return map
  }, [refundOrdersQuery.data, recentOrders])

  const drawerOrder = useMemo(() => {
    if (!drawerOrderSnapshot) return null
    return (
      recentOrders.find((o) => o.id === drawerOrderSnapshot.id) ??
      (refundOrdersQuery.data ?? []).find((o) => o.id === drawerOrderSnapshot.id) ??
      drawerOrderSnapshot
    )
  }, [drawerOrderSnapshot, recentOrders, refundOrdersQuery.data])

  const handleOpenChatFromDrawer = (target: OpenChatTarget) => {
    const params = new URLSearchParams()
    params.set('accountId', String(target.accountId))
    if (target.conversationId) params.set('conversationId', target.conversationId)
    if (target.buyerId) params.set('buyerId', target.buyerId)
    if (target.orderNo) params.set('orderNo', target.orderNo)
    if (target.itemId) params.set('itemId', target.itemId)
    navigate(`/chat?${params.toString()}`)
  }

  const handleInspectOrderByNo = (orderNo: string) => {
    const trimmed = (orderNo || '').trim()
    if (!trimmed) return
    const cached = knownOrdersByNo.get(trimmed)
    if (cached) {
      setDrawerOrderSnapshot(cached)
      return
    }
    void runLocked(`dashboard:open-order:${trimmed}`, async () => {
      try {
        const list = await apiClient.listOrders({ q: trimmed, limit: 5 })
        const exact = list.find((o) => o.order_no === trimmed) ?? list[0]
        if (exact) {
          setDrawerOrderSnapshot(exact)
        } else {
          navigate(`/orders?q=${encodeURIComponent(trimmed)}`)
        }
      } catch {
        navigate(`/orders?q=${encodeURIComponent(trimmed)}`)
      }
    })
  }

  const summary = profit?.summary
  const refundRate = useMemo(() => {
    if (!summary || !summary.gross_revenue_cny) return 0
    return (summary.total_refund_cny / summary.gross_revenue_cny) * 100
  }, [summary])

  const enablingAutomation =
    isLocked('dashboard:enable-automation') || enableAutomationMutation.isPending

  const handleEnableAutomation = () => {
    void runLocked('dashboard:enable-automation', async () => {
      try {
        await enableAutomationMutation.mutateAsync()
      } catch {
        // handled by enableAutomationMutation.onError
      }
    })
  }

  const handleRefreshAll = async () => {
    await runLocked('dashboard:refresh', async () => {
      await Promise.all([
        dashboardQuery.refetch(),
        accountsQuery.refetch(),
        profitQuery.refetch(),
        watchdogQuery.refetch(),
        refundOrdersQuery.refetch(),
        recentOrdersQuery.refetch(),
        itemsQuery.refetch(),
        deletedItemsQuery.refetch(),
        queryClient.invalidateQueries({ queryKey: ['products'] }),
        queryClient.invalidateQueries({ queryKey: ['settings'] }),
      ])
      toast.success('概览数据已刷新')
    })
  }

  const handleKeepaliveAccount = async (accountId: number) => {
    await runLocked(`dashboard:keepalive:${accountId}`, async () => {
      try {
        const res = await apiClient.keepaliveAccount(accountId)
        await Promise.all([accountsQuery.refetch(), dashboardQuery.refetch()])
        if (res.keepalive?.success) {
          toast.success(res.keepalive.message || '账号会话已续期')
        } else {
          toast.warning(res.keepalive?.message || '账号需重新扫码登录')
        }
      } catch (err) {
        toast.error(errorMessage(err, '账号续期检测失败'))
      }
    })
  }

  const handleSyncCost = async () => {
    await runLocked('dashboard:sync-cost', async () => {
      try {
        const res = await apiClient.syncOrdersCost()
        await Promise.all([
          profitQuery.refetch(),
          recentOrdersQuery.refetch(),
          queryClient.invalidateQueries({ queryKey: ['orders'] }),
          queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
        ])
        toast.success(
          res.message ||
            `已对账 ${res.orders_reconciled} 笔订单成本，更新 ${res.products_updated} 个商品进价`
        )
      } catch (err) {
        toast.error(errorMessage(err, '同步进货成本失败'))
      }
    })
  }

  const handleRunWatchdog = async () => {
    await runLocked('dashboard:watchdog', async () => {
      try {
        await apiClient.runWatchdog({ dry_run: false })
        await watchdogQuery.refetch()
        toast.success('上游库存与成本巡检已完成')
      } catch (err) {
        toast.error(errorMessage(err, '执行上游巡检失败'))
      }
    })
  }

  const handleDismissOnboardingStrip = () => {
    onboarding.dismissOnboarding()
    toast.success('已收起开店向导，可在账号与设置中重新打开')
  }

  const handleOnboardingStepClick = (
    stepId: 'account' | 'delivery' | 'notify' | 'automation',
    to: string
  ) => {
    if (stepId === 'account' && onboarding.accountsCount === 0) {
      setQrOpen(true)
      return
    }
    if (stepId === 'automation' && !onboarding.step4Done) {
      handleEnableAutomation()
      return
    }
    navigate(to)
  }

  const attentionItems = useMemo<AttentionItem[]>(() => {
    if (!dashboard) return []
    const list: AttentionItem[] = []

    if (dashboard.accounts === 0) {
      list.push({
        id: 'no-account',
        tone: 'warning',
        title: '尚未绑定闲鱼账号',
        detail: '扫码登录后方可同步商品与自动履约',
        actionLabel: '扫码绑定',
        onAction: () => setQrOpen(true),
        secondaryLabel: '开店向导',
        onSecondary: () => navigate('/quickstart'),
      })
    } else if (dashboard.online_accounts < dashboard.accounts) {
      const offline = dashboard.accounts - dashboard.online_accounts
      list.push({
        id: 'offline-account',
        tone: 'destructive',
        title: `${offline} 个闲鱼账号登录失效`,
        detail: '掉线期间无法接收私信与自动发货',
        actionLabel: '扫码恢复',
        onAction: () => setQrOpen(true),
        secondaryLabel: '账号管理',
        onSecondary: () => navigate('/accounts'),
      })
    }

    if (!dashboard.automation_enabled) {
      list.push({
        id: 'automation-paused',
        tone: 'warning',
        title: '自动发货总开关已暂停',
        detail: '开启后新订单将恢复自动履约',
        actionLabel: '立即开启',
        actionLoading: enablingAutomation,
        onAction: handleEnableAutomation,
      })
    }

    if (refundingOrders.length > 0) {
      list.push({
        id: 'refunding-orders',
        tone: 'destructive',
        title: `${refundingOrders.length} 笔订单处于退款售后中`,
        detail: '点击单号可查看日志并导出举证包',
        previewOrders: refundingOrders.slice(0, 3),
        actionLabel: '处理售后',
        onAction: () => navigate('/orders?status=refund'),
      })
    }

    if ((dashboard.orders_pending ?? 0) > 0 || urgentAttentionOrders.length > 0) {
      const pendingCount = Math.max(
        dashboard.orders_pending ?? 0,
        urgentAttentionOrders.length
      )
      const hasFailed = urgentAttentionOrders.some(
        (o) => (o.fulfillment_status || '').trim().toLowerCase() === 'failed'
      )
      list.push({
        id: 'pending-orders',
        tone: hasFailed ? 'destructive' : 'warning',
        title: `${pendingCount} 笔${hasFailed ? '发货受阻或' : ''}待处理订单`,
        previewOrders: urgentAttentionOrders.slice(0, 3),
        actionLabel: '去处理',
        onAction: () => navigate('/orders?status=pending_ship'),
      })
    }

    if (recentRemovedItems.length > 0) {
      const hasSuspected = recentRemovedItems.some((i) => i.removed_suspected_violation)
      list.push({
        id: 'removed-items',
        tone: hasSuspected ? 'destructive' : 'warning',
        title: `近 7 天有 ${recentRemovedItems.length} 件商品${hasSuspected ? '疑似违规/' : ''}被平台移除`,
        detail: '点击查看原因；如需申诉请到闲鱼 App 违规记录处理',
        actionLabel: '查看移除记录',
        onAction: () => navigate('/items?status=deleted'),
      })
    }

    if (unboundOnlineCount > 0) {
      list.push({
        id: 'unbound-items',
        tone: 'warning',
        title: `${unboundOnlineCount} 件在售商品未绑定发货规则`,
        detail: '绑定规则后付款订单方可自动发货',
        actionLabel: '绑定规则',
        onAction: () => navigate('/items?unbound=1'),
      })
    }

    const lowStock = dashboard.low_stock_products ?? []
    if (lowStock.length > 0) {
      list.push({
        id: 'low-stock',
        tone: 'warning',
        title: `${lowStock.length} 个卡密规则库存偏低`,
        detail: lowStock
          .slice(0, 3)
          .map((p) => `${p.name} (剩 ${p.stock_available ?? p.available ?? 0})`)
          .join(' · '),
        actionLabel: '补充卡密',
        onAction: () => navigate('/delivery/stock'),
      })
    }

    const watchdogAlerts = (watchdog?.oos_count ?? 0) + (watchdog?.inversion_count ?? 0)
    if (watchdogAlerts > 0) {
      list.push({
        id: 'watchdog-alert',
        tone: 'warning',
        title: `缺货保护触发：上游缺货 ${watchdog?.oos_count ?? 0} 款 / 成本异常 ${watchdog?.inversion_count ?? 0} 款`,
        actionLabel: '查看巡检',
        onAction: () => navigate('/delivery/watchdog'),
      })
    }

    return list
  }, [
    dashboard,
    refundingOrders,
    urgentAttentionOrders,
    recentRemovedItems,
    unboundOnlineCount,
    watchdog,
    enablingAutomation,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    navigate,
  ])

  const isLoading = dashboardQuery.isLoading
  const accountsTotal = dashboard?.accounts ?? accounts.length
  const accountsOnline = dashboard?.online_accounts ?? 0
  const offlineCount = Math.max(0, accountsTotal - accountsOnline)
  const pendingOrdersCount = Math.max(
    dashboard?.orders_pending ?? 0,
    urgentAttentionOrders.length
  )
  const lowStockProducts = dashboard?.low_stock_products ?? []
  const watchdogAlertCount = (watchdog?.oos_count ?? 0) + (watchdog?.inversion_count ?? 0)
  const showOnboardingStrip = !onboarding.isCompleted && !onboarding.isLoading

  return (
    <div className="space-y-4">
      {/* Compact Single-Line Cockpit Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h1 className="text-lg font-semibold tracking-tight text-foreground">概览</h1>

        <div className="flex flex-wrap items-center gap-2">
          <div
            role="group"
            aria-label="利润与经营统计周期"
            className="inline-flex h-8 items-center rounded-md border border-border bg-muted/45 p-0.5 text-xs"
          >
            {([7, 30, 90] as const).map((days) => {
              const active = periodDays === days
              return (
                <button
                  key={days}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setPeriodDays(days)}
                  className={cn(
                    'h-7 rounded-[5px] px-2.5 font-medium tabular-nums transition-colors cursor-pointer',
                    active
                      ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  {days}天
                </button>
              )
            })}
          </div>

          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            disabled={refreshingAll || dashboardQuery.isFetching || profitQuery.isFetching}
            onClick={() => void handleRefreshAll()}
          >
            <RefreshCw
              className={cn(
                'size-3.5',
                (refreshingAll || dashboardQuery.isFetching || profitQuery.isFetching) &&
                  'animate-spin'
              )}
            />
            刷新
          </Button>
        </div>
      </div>

      {/* Conditional First-Time Onboarding Strip (auto-retires once completed or dismissed) */}
      {showOnboardingStrip && (
        <section
          aria-label="开店配置进度"
          className="rounded-lg border border-border bg-card p-3.5 space-y-3"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <h2 className="text-xs font-semibold text-foreground">开店配置进度</h2>
              <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground tabular-nums">
                {onboarding.completedCount} / 4
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-7 px-2 text-xs"
                onClick={() => navigate('/quickstart')}
              >
                打开向导
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                aria-label="收起开店配置引导"
                onClick={handleDismissOnboardingStrip}
              >
                收起
                <X className="size-3.5" />
              </Button>
            </div>
          </div>

          <Progress value={onboarding.progressPct} className="h-1.5" />

          <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-4">
            {onboarding.steps.map((step, idx) => {
              const isStep4Pending = step.id === 'automation' && !step.done
              const isBusy = isStep4Pending && enablingAutomation
              return (
                <button
                  key={step.id}
                  type="button"
                  disabled={isBusy}
                  onClick={() => handleOnboardingStepClick(step.id, step.to)}
                  className={cn(
                    'flex items-center justify-between gap-2 rounded-md border px-3 py-2 text-left text-xs transition-colors hover:bg-accent/50 cursor-pointer',
                    step.done ? 'border-border/70 bg-muted/25 text-muted-foreground' : 'border-border bg-background'
                  )}
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <span
                      className={cn(
                        'flex size-5 shrink-0 items-center justify-center rounded-full text-[11px] font-semibold tabular-nums',
                        step.done
                          ? 'bg-emerald-600 text-white dark:bg-emerald-500 dark:text-slate-950'
                          : 'bg-primary text-primary-foreground'
                      )}
                    >
                      {step.done ? <Check className="size-3 stroke-[2.5]" /> : idx + 1}
                    </span>
                    <span className="truncate font-medium text-foreground">
                      {step.shortLabel.replace(/^[^\u4e00-\u9fa5A-Za-z0-9]+/, '')}
                    </span>
                  </div>
                  {isBusy ? (
                    <Loader2 className="size-3.5 shrink-0 animate-spin text-muted-foreground" />
                  ) : (
                    <ArrowRight className="size-3.5 shrink-0 text-muted-foreground" />
                  )}
                </button>
              )
            })}
          </div>
        </section>
      )}

      {/* Warm Daylight Actionable Alert Cards — renders ONLY when attentionItems.length > 0 */}
      {!isLoading && attentionItems.length > 0 && (
        <section aria-label="待处理异常提醒" className="space-y-2">
          {attentionItems.map((item) => {
            const isDestructive = item.tone === 'destructive'
            return (
              <div
                key={item.id}
                className={cn(
                  'flex flex-wrap items-center justify-between gap-2.5 rounded-lg border px-3.5 py-2.5 text-xs shadow-2xs',
                  isDestructive
                    ? 'border-rose-200/90 bg-rose-50/75 text-rose-950 dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-100'
                    : 'border-amber-200/90 bg-amber-50/80 text-amber-950 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-100'
                )}
              >
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2.5 gap-y-1">
                  <AlertTriangle
                    className={cn(
                      'size-3.5 shrink-0',
                      isDestructive
                        ? 'text-rose-600 dark:text-rose-300'
                        : 'text-amber-700 dark:text-amber-300'
                    )}
                  />
                  <span
                    className={cn(
                      'font-medium',
                      isDestructive
                        ? 'text-rose-950 dark:text-rose-100'
                        : 'text-amber-950 dark:text-amber-100'
                    )}
                  >
                    {item.title}
                  </span>
                  {item.detail && (
                    <span
                      className={cn(
                        'truncate',
                        isDestructive
                          ? 'text-rose-800/90 dark:text-rose-200/90'
                          : 'text-amber-800/90 dark:text-amber-200/90'
                      )}
                    >
                      {item.detail}
                    </span>
                  )}
                  {item.previewOrders && item.previewOrders.length > 0 && (
                    <div className="inline-flex flex-wrap items-center gap-1">
                      {item.previewOrders.map((ord) => (
                        <button
                          key={ord.id}
                          type="button"
                          onClick={() => setDrawerOrderSnapshot(ord)}
                          className={cn(
                            'inline-flex h-6 items-center gap-1 rounded border bg-white/90 px-2 font-mono text-[11px] text-foreground transition-colors hover:bg-white cursor-pointer tabular-nums dark:bg-slate-900/60 dark:hover:bg-slate-900/85',
                            isDestructive
                              ? 'border-rose-200/90 dark:border-rose-500/30'
                              : 'border-amber-200/90 dark:border-amber-500/30'
                          )}
                        >
                          <span className="max-w-[104px] truncate font-sans">
                            {ord.item_title}
                          </span>
                          <span className="text-muted-foreground">
                            #{ord.order_no.slice(-6)}
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>

                <div className="flex shrink-0 items-center gap-1.5">
                  {item.secondaryLabel && item.onSecondary && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className={cn(
                        'h-7 px-2 text-xs',
                        isDestructive
                          ? 'text-rose-900 hover:bg-rose-100/70 hover:text-rose-950 dark:text-rose-200 dark:hover:bg-rose-500/20'
                          : 'text-amber-900 hover:bg-amber-100/70 hover:text-amber-950 dark:text-amber-200 dark:hover:bg-amber-500/20'
                      )}
                      onClick={item.onSecondary}
                    >
                      {item.secondaryLabel}
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className={cn(
                      'h-7 px-2.5 text-xs font-medium shadow-2xs',
                      isDestructive
                        ? 'border-rose-300/90 bg-white text-rose-800 hover:bg-rose-100/60 hover:text-rose-950 dark:border-rose-400/35 dark:bg-rose-950/40 dark:text-rose-100 dark:hover:bg-rose-500/20'
                        : 'border-amber-300/90 bg-white text-amber-950 hover:bg-amber-100/60 hover:text-amber-950 dark:border-amber-400/35 dark:bg-amber-950/40 dark:text-amber-100 dark:hover:bg-amber-500/20'
                    )}
                    disabled={item.actionLoading}
                    onClick={item.onAction}
                  >
                    {item.actionLoading && <Loader2 className="size-3 animate-spin" />}
                    {item.actionLabel}
                  </Button>
                </div>
              </div>
            )
          })}
        </section>
      )}

      {/* 4-Column Harmonious KPI Row */}
      <section aria-label="核心经营指标">
        <div className="grid gap-3.5 sm:grid-cols-2 lg:grid-cols-4">
          {isLoading ? (
            Array.from({ length: 4 }).map((_, i) => (
              <Skeleton key={i} className="h-24 rounded-lg" />
            ))
          ) : (
            <>
              <StatCard
                label="净收入"
                value={
                  profitQuery.isLoading
                    ? '—'
                    : formatCurrency(summary?.net_profit_cny ?? 0)
                }
                hint={
                  summary
                    ? `营收 ${formatCurrency(summary.gross_revenue_cny)} · 成本 ${formatCurrency(summary.total_cost_cny)} · 利润率 ${formatPercent(summary.margin_pct)}`
                    : `近 ${periodDays} 天扣除成本与手续费净收入`
                }
                icon={TrendingUp}
                tone="success"
                onClick={() => navigate('/orders')}
              />

              <StatCard
                label="待处理订单"
                value={pendingOrdersCount}
                hint={
                  refundingOrders.length > 0
                    ? `退款售后 ${refundingOrders.length} 笔 · 累计 ${dashboard?.orders_total ?? 0} 单`
                    : `近 ${periodDays} 天成交 ${summary?.orders_count ?? 0} 单 · 退款率 ${formatPercent(refundRate)}`
                }
                icon={ClipboardList}
                tone={pendingOrdersCount > 0 ? 'warning' : 'primary'}
                onClick={() =>
                  navigate(
                    pendingOrdersCount > 0 ? '/orders?status=pending_ship' : '/orders'
                  )
                }
              />

              <StatCard
                label="在售商品"
                value={dashboard?.items_online ?? 0}
                hint={
                  unboundOnlineCount > 0
                    ? `${unboundOnlineCount} 件未绑规则 · 已下架 ${dashboard?.items_offline ?? 0}`
                    : `已下架 ${dashboard?.items_offline ?? 0} · 模板 ${dashboard?.drafts ?? 0}`
                }
                icon={ShoppingBag}
                tone="primary"
                onClick={() =>
                  navigate(unboundOnlineCount > 0 ? '/items?unbound=1' : '/items')
                }
              />

              <StatCard
                label="在线账号"
                value={
                  accountsTotal === 0 ? '0' : `${accountsOnline} / ${accountsTotal}`
                }
                hint={
                  accountsTotal === 0
                    ? '点击扫码绑定闲鱼账号'
                    : accountsOnline === accountsTotal
                      ? '连接正常 · 自动保活中'
                      : `${accountsTotal - accountsOnline} 个账号需重新登录`
                }
                icon={Store}
                tone={offlineCount > 0 ? 'destructive' : 'success'}
                onClick={() => navigate('/accounts')}
              />
            </>
          )}
        </div>
      </section>

      {/* 2-Column Live Operational Grid Above the Fold */}
      <div className="grid items-start gap-5 lg:grid-cols-12">
        {/* LEFT 8 COLS: Live Recent Orders + Compact Channel/Activity Ledger */}
        <div className="min-w-0 space-y-4 lg:col-span-8">
          <section
            aria-label="近期订单"
            className="overflow-hidden rounded-lg border border-border bg-card"
          >
            <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-3">
              <div className="flex items-center gap-2">
                <h2 className="text-sm font-semibold text-foreground">近期订单</h2>
                {urgentAttentionOrders.length > 0 && (
                  <StatusBadge
                    tone="warning"
                    dot
                    label={`待处理 ${urgentAttentionOrders.length}`}
                    className="tabular-nums"
                  />
                )}
              </div>
              <button
                type="button"
                onClick={() => navigate('/orders')}
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground cursor-pointer"
              >
                全部订单
                <ArrowRight className="size-3.5" />
              </button>
            </div>

            {recentOrdersQuery.isLoading ? (
              <div className="space-y-2 p-4">
                {Array.from({ length: 5 }).map((_, idx) => (
                  <Skeleton key={idx} className="h-11 w-full rounded-md" />
                ))}
              </div>
            ) : recentOrders.length === 0 ? (
              <div className="px-4 py-10 text-center text-xs text-muted-foreground">
                暂无订单记录，成交或同步历史订单后将在此实时显示。
              </div>
            ) : (
              <>
                {/* Mobile Recent Orders List */}
                <div className="divide-y divide-border sm:hidden">
                  {recentOrders.map((o) => {
                    const orderTone = getOrderStatusToneMeta(o)
                    const fulfillMeta = getFulfillmentStatusMeta(o)
                    const prio = getOrderPriorityMeta(o, nowMs)
                    const showFulfillBadge = prio.tier <= 1 || prio.tier === 4
                    const badgeMeta = showFulfillBadge ? fulfillMeta : orderTone
                    const conciseErr =
                      prio.tier <= 1
                        ? getConciseErrorTag(o.error_category, o.fulfillment_error)
                        : null
                    const chKey = (o.channel || 'xianyu').toLowerCase()
                    const chMeta = getChannelMeta(o.channel)

                    return (
                      <button
                        key={o.id}
                        type="button"
                        onClick={() => setDrawerOrderSnapshot(o)}
                        className={cn(
                          'flex w-full flex-col gap-1.5 px-4 py-3 text-left transition-colors hover:bg-muted/40 cursor-pointer',
                          (prio.tier === 0 || prio.tier === 2) &&
                            'border-l-2 border-l-rose-500',
                          (prio.tier === 1 || (prio.tier === 3 && prio.isOverduePaid)) &&
                            'border-l-2 border-l-amber-500'
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-1.5">
                            <StatusBadge
                              tone={badgeMeta.tone}
                              dot={badgeMeta.dot}
                              label={
                                'shortLabel' in badgeMeta
                                  ? badgeMeta.shortLabel
                                  : badgeMeta.label
                              }
                            />
                            {conciseErr && (
                              <span className="truncate text-[11px] font-medium text-rose-700 dark:text-rose-300">
                                {conciseErr}
                              </span>
                            )}
                            {chKey !== 'xianyu' && (
                              <span className="rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                {chMeta.label}
                              </span>
                            )}
                          </div>
                          <span className="shrink-0 text-xs font-semibold text-foreground tabular-nums">
                            {formatPrice(o.amount_cny ?? o.amount)}
                          </span>
                        </div>
                        <div className="line-clamp-1 text-xs font-medium text-foreground">
                          {o.item_title}
                        </div>
                        <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                          <span className="truncate">
                            {o.buyer_nick || o.buyer_id} · #{o.order_no.slice(-6)}
                          </span>
                          <RelativeTimeTicker
                            value={o.paid_at || o.order_created_at || undefined}
                            className="shrink-0 tabular-nums"
                          />
                        </div>
                      </button>
                    )
                  })}
                </div>

                {/* Desktop Compact Recent Orders Table */}
                <div className="hidden sm:block">
                  <Table>
                    <TableHeader>
                      <TableRow className="hover:bg-transparent">
                        <TableHead className="h-9 w-[112px] px-4 text-xs">状态</TableHead>
                        <TableHead className="h-9 px-3 text-xs">商品与买家</TableHead>
                        <TableHead className="h-9 w-[96px] px-3 text-right text-xs">
                          金额
                        </TableHead>
                        <TableHead className="h-9 w-[112px] px-4 text-right text-xs">
                          时间
                        </TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {recentOrders.map((o) => {
                        const orderTone = getOrderStatusToneMeta(o)
                        const fulfillMeta = getFulfillmentStatusMeta(o)
                        const prio = getOrderPriorityMeta(o, nowMs)
                        const showFulfillBadge = prio.tier <= 1 || prio.tier === 4
                        const badgeMeta = showFulfillBadge ? fulfillMeta : orderTone
                        const conciseErr =
                          prio.tier <= 1
                            ? getConciseErrorTag(o.error_category, o.fulfillment_error)
                            : null
                        const chKey = (o.channel || 'xianyu').toLowerCase()
                        const chMeta = getChannelMeta(o.channel)
                        const timeVal = o.paid_at || o.order_created_at

                        return (
                          <TableRow
                            key={o.id}
                            onClick={() => setDrawerOrderSnapshot(o)}
                            className={cn(
                              'cursor-pointer',
                              (prio.tier === 0 || prio.tier === 2) &&
                                'border-l-2 border-l-rose-500 bg-rose-500/[0.015]',
                              (prio.tier === 1 || (prio.tier === 3 && prio.isOverduePaid)) &&
                                'border-l-2 border-l-amber-500 bg-amber-500/[0.015]'
                            )}
                          >
                            <TableCell className="px-4 py-2.5 align-middle">
                              <StatusBadge
                                tone={badgeMeta.tone}
                                dot={badgeMeta.dot}
                                pulse={badgeMeta.pulse}
                                label={
                                  'shortLabel' in badgeMeta
                                    ? badgeMeta.shortLabel
                                    : badgeMeta.label
                                }
                              />
                            </TableCell>
                            <TableCell className="max-w-[320px] whitespace-normal px-3 py-2.5 align-middle">
                              <div className="flex items-center gap-1.5 min-w-0">
                                <span
                                  className="line-clamp-1 text-xs font-medium text-foreground"
                                  title={o.item_title}
                                >
                                  {o.item_title}
                                </span>
                                {chKey !== 'xianyu' && (
                                  <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                                    {chMeta.label}
                                  </span>
                                )}
                                {o.quantity > 1 && (
                                  <span className="shrink-0 font-mono text-[11px] font-medium text-muted-foreground tabular-nums">
                                    ×{o.quantity}
                                  </span>
                                )}
                              </div>
                              <div className="mt-0.5 flex flex-wrap items-center gap-x-1.5 text-[11px] text-muted-foreground">
                                <span className="max-w-[120px] truncate">
                                  {o.buyer_nick || o.buyer_id}
                                </span>
                                <span>·</span>
                                <span className="font-mono tabular-nums">
                                  #{o.order_no.slice(-6)}
                                </span>
                                {o.sku_spec && (
                                  <>
                                    <span>·</span>
                                    <span className="max-w-[110px] truncate">
                                      {o.sku_spec}
                                    </span>
                                  </>
                                )}
                                {conciseErr && (
                                  <>
                                    <span>·</span>
                                    <span className="font-medium text-rose-700 dark:text-rose-300">
                                      {conciseErr}
                                    </span>
                                  </>
                                )}
                              </div>
                            </TableCell>
                            <TableCell className="px-3 py-2.5 text-right align-middle whitespace-nowrap">
                              <span className="text-xs font-semibold text-foreground tabular-nums">
                                {formatPrice(o.amount_cny ?? o.amount)}
                              </span>
                            </TableCell>
                            <TableCell className="px-4 py-2.5 text-right align-middle whitespace-nowrap text-xs text-muted-foreground tabular-nums">
                              {timeVal ? (
                                <RelativeTimeTicker value={timeVal} />
                              ) : (
                                formatDateTime(o.order_created_at)
                              )}
                            </TableCell>
                          </TableRow>
                        )
                      })}
                    </TableBody>
                  </Table>
                </div>
              </>
            )}
          </section>

          {/* Compact Channel Profit & Automation Ledger */}
          <section
            aria-label="渠道收支与自动化记录"
            className="overflow-hidden rounded-lg border border-border bg-card"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-4">
              <div role="tablist" aria-label="收支与日志切换" className="flex items-center gap-4">
                <button
                  type="button"
                  role="tab"
                  aria-selected={bottomTab === 'channels'}
                  onClick={() => setBottomTab('channels')}
                  className={cn(
                    '-mb-px border-b-2 py-2.5 text-xs font-medium transition-colors cursor-pointer',
                    bottomTab === 'channels'
                      ? 'border-primary font-semibold text-primary dark:border-blue-400 dark:text-blue-300'
                      : 'border-transparent text-muted-foreground hover:text-foreground'
                  )}
                >
                  渠道收支 ({periodDays}天)
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={bottomTab === 'audits'}
                  onClick={() => setBottomTab('audits')}
                  className={cn(
                    '-mb-px border-b-2 py-2.5 text-xs font-medium transition-colors cursor-pointer',
                    bottomTab === 'audits'
                      ? 'border-primary font-semibold text-primary dark:border-blue-400 dark:text-blue-300'
                      : 'border-transparent text-muted-foreground hover:text-foreground'
                  )}
                >
                  自动化记录
                </button>
              </div>

              {bottomTab === 'channels' && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                  disabled={syncingCost}
                  onClick={() => void handleSyncCost()}
                >
                  <DollarSign className={cn('size-3.5', syncingCost && 'animate-pulse')} />
                  {syncingCost ? '对账中…' : '对账成本'}
                </Button>
              )}
            </div>

            {bottomTab === 'channels' ? (
              profitQuery.isLoading ? (
                <div className="p-4">
                  <Skeleton className="h-20 w-full rounded-md" />
                </div>
              ) : !profit || profit.by_channel.length === 0 ? (
                <div className="px-4 py-7 text-center text-xs text-muted-foreground">
                  近 {periodDays} 天暂无渠道成交记录
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <Table>
                    <TableHeader>
                      <TableRow className="hover:bg-transparent">
                        <TableHead className="h-8 px-4 text-xs">渠道</TableHead>
                        <TableHead className="h-8 px-3 text-right text-xs">订单</TableHead>
                        <TableHead className="h-8 px-3 text-right text-xs">成交额</TableHead>
                        <TableHead className="h-8 px-3 text-right text-xs">成本与费率</TableHead>
                        <TableHead className="h-8 px-3 text-right text-xs">净收入</TableHead>
                        <TableHead className="h-8 px-4 text-right text-xs">利润率</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {profit.by_channel.map((row) => {
                        const chMeta = getChannelMeta(row.channel, row.channel_name)
                        const costAndFee = row.cost_cny + row.fee_cny + (row.risk_reserve_cny ?? 0)
                        return (
                          <TableRow key={row.channel}>
                            <TableCell className="px-4 py-2 text-xs font-medium">
                              {chMeta.label}
                            </TableCell>
                            <TableCell className="px-3 py-2 text-right text-xs tabular-nums">
                              {row.orders_count}
                            </TableCell>
                            <TableCell className="px-3 py-2 text-right text-xs tabular-nums">
                              {formatCurrency(row.gross_revenue_cny)}
                            </TableCell>
                            <TableCell className="px-3 py-2 text-right text-xs text-muted-foreground tabular-nums">
                              {formatCurrency(costAndFee)}
                            </TableCell>
                            <TableCell
                              className={cn(
                                'px-3 py-2 text-right text-xs font-semibold tabular-nums',
                                row.net_profit_cny >= 0
                                  ? 'text-emerald-700 dark:text-emerald-400'
                                  : 'text-rose-700 dark:text-rose-400'
                              )}
                            >
                              {formatCurrency(row.net_profit_cny)}
                            </TableCell>
                            <TableCell className="px-4 py-2 text-right text-xs text-muted-foreground tabular-nums">
                              {formatPercent(row.margin_pct)}
                            </TableCell>
                          </TableRow>
                        )
                      })}
                    </TableBody>
                  </Table>
                </div>
              )
            ) : !dashboard?.recent_audits || dashboard.recent_audits.length === 0 ? (
              <div className="px-4 py-7 text-center text-xs text-muted-foreground">
                暂无自动化运行记录
              </div>
            ) : (
              <div className="divide-y divide-border">
                {dashboard.recent_audits.slice(0, 6).map((entry, idx) => {
                  const detailStr =
                    typeof entry.detail === 'string'
                      ? entry.detail
                      : entry.detail
                        ? JSON.stringify(entry.detail)
                        : ''
                  const isOrderTarget =
                    Boolean(entry.target) &&
                    (/^\d{12,}$/.test(entry.target!.trim()) ||
                      knownOrdersByNo.has(entry.target!.trim()))
                  return (
                    <div
                      key={entry.id ?? idx}
                      className="flex items-center justify-between gap-3 px-4 py-2.5 text-xs"
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-foreground">
                          {humanizeAuditAction(entry.action)}
                        </span>
                        {entry.target &&
                          (isOrderTarget ? (
                            <button
                              type="button"
                              onClick={() => handleInspectOrderByNo(entry.target!)}
                              className="truncate font-mono text-foreground underline-offset-2 hover:underline cursor-pointer"
                            >
                              {entry.target}
                            </button>
                          ) : (
                            <span className="truncate font-medium text-foreground">
                              {entry.target}
                            </span>
                          ))}
                        {detailStr && (
                          <span className="truncate text-muted-foreground">{detailStr}</span>
                        )}
                      </div>
                      <RelativeTimeTicker
                        value={entry.created_at}
                        className="shrink-0 text-[11px] text-muted-foreground tabular-nums"
                      />
                    </div>
                  )
                })}
              </div>
            )}
          </section>
        </div>

        {/* RIGHT 4 COLS: Shop Status (Accounts & Suppliers) + SKU Ranking / Low-Stock */}
        <div className="min-w-0 space-y-4 lg:col-span-4">
          {/* Card 1: Accounts & Supplier Balance */}
          <section
            aria-label="账号与货源状态"
            className="overflow-hidden rounded-lg border border-border bg-card"
          >
            <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-3">
              <h2 className="text-sm font-semibold text-foreground">账号与货源状态</h2>
              <button
                type="button"
                onClick={() => navigate('/accounts')}
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground cursor-pointer"
              >
                账号设置
                <ArrowRight className="size-3.5" />
              </button>
            </div>

            {/* Xianyu Accounts List */}
            {accountsQuery.isLoading ? (
              <div className="space-y-2 p-4">
                <Skeleton className="h-10 w-full rounded-md" />
              </div>
            ) : accounts.length === 0 ? (
              <div className="flex items-center justify-between gap-3 px-4 py-3.5 text-xs">
                <span className="text-muted-foreground">尚未绑定闲鱼账号</span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 px-2.5 text-xs"
                  onClick={() => setQrOpen(true)}
                >
                  <QrCode className="size-3.5" />
                  扫码绑定
                </Button>
              </div>
            ) : (
              <div className="divide-y divide-border/70">
                {accounts.map((acc) => {
                  const cookieValid = acc.cookie_status === 'valid' && acc.enabled
                  const wsOnline = cookieValid && acc.ws_connected
                  const keepingAlive = isLocked(`dashboard:keepalive:${acc.id}`)
                  const dotClass = wsOnline
                    ? 'bg-emerald-500'
                    : cookieValid
                      ? 'bg-amber-500'
                      : 'bg-rose-500'
                  const statusLabel = !acc.enabled
                    ? '已停用'
                    : acc.cookie_status !== 'valid'
                      ? '登录过期'
                      : acc.ws_connected
                        ? '在线'
                        : '重连中'

                  return (
                    <div
                      key={acc.id}
                      className="flex items-center justify-between gap-2.5 px-4 py-2.5 text-xs"
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <span
                          aria-hidden="true"
                          className={cn('size-2 shrink-0 rounded-full', dotClass)}
                        />
                        <div className="min-w-0">
                          <div className="truncate font-medium text-foreground">
                            {acc.nickname || acc.account_id}
                          </div>
                          <div className="text-[11px] text-muted-foreground">
                            {statusLabel}
                          </div>
                        </div>
                      </div>

                      {!cookieValid ? (
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-7 shrink-0 px-2 text-xs"
                          onClick={() => setQrOpen(true)}
                        >
                          <QrCode className="size-3" />
                          扫码
                        </Button>
                      ) : (
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="h-7 shrink-0 px-2 text-xs text-muted-foreground hover:text-foreground"
                          disabled={keepingAlive}
                          onClick={() => void handleKeepaliveAccount(acc.id)}
                        >
                          {keepingAlive && <Loader2 className="size-3 animate-spin" />}
                          续期
                        </Button>
                      )}
                    </div>
                  )
                })}
              </div>
            )}

            {/* Supplier Balance Sub-Section */}
            <div className="border-t border-border bg-muted/20">
              <div className="flex items-center justify-between gap-2 px-4 py-2 text-[11px] text-muted-foreground">
                <span className="font-medium">上游货源余额</span>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={runningWatchdog}
                    onClick={() => void handleRunWatchdog()}
                    className="inline-flex items-center gap-1 hover:text-foreground cursor-pointer disabled:opacity-50"
                  >
                    <ShieldAlert
                      className={cn('size-3', runningWatchdog && 'animate-pulse')}
                    />
                    {runningWatchdog ? '巡检中…' : '巡检'}
                  </button>
                  <span>·</span>
                  <button
                    type="button"
                    onClick={() => navigate('/delivery/suppliers')}
                    className="hover:text-foreground cursor-pointer"
                  >
                    管理
                  </button>
                </div>
              </div>

              {!dashboard?.suppliers || dashboard.suppliers.length === 0 ? (
                <div className="px-4 pb-3 text-xs text-muted-foreground">
                  未接入外部代发货源
                </div>
              ) : (
                <div className="divide-y divide-border/60 border-t border-border/60 bg-card">
                  {dashboard.suppliers.map((sup) => {
                    const supDot =
                      sup.last_status === 'ok'
                        ? 'bg-emerald-500'
                        : sup.last_status === 'error'
                          ? 'bg-rose-500'
                          : 'bg-muted-foreground/50'
                    return (
                      <div
                        key={sup.id}
                        className="flex items-center justify-between gap-2 px-4 py-2.5 text-xs"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            aria-hidden="true"
                            className={cn('size-2 shrink-0 rounded-full', supDot)}
                          />
                          <span className="truncate font-medium text-foreground">
                            {sup.name}
                          </span>
                        </div>
                        <span className="shrink-0 font-mono font-semibold text-foreground tabular-nums">
                          {sup.balance
                            ? formatCurrency(sup.balance.amount, sup.balance.currency)
                            : '—'}
                        </span>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          </section>

          {/* Card 2: Top SKU Profit Ranking & Low-Stock Warnings */}
          <section
            aria-label="单品净利排行与库存预警"
            className="overflow-hidden rounded-lg border border-border bg-card"
          >
            <div className="flex items-center justify-between gap-2 border-b border-border px-4 py-3">
              <h2 className="text-sm font-semibold text-foreground">单品排行与库存预警</h2>
              <button
                type="button"
                onClick={() => navigate('/delivery/stock')}
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground cursor-pointer"
              >
                卡密库存
                <ArrowRight className="size-3.5" />
              </button>
            </div>

            {/* Low-Stock & Watchdog Alerts */}
            {(lowStockProducts.length > 0 || watchdogAlertCount > 0) && (
              <div className="divide-y divide-border/60 border-b border-border bg-amber-500/[0.03]">
                {watchdogAlertCount > 0 && (
                  <div className="flex items-center justify-between gap-2 px-4 py-2 text-xs">
                    <div className="flex min-w-0 items-center gap-2">
                      <span className="size-1.5 shrink-0 rounded-full bg-amber-500" />
                      <span className="truncate font-medium text-foreground">
                        上游缺货 {watchdog?.oos_count ?? 0} · 成本倒挂 {watchdog?.inversion_count ?? 0}
                      </span>
                    </div>
                    <button
                      type="button"
                      onClick={() => navigate('/delivery/watchdog')}
                      className="shrink-0 text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
                    >
                      详情
                    </button>
                  </div>
                )}

                {lowStockProducts.slice(0, 4).map((prod) => {
                  const avail = prod.stock_available ?? prod.available ?? 0
                  return (
                    <div
                      key={prod.id}
                      className="flex items-center justify-between gap-2 px-4 py-2 text-xs"
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <span
                          className={cn(
                            'size-1.5 shrink-0 rounded-full',
                            avail === 0 ? 'bg-rose-500' : 'bg-amber-500'
                          )}
                        />
                        <span className="truncate text-foreground">{prod.name}</span>
                      </div>
                      <div className="flex shrink-0 items-center gap-2">
                        <span
                          className={cn(
                            'font-mono text-[11px] tabular-nums',
                            avail === 0
                              ? 'font-semibold text-rose-700 dark:text-rose-400'
                              : 'text-amber-800 dark:text-amber-300'
                          )}
                        >
                          余 {avail}
                        </span>
                        <button
                          type="button"
                          onClick={() =>
                            navigate(`/delivery/stock?productId=${prod.id}`)
                          }
                          className="text-xs font-medium text-foreground underline-offset-2 hover:underline cursor-pointer"
                        >
                          补货
                        </button>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}

            {/* Top Performing SKUs */}
            {profitQuery.isLoading ? (
              <div className="space-y-2 p-4">
                {Array.from({ length: 4 }).map((_, idx) => (
                  <Skeleton key={idx} className="h-9 w-full rounded-md" />
                ))}
              </div>
            ) : !profit || profit.by_sku.length === 0 ? (
              <div className="px-4 py-8 text-center text-xs text-muted-foreground">
                近 {periodDays} 天暂无单品净利排行
              </div>
            ) : (
              <div className="divide-y divide-border/70">
                {profit.by_sku.slice(0, 6).map((sku, idx) => (
                  <div
                    key={`${sku.product_id ?? 'none'}-${sku.sku_code}-${idx}`}
                    className="flex items-center justify-between gap-2.5 px-4 py-2.5 text-xs"
                  >
                    <div className="flex min-w-0 items-start gap-2.5">
                      <span className="mt-0.5 w-4 shrink-0 font-mono text-[11px] text-muted-foreground tabular-nums">
                        {idx + 1}
                      </span>
                      <div className="min-w-0">
                        <div
                          className="truncate font-medium text-foreground"
                          title={sku.product_name}
                        >
                          {sku.product_name}
                        </div>
                        <div className="text-[11px] text-muted-foreground tabular-nums">
                          {sku.orders_count} 单 · 利润率 {formatPercent(sku.margin_pct)}
                        </div>
                      </div>
                    </div>

                    <div className="shrink-0 text-right tabular-nums">
                      <div
                        className={cn(
                          'font-semibold',
                          sku.net_profit_cny >= 0
                            ? 'text-foreground'
                            : 'text-rose-700 dark:text-rose-400'
                        )}
                      >
                        {formatCurrency(sku.net_profit_cny)}
                      </div>
                      {sku.cost_cny <= 0 && sku.orders_count > 0 && (
                        <button
                          type="button"
                          onClick={() =>
                            navigate(`/orders?q=${encodeURIComponent(sku.product_name)}`)
                          }
                          className="text-[10px] text-muted-foreground underline decoration-dotted underline-offset-2 hover:text-foreground cursor-pointer"
                        >
                          补录成本
                        </button>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </section>
        </div>
      </div>

      {/* In-Place Order Drawer for zero-navigation inspection from Dashboard */}
      {drawerOrder && (
        <Suspense fallback={null}>
          <OrderDrawer
            order={drawerOrder}
            open={Boolean(drawerOrder)}
            onOpenChange={(open) => !open && setDrawerOrderSnapshot(null)}
            onOpenChat={handleOpenChatFromDrawer}
          />
        </Suspense>
      )}

      {/* Embedded QR Login Dialog for 1-click recovery from Dashboard */}
      {qrOpen && (
        <Suspense fallback={null}>
          <QrLoginDialog
            open={qrOpen}
            onOpenChange={setQrOpen}
            onSuccess={(msg) => {
              toast.success(msg || '闲鱼账号扫码登录成功')
              void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
              void queryClient.invalidateQueries({ queryKey: ['accounts'] })
            }}
          />
        </Suspense>
      )}
    </div>
  )
}
