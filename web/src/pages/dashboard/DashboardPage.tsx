import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  ClipboardList,
  DollarSign,
  Package,
  RefreshCw,
  ShieldAlert,
  ShoppingBag,
  Store,
  TrendingUp,
  Wallet,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatCurrency,
  formatPercent,
  formatRelativeTime,
  getChannelMeta,
} from '@/lib/utils'
import { PageHeader } from '@/components/common/PageHeader'
import { StatCard } from '@/components/common/StatCard'
import { EmptyState } from '@/components/common/EmptyState'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Skeleton } from '@/components/ui/skeleton'

export function DashboardPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [periodDays, setPeriodDays] = useState<number>(30)
  const [runningWatchdog, setRunningWatchdog] = useState(false)
  const [syncingCost, setSyncingCost] = useState(false)

  const dashboardQuery = useQuery({
    queryKey: ['dashboard'],
    queryFn: () => apiClient.dashboard(),
    refetchInterval: 30_000,
  })

  const profitQuery = useQuery({
    queryKey: ['analytics-profit', periodDays],
    queryFn: () => apiClient.getProfitAnalytics({ days: periodDays }),
    retry: 1,
  })

  const watchdogQuery = useQuery({
    queryKey: ['watchdog-status'],
    queryFn: () => apiClient.getWatchdogStatus(),
    retry: 1,
  })

  const refundOrdersQuery = useQuery({
    queryKey: ['orders-refunding-preview'],
    queryFn: () => apiClient.listOrders({ status: 'refund', limit: 20 }),
    retry: 1,
  })

  const dashboard = dashboardQuery.data
  const profit = profitQuery.data
  const watchdog = watchdogQuery.data
  const refundingOrders = useMemo(
    () =>
      (refundOrdersQuery.data ?? []).filter((o) =>
        /refund|dispute|after_sale/i.test(o.status || '')
      ),
    [refundOrdersQuery.data]
  )

  const summary = profit?.summary
  const refundRate = useMemo(() => {
    if (!summary || !summary.gross_revenue_cny) return 0
    return (summary.total_refund_cny / summary.gross_revenue_cny) * 100
  }, [summary])

  const handleRefreshAll = async () => {
    await Promise.all([
      dashboardQuery.refetch(),
      profitQuery.refetch(),
      watchdogQuery.refetch(),
      refundOrdersQuery.refetch(),
    ])
    toast.success('经营台数据已刷新')
  }

  const handleSyncCost = async () => {
    setSyncingCost(true)
    try {
      const res = await apiClient.syncOrdersCost()
      await Promise.all([
        profitQuery.refetch(),
        queryClient.invalidateQueries({ queryKey: ['orders'] }),
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }),
      ])
      toast.success(
        res.message ||
          `已对账 ${res.orders_reconciled} 笔订单成本，更新 ${res.products_updated} 个商品上游价`
      )
    } catch (err) {
      toast.error(errorMessage(err, '同步上游成本失败'))
    } finally {
      setSyncingCost(false)
    }
  }

  const handleRunWatchdog = async () => {
    setRunningWatchdog(true)
    try {
      await apiClient.runWatchdog({ dry_run: false })
      await watchdogQuery.refetch()
      toast.success('上游库存与成本巡检已完成')
    } catch (err) {
      toast.error(errorMessage(err, '执行上游巡检失败'))
    } finally {
      setRunningWatchdog(false)
    }
  }

  const todoItems = useMemo(() => {
    const list: Array<{
      id: string
      tone: 'destructive' | 'warning' | 'info'
      title: string
      detail: string
      actionLabel: string
      to: string
    }> = []

    if (refundingOrders.length > 0) {
      list.push({
        id: 'refunding',
        tone: 'destructive',
        title: `${refundingOrders.length} 笔退款/纠纷订单待处理`,
        detail: '建议立即在订单页导出小法庭维权证据包并核查履约记录',
        actionLabel: '处理退款',
        to: '/orders?status=refund',
      })
    }

    if ((dashboard?.orders_pending ?? 0) > 0) {
      list.push({
        id: 'pending-ship',
        tone: 'warning',
        title: `${dashboard?.orders_pending} 笔待发货订单`,
        detail: '买家已付款等待自动履约或手动发货确认',
        actionLabel: '去发货',
        to: '/orders?status=pending_ship',
      })
    }

    const lowStock = dashboard?.low_stock_products ?? []
    if (lowStock.length > 0) {
      list.push({
        id: 'low-stock',
        tone: 'warning',
        title: `${lowStock.length} 个商品卡密库存不足`,
        detail: lowStock
          .slice(0, 3)
          .map((p) => `${p.name}(余${p.stock_available ?? p.available ?? 0})`)
          .join('、'),
        actionLabel: '补充卡密',
        to: '/delivery/stock',
      })
    }

    const watchdogAlerts = (watchdog?.oos_count ?? 0) + (watchdog?.inversion_count ?? 0)
    if (watchdogAlerts > 0) {
      list.push({
        id: 'watchdog',
        tone: 'destructive',
        title: `上游看门狗告警：${watchdog?.oos_count ?? 0} 缺货 / ${watchdog?.inversion_count ?? 0} 倒挂`,
        detail: '上游供货缺货或成本倒挂，已触发下架保护或待确认',
        actionLabel: '查看看门狗',
        to: '/hub',
      })
    }

    if ((dashboard?.accounts ?? 0) > 0 && (dashboard?.online_accounts ?? 0) < (dashboard?.accounts ?? 0)) {
      const offline = (dashboard?.accounts ?? 0) - (dashboard?.online_accounts ?? 0)
      list.push({
        id: 'offline-acc',
        tone: 'info',
        title: `${offline} 个闲鱼账号当前离线`,
        detail: '请检查 Cookie 状态或重新扫码恢复在线心跳',
        actionLabel: '检查账号',
        to: '/accounts',
      })
    }

    return list
  }, [dashboard, refundingOrders.length, watchdog])

  const isLoading = dashboardQuery.isLoading

  return (
    <div className="space-y-6">
      <PageHeader
        title="总览"
        description="全渠道真实净利核算、待办告警、货源余额与近期审计日志"
        badge={
          dashboard && (
            <Badge variant={dashboard.automation_enabled ? 'success' : 'secondary'}>
              {dashboard.automation_enabled ? '自动化运行中' : '自动化已暂停'}
            </Badge>
          )
        }
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={runningWatchdog}
              onClick={() => void handleRunWatchdog()}
            >
              <ShieldAlert className={cn('size-4', runningWatchdog && 'animate-pulse')} />
              {runningWatchdog ? '巡检中…' : '立即巡检上游'}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={dashboardQuery.isFetching || profitQuery.isFetching}
              onClick={() => void handleRefreshAll()}
            >
              <RefreshCw
                className={cn(
                  'size-4',
                  (dashboardQuery.isFetching || profitQuery.isFetching) && 'animate-spin'
                )}
              />
              刷新
            </Button>
          </>
        }
      />

      {/* Top KPI StatCards */}
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        {isLoading ? (
          Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-[104px] rounded-xl" />
          ))
        ) : (
          <>
            <StatCard
              label="在线账号"
              value={`${dashboard?.online_accounts ?? 0} / ${dashboard?.accounts ?? 0}`}
              hint={
                (dashboard?.accounts ?? 0) === 0
                  ? '尚未连接闲鱼账号'
                  : (dashboard?.online_accounts ?? 0) === (dashboard?.accounts ?? 0)
                    ? '全部账号心跳正常'
                    : '存在离线账号待检查'
              }
              icon={Store}
              tone={
                (dashboard?.online_accounts ?? 0) > 0 ? 'success' : 'warning'
              }
              onClick={() => navigate('/accounts')}
            />
            <StatCard
              label="在售商品"
              value={dashboard?.items_online ?? 0}
              hint={`下架 ${dashboard?.items_offline ?? 0} · 卡片模板 ${dashboard?.drafts ?? 0}`}
              icon={ShoppingBag}
              tone="primary"
              onClick={() => navigate('/items')}
            />
            <StatCard
              label="待处理订单"
              value={dashboard?.orders_pending ?? 0}
              hint={`累计 ${dashboard?.orders_total ?? 0} 单 · 退款中 ${refundingOrders.length} 单`}
              icon={ClipboardList}
              tone={
                refundingOrders.length > 0
                  ? 'destructive'
                  : (dashboard?.orders_pending ?? 0) > 0
                    ? 'warning'
                    : 'success'
              }
              onClick={() => navigate('/orders')}
            />
            <StatCard
              label={`近 ${periodDays} 日真实净利`}
              value={
                profitQuery.isLoading
                  ? '—'
                  : formatCurrency(summary?.net_profit_cny ?? 0)
              }
              hint={
                summary
                  ? `净利率 ${formatPercent(summary.margin_pct)} · 退款率 ${formatPercent(refundRate)}`
                  : '暂无订单核算数据'
              }
              icon={TrendingUp}
              tone={
                (summary?.net_profit_cny ?? 0) >= 0 ? 'success' : 'destructive'
              }
            />
          </>
        )}
      </div>

      {/* Actionable Todo + Supplier Balance Strip */}
      <div className="grid gap-6 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="pb-3">
            <div className="flex items-center justify-between gap-2">
              <div>
                <CardTitle className="text-base">待办与告警</CardTitle>
                <CardDescription>优先处理退款纠纷、待发货订单与库存异常</CardDescription>
              </div>
              <Badge variant={todoItems.length > 0 ? 'destructive' : 'success'}>
                {todoItems.length > 0 ? `${todoItems.length} 项待处理` : '全部清零'}
              </Badge>
            </div>
          </CardHeader>
          <CardContent className="space-y-2.5">
            {todoItems.length === 0 ? (
              <div className="flex items-center gap-3 rounded-lg border border-dashed bg-muted/30 px-4 py-6 text-sm text-muted-foreground">
                <CheckCircle2 className="size-5 shrink-0 text-emerald-500" />
                <div>
                  <div className="font-medium text-foreground">当前暂无紧急待办</div>
                  <div className="text-xs">账号在线、订单与库存状态良好，可以前往发品或扩展新渠道。</div>
                </div>
              </div>
            ) : (
              todoItems.map((item) => (
                <div
                  key={item.id}
                  className="flex flex-col gap-2 rounded-lg border bg-card p-3 sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="flex items-start gap-2.5 min-w-0">
                    <AlertTriangle
                      className={cn(
                        'mt-0.5 size-4 shrink-0',
                        item.tone === 'destructive'
                          ? 'text-destructive'
                          : item.tone === 'warning'
                            ? 'text-amber-500'
                            : 'text-sky-500'
                      )}
                    />
                    <div className="min-w-0">
                      <div className="text-sm font-medium">{item.title}</div>
                      <div className="text-xs text-muted-foreground truncate">{item.detail}</div>
                    </div>
                  </div>
                  <Button
                    variant="outline"
                    size="sm"
                    className="shrink-0"
                    onClick={() => navigate(item.to)}
                  >
                    {item.actionLabel}
                    <ArrowRight className="size-3.5" />
                  </Button>
                </div>
              ))
            )}
          </CardContent>
        </Card>

        {/* Supplier Balance Strip */}
        <Card>
          <CardHeader className="pb-3">
            <div className="flex items-center justify-between gap-2">
              <div>
                <CardTitle className="text-base">货源余额</CardTitle>
                <CardDescription>上游供应商可用额度监控</CardDescription>
              </div>
              <Button variant="ghost" size="sm" onClick={() => navigate('/delivery/suppliers')}>
                管理
                <ArrowRight className="size-3.5" />
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-2.5">
            {!dashboard?.suppliers || dashboard.suppliers.length === 0 ? (
              <EmptyState
                icon={Wallet}
                title="暂无已接入货源"
                description="添加上游供应商后可在此实时监控余额与健康状态"
                action={
                  <Button size="sm" variant="outline" onClick={() => navigate('/delivery/suppliers')}>
                    配置货源
                  </Button>
                }
                className="py-6"
              />
            ) : (
              dashboard.suppliers.map((sup) => (
                <div
                  key={sup.id}
                  className="flex items-center justify-between gap-3 rounded-lg border px-3 py-2.5"
                >
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="truncate text-sm font-medium">{sup.name}</span>
                      <Badge
                        variant={
                          sup.last_status === 'ok'
                            ? 'success'
                            : sup.last_status === 'error'
                              ? 'destructive'
                              : 'secondary'
                        }
                      >
                        {sup.last_status === 'ok' ? '正常' : sup.last_status === 'error' ? '异常' : '未知'}
                      </Badge>
                    </div>
                    <div className="text-xs text-muted-foreground truncate">
                      {sup.last_error || sup.adapter || '供应商'}
                    </div>
                  </div>
                  <div className="text-right shrink-0">
                    <div className="text-sm font-semibold tabular-nums">
                      {sup.balance
                        ? formatCurrency(sup.balance.amount, sup.balance.currency)
                        : '—'}
                    </div>
                    {sup.balance?.checked_at && (
                      <div className="text-[11px] text-muted-foreground">
                        {formatRelativeTime(sup.balance.checked_at)}
                      </div>
                    )}
                  </div>
                </div>
              ))
            )}
          </CardContent>
        </Card>
      </div>

      {/* Per-Channel True Net Profit Card & Table */}
      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <DollarSign className="size-4 text-primary" />
                全渠道真实净利核算
              </CardTitle>
              <CardDescription>
                扣除上游成本、渠道手续费、风控备付金与退款损失后的真实净利润
              </CardDescription>
            </div>
            <Tabs
              value={String(periodDays)}
              onValueChange={(v) => setPeriodDays(Number(v))}
            >
              <TabsList>
                <TabsTrigger value="7">近 7 天</TabsTrigger>
                <TabsTrigger value="30">近 30 天</TabsTrigger>
                <TabsTrigger value="90">近 90 天</TabsTrigger>
              </TabsList>
            </Tabs>
          </div>
        </CardHeader>
        <CardContent className="space-y-5">
          {profitQuery.isLoading ? (
            <Skeleton className="h-44 w-full rounded-lg" />
          ) : !profit ? (
            <EmptyState
              icon={TrendingUp}
              title="暂无利润核算数据"
              description="订单产生并完成履约后，系统将自动按渠道与 SKU 计算真实净利"
            />
          ) : (
            <>
              {/* Summary Strip */}
              <div className="grid gap-3 rounded-lg border bg-muted/30 p-3 sm:grid-cols-2 lg:grid-cols-5">
                <div>
                  <div className="text-xs text-muted-foreground">总成交额</div>
                  <div className="text-lg font-semibold tabular-nums">
                    {formatCurrency(profit.summary.gross_revenue_cny)}
                  </div>
                  <div className="text-[11px] text-muted-foreground">
                    {profit.summary.orders_count} 单（履约 {profit.summary.fulfilled_count}）
                  </div>
                </div>
                <div>
                  <div className="text-xs text-muted-foreground">上游采购成本</div>
                  <div className="text-lg font-semibold tabular-nums">
                    {formatCurrency(profit.summary.total_cost_cny)}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-muted-foreground">渠道手续费</div>
                  <div className="text-lg font-semibold tabular-nums">
                    {formatCurrency(profit.summary.total_fee_cny)}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-muted-foreground">退款损失</div>
                  <div className="text-lg font-semibold tabular-nums text-destructive">
                    {formatCurrency(profit.summary.total_refund_cny)}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-muted-foreground">真实净利润</div>
                  <div
                    className={cn(
                      'text-lg font-semibold tabular-nums',
                      profit.summary.net_profit_cny >= 0
                        ? 'text-emerald-600 dark:text-emerald-400'
                        : 'text-destructive'
                    )}
                  >
                    {formatCurrency(profit.summary.net_profit_cny)}
                  </div>
                  <div className="text-[11px] text-muted-foreground">
                    净利率 {formatPercent(profit.summary.margin_pct)}
                  </div>
                </div>
              </div>

              {/* Channel Breakdown Table */}
              <div>
                <h3 className="mb-2 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                  按销售渠道明细
                </h3>
                {profit.by_channel.length === 0 ? (
                  <div className="rounded-lg border border-dashed py-6 text-center text-xs text-muted-foreground">
                    统计周期内暂无渠道成交记录
                  </div>
                ) : (
                  <div className="rounded-lg border">
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>渠道</TableHead>
                          <TableHead className="text-right">订单数</TableHead>
                          <TableHead className="text-right">成交额</TableHead>
                          <TableHead className="text-right">上游成本</TableHead>
                          <TableHead className="text-right">渠道费</TableHead>
                          <TableHead className="text-right">风控备付(2%)</TableHead>
                          <TableHead className="text-right">退款损失</TableHead>
                          <TableHead className="text-right">真实净利</TableHead>
                          <TableHead className="text-right">净利率</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {profit.by_channel.map((row) => {
                          const riskReserve = row.gross_revenue_cny * 0.02
                          const chMeta = getChannelMeta(row.channel, row.channel_name)
                          return (
                            <TableRow key={row.channel}>
                              <TableCell>
                                <Badge variant={chMeta.variant}>{chMeta.label}</Badge>
                              </TableCell>
                              <TableCell className="text-right tabular-nums">
                                {row.orders_count}
                              </TableCell>
                              <TableCell className="text-right tabular-nums font-medium">
                                {formatCurrency(row.gross_revenue_cny)}
                              </TableCell>
                              <TableCell className="text-right tabular-nums text-muted-foreground">
                                {formatCurrency(row.cost_cny)}
                              </TableCell>
                              <TableCell className="text-right tabular-nums text-muted-foreground">
                                {formatCurrency(row.fee_cny)}
                              </TableCell>
                              <TableCell className="text-right tabular-nums text-muted-foreground">
                                {formatCurrency(riskReserve)}
                              </TableCell>
                              <TableCell className="text-right tabular-nums text-destructive">
                                {formatCurrency(row.refund_cny)}
                              </TableCell>
                              <TableCell
                                className={cn(
                                  'text-right tabular-nums font-semibold',
                                  row.net_profit_cny >= 0
                                    ? 'text-emerald-600 dark:text-emerald-400'
                                    : 'text-destructive'
                                )}
                              >
                                {formatCurrency(row.net_profit_cny)}
                              </TableCell>
                              <TableCell className="text-right tabular-nums">
                                {formatPercent(row.margin_pct)}
                              </TableCell>
                            </TableRow>
                          )
                        })}
                      </TableBody>
                    </Table>
                  </div>
                )}
              </div>

              {/* SKU Margin Table */}
              <div>
                <div className="mb-2 flex items-center justify-between gap-2">
                  <h3 className="flex items-center gap-1.5 text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                    <Package className="size-3.5" />
                    SKU 利润率排行
                  </h3>
                  <Button
                    variant="outline"
                    size="sm"
                    className="h-7 px-2.5 text-xs"
                    disabled={syncingCost}
                    onClick={() => void handleSyncCost()}
                  >
                    <DollarSign className={cn('size-3.5', syncingCost && 'animate-pulse')} />
                    {syncingCost ? '对账中…' : '同步上游成本'}
                  </Button>
                </div>
                {profit.by_sku.length === 0 ? (
                  <div className="rounded-lg border border-dashed py-6 text-center text-xs text-muted-foreground">
                    暂无 SKU 维度利润数据
                  </div>
                ) : (
                  <div className="rounded-lg border">
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>SKU / 商品</TableHead>
                          <TableHead className="text-right">订单</TableHead>
                          <TableHead className="text-right">均价</TableHead>
                          <TableHead className="text-right">成交额</TableHead>
                          <TableHead className="text-right">成本</TableHead>
                          <TableHead className="text-right">渠道费</TableHead>
                          <TableHead className="text-right">净利</TableHead>
                          <TableHead className="text-right">毛利率</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {profit.by_sku.slice(0, 10).map((sku) => (
                          <TableRow key={`${sku.product_id ?? 'none'}-${sku.sku_code}`}>
                            <TableCell>
                              <div className="font-medium">{sku.product_name}</div>
                              <div className="text-xs text-muted-foreground font-mono">
                                {sku.sku_code || '未绑定 SKU'}
                              </div>
                            </TableCell>
                            <TableCell className="text-right tabular-nums">
                              {sku.orders_count}
                            </TableCell>
                            <TableCell className="text-right tabular-nums text-muted-foreground">
                              {formatCurrency(sku.avg_price_cny)}
                            </TableCell>
                            <TableCell className="text-right tabular-nums">
                              {formatCurrency(sku.gross_revenue_cny)}
                            </TableCell>
                            <TableCell className="text-right tabular-nums text-muted-foreground">
                              {sku.cost_cny > 0 ? (
                                formatCurrency(sku.cost_cny)
                              ) : (
                                <button
                                  type="button"
                                  onClick={() =>
                                    navigate(`/orders?q=${encodeURIComponent(sku.product_name)}`)
                                  }
                                  className="text-amber-600 underline decoration-dotted underline-offset-2 hover:text-amber-500 dark:text-amber-400"
                                  title="点击前往订单页录入该商品的上游采购成本"
                                >
                                  ¥0 (录入)
                                </button>
                              )}
                            </TableCell>
                            <TableCell className="text-right tabular-nums text-muted-foreground">
                              {formatCurrency(sku.fee_cny)}
                            </TableCell>
                            <TableCell
                              className={cn(
                                'text-right tabular-nums font-semibold',
                                sku.net_profit_cny >= 0
                                  ? 'text-emerald-600 dark:text-emerald-400'
                                  : 'text-destructive'
                              )}
                            >
                              {formatCurrency(sku.net_profit_cny)}
                            </TableCell>
                            <TableCell className="text-right tabular-nums">
                              <Badge
                                variant={
                                  sku.margin_pct >= 25
                                    ? 'success'
                                    : sku.margin_pct >= 10
                                      ? 'warning'
                                      : 'destructive'
                                }
                              >
                                {formatPercent(sku.margin_pct)}
                              </Badge>
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </div>
                )}
              </div>
            </>
          )}
        </CardContent>
      </Card>

      {/* Recent Audit Logs */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <Activity className="size-4 text-primary" />
            近期操作与审计日志
          </CardTitle>
          <CardDescription>记录最近的自动发货、上下架、改价与系统变更</CardDescription>
        </CardHeader>
        <CardContent>
          {!dashboard?.recent_audits || dashboard.recent_audits.length === 0 ? (
            <div className="rounded-lg border border-dashed py-8 text-center text-xs text-muted-foreground">
              暂无审计记录
            </div>
          ) : (
            <div className="divide-y rounded-lg border">
              {dashboard.recent_audits.slice(0, 12).map((entry, idx) => {
                const detailStr =
                  typeof entry.detail === 'string'
                    ? entry.detail
                    : entry.detail
                      ? JSON.stringify(entry.detail)
                      : ''
                return (
                  <div
                    key={entry.id ?? idx}
                    className="flex flex-col gap-1 px-3.5 py-2.5 text-sm sm:flex-row sm:items-center sm:justify-between"
                  >
                    <div className="flex items-center gap-2 min-w-0">
                      <Badge variant="outline" className="font-mono text-[11px]">
                        {entry.action}
                      </Badge>
                      {entry.target && (
                        <span className="truncate font-medium">{entry.target}</span>
                      )}
                      {detailStr && (
                        <span className="truncate text-xs text-muted-foreground">
                          {detailStr}
                        </span>
                      )}
                    </div>
                    <div className="flex items-center gap-2 shrink-0 text-xs text-muted-foreground">
                      {entry.actor && <span>{entry.actor}</span>}
                      <span>{formatRelativeTime(entry.created_at)}</span>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  )
}
