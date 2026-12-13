import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  Shield,
  ShieldAlert,
  TrendingDown,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatCard } from '@/components/common/StatCard'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { cn, errorMessage, formatDateTime, formatPrice } from '@/lib/utils'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

const OOS_STRATEGY_OPTIONS: Array<{
  value: 'price_hike' | 'downshelf' | 'alert_only'
  label: string
  desc: string
}> = [
  {
    value: 'price_hike',
    label: '缺货改高价防误拍',
    desc: '上游缺货时临时改为高价（默认 ¥999）保留权重，补货自动恢复；成本上涨时按进货价涨幅同比例上调售价',
  },
  {
    value: 'downshelf',
    label: '缺货自动下架',
    desc: '上游缺货时自动下架，补货自动重新上架；成本上涨时按进货价涨幅同比例上调售价',
  },
  {
    value: 'alert_only',
    label: '仅发送通知',
    desc: '仅推送缺货或倒挂通知提醒，不自动修改商品价格与上下架状态',
  },
]

export function WatchdogTab() {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const watchdogQuery = useQuery({
    queryKey: ['watchdog-status'],
    queryFn: apiClient.getWatchdogStatus,
  })

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
  })

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
  })

  const [strategy, setStrategy] = React.useState<'price_hike' | 'downshelf' | 'alert_only'>(
    'price_hike'
  )
  const [hikePrice, setHikePrice] = React.useState('999')

  React.useEffect(() => {
    const s =
      watchdogQuery.data?.oos_strategy || settingsQuery.data?.watchdog_oos_strategy || ''
    if (s === 'price_hike' || s === 'downshelf' || s === 'alert_only') {
      setStrategy(s)
    }
    if (
      settingsQuery.data?.watchdog_hike_price_cny !== undefined &&
      settingsQuery.data.watchdog_hike_price_cny > 0
    ) {
      setHikePrice(String(settingsQuery.data.watchdog_hike_price_cny))
    }
  }, [
    watchdogQuery.data?.oos_strategy,
    settingsQuery.data?.watchdog_oos_strategy,
    settingsQuery.data?.watchdog_hike_price_cny,
  ])

  const applyStrategyMutation = useMutation({
    mutationFn: (vars: {
      oos_strategy: 'price_hike' | 'downshelf' | 'alert_only'
      oos_hike_price_cny?: number
    }) => apiClient.applyWatchdogStrategy(vars),
    onSuccess: (res) => {
      const label =
        OOS_STRATEGY_OPTIONS.find((o) => o.value === res.oos_strategy)?.label ?? res.oos_strategy
      toast.success(
        `已应用缺货保护策略：${label}${
          res.oos_strategy === 'price_hike' ? `（临时挂价 ¥${res.oos_hike_price_cny}）` : ''
        }，同步更新 ${res.updated_products} 条规则`
      )
      void qc.invalidateQueries({ queryKey: ['watchdog-status'] })
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存缺货保护策略失败')),
  })

  const runMutation = useMutation({
    mutationFn: () => apiClient.runWatchdog({ dry_run: false }),
    onSuccess: (res) => {
      toast.success(
        `巡检完成：检查 ${res.checked_count} 个商品，缺货 ${res.oos_count} 个，成本倒挂 ${res.inversion_count} 个`
      )
      void qc.invalidateQueries({ queryKey: ['watchdog-status'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '执行巡检失败')),
  })

  const handleApplyStrategy = (vars: {
    oos_strategy: 'price_hike' | 'downshelf' | 'alert_only'
    oos_hike_price_cny?: number
  }) => {
    if (applyStrategyMutation.isPending || isLocked('watchdog:strategy')) return
    void runLocked('watchdog:strategy', () => applyStrategyMutation.mutateAsync(vars))
  }

  const status = watchdogQuery.data
  const products = productsQuery.data ?? []

  // Merge watchdog results with supplier-mode products
  const rows = React.useMemo(() => {
    const resultMap = new Map(
      (status?.results ?? []).map((r) => [r.product_id, r])
    )
    const supplierProducts = products.filter(
      (p) => p.delivery_mode === 'supplier' || resultMap.has(p.id)
    )
    return supplierProducts.map((p) => {
      const check = resultMap.get(p.id)
      const upstreamStock = check?.upstream_stock ?? p.upstream_stock ?? null
      const upstreamCost = check?.upstream_cost_cny ?? p.upstream_cost_cny ?? null
      const hasOnlineListing =
        (p.listing_online_count ?? 0) > 0 &&
        p.listing_min_price_cny !== null &&
        p.listing_min_price_cny !== undefined &&
        p.listing_min_price_cny > 0
      const onlineMinPrice = hasOnlineListing ? (p.listing_min_price_cny as number) : null
      const onlineMaxPrice =
        hasOnlineListing &&
        p.listing_max_price_cny &&
        Math.abs(p.listing_max_price_cny - (p.listing_min_price_cny as number)) > 1e-6
          ? p.listing_max_price_cny
          : null
      const profitFloor = computeProfitFloor(upstreamCost, p.min_profit_cny)
      const margin =
        hasOnlineListing && onlineMinPrice !== null && upstreamCost !== null
          ? Math.round((onlineMinPrice - upstreamCost) * 100) / 100
          : null
      const inStock =
        check?.in_stock !== undefined && check?.in_stock !== null
          ? check.in_stock
          : upstreamStock !== null
            ? upstreamStock > 0
            : null
      return {
        product_id: p.id,
        sku_code: p.sku_code,
        product_name: p.name,
        supplier_name:
          check?.supplier_name ||
          p.supplier_name ||
          (p.supplier_id ? `货源#${p.supplier_id}` : '—'),
        upstream_sku: check?.upstream_sku || p.upstream_sku || '—',
        in_stock: inStock,
        upstream_stock: upstreamStock,
        upstream_cost_cny: upstreamCost,
        has_online_listing: hasOnlineListing,
        online_min_price_cny: onlineMinPrice,
        online_max_price_cny: onlineMaxPrice,
        profit_floor_cny: profitFloor,
        min_profit_cny: p.min_profit_cny ?? 0,
        margin_cny: margin,
        action_taken: check?.action_taken || 'none',
        price_protected: (check?.price_protected_count ?? 0) > 0,
        price_restored: (check?.price_restored_count ?? 0) > 0,
        follow_price_cny: check?.follow_price_cny ?? null,
        alert_reason: check?.alert_reason || '',
        alert_message: check?.alert_message || '',
        checked_at: check?.checked_at || p.upstream_checked_at || null,
        error: check?.error || null,
      }
    })
  }, [products, status?.results])

  if (watchdogQuery.isLoading && productsQuery.isLoading) {
    return <Skeleton className="h-64 w-full rounded-lg" />
  }

  return (
    <div className="space-y-4">
      {/* Compact 1-Row Strategy & Patrol Control Bar */}
      <div className="flex flex-col gap-3 rounded-lg border bg-card px-4 py-3 xl:flex-row xl:items-center xl:justify-between">
        <div className="flex flex-wrap items-center gap-2.5">
          <span className="text-xs font-medium text-muted-foreground">
            缺货保护策略
          </span>
          <div
            role="radiogroup"
            aria-label="缺货保护处理方式"
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs"
          >
            {OOS_STRATEGY_OPTIONS.map((opt) => {
              const active = strategy === opt.value
              return (
                <button
                  key={opt.value}
                  type="button"
                  role="radio"
                  aria-checked={active}
                  disabled={applyStrategyMutation.isPending || isLocked('watchdog:strategy')}
                  title={opt.desc}
                  onClick={() => {
                    if (applyStrategyMutation.isPending || isLocked('watchdog:strategy')) {
                      return
                    }
                    setStrategy(opt.value)
                    const parsedPrice = Number(hikePrice) || 999
                    handleApplyStrategy({
                      oos_strategy: opt.value,
                      ...(opt.value === 'price_hike'
                        ? { oos_hike_price_cny: parsedPrice }
                        : {}),
                    })
                  }}
                  className={cn(
                    'inline-flex h-7 items-center rounded-md px-2.5 font-medium transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    active
                      ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  {opt.label}
                </button>
              )
            })}
          </div>

          {strategy === 'price_hike' && (
            <div className="flex items-center gap-1.5">
              <Label htmlFor="wd-hike-price" className="text-xs text-muted-foreground whitespace-nowrap">
                临时挂价 ¥
              </Label>
              <Input
                id="wd-hike-price"
                type="number"
                min="1"
                step="1"
                className="h-8 w-24 font-mono text-xs tabular-nums"
                value={hikePrice}
                onChange={(e) => setHikePrice(e.target.value)}
              />
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 px-2.5 text-xs"
                disabled={applyStrategyMutation.isPending || isLocked('watchdog:strategy')}
                onClick={() =>
                  handleApplyStrategy({
                    oos_strategy: strategy,
                    oos_hike_price_cny: Math.max(1, Number(hikePrice) || 999),
                  })
                }
              >
                {applyStrategyMutation.isPending || isLocked('watchdog:strategy') ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : null}
                应用挂价
              </Button>
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-3 text-xs"
            onClick={() => {
              void watchdogQuery.refetch()
              void productsQuery.refetch()
            }}
            disabled={watchdogQuery.isFetching}
          >
            <RefreshCw className={cn('size-3.5', watchdogQuery.isFetching && 'animate-spin')} />
            刷新
          </Button>
          <ActionLockButton
            lockKey="watchdog:run"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            externalLoading={runMutation.isPending || Boolean(status?.running)}
            loadingText="巡检中…"
            onAction={() => runLocked('watchdog:run', () => runMutation.mutateAsync())}
          >
            <Play className="size-3.5" />
            立即巡检
          </ActionLockButton>
        </div>
      </div>

      {/* KPI Summary */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-6">
        <StatCard
          label="巡检商品"
          value={status?.checked_count ?? rows.length}
          hint={
            status?.last_run_at
              ? `上次巡检 ${formatDateTime(status.last_run_at)}`
              : '等待首次自动巡检'
          }
          icon={Activity}
          tone="primary"
        />
        <StatCard
          label="上游缺货"
          value={status?.oos_count ?? 0}
          hint="上游无货或库存为 0"
          icon={AlertTriangle}
          tone={(status?.oos_count ?? 0) > 0 ? 'warning' : 'success'}
        />
        <StatCard
          label="成本倒挂"
          value={status?.inversion_count ?? 0}
          hint="进价上涨低于净利底线"
          icon={TrendingDown}
          tone={(status?.inversion_count ?? 0) > 0 ? 'destructive' : 'success'}
        />
        <StatCard
          label="改价保护中"
          value={status?.price_protected ?? 0}
          hint="临时挂高价防误拍"
          icon={Shield}
          tone={(status?.price_protected ?? 0) > 0 ? 'primary' : 'default'}
        />
        <StatCard
          label="已恢复原价"
          value={status?.price_restored ?? 0}
          hint="补货后自动改回售价"
          icon={RotateCcw}
          tone={(status?.price_restored ?? 0) > 0 ? 'success' : 'default'}
        />
        <StatCard
          label="已自动下架"
          value={status?.downshelf_count ?? 0}
          hint={
            status?.interval_sec
              ? `每 ${Math.max(1, Math.round(status.interval_sec / 60))} 分钟自动巡检`
              : '防超卖保护'
          }
          icon={ShieldAlert}
          tone={(status?.downshelf_count ?? 0) > 0 ? 'warning' : 'default'}
        />
      </div>

      {status?.last_error && (
        <Alert variant="destructive">
          <AlertTriangle className="size-4" />
          <AlertDescription className="text-xs">最近巡检提示：{status.last_error}</AlertDescription>
        </Alert>
      )}

      {rows.length === 0 ? (
        <EmptyState
          icon={Activity}
          title="暂无需要巡检的上游代发商品"
          description="固定内容与本地卡密模式无上游涨价风险；创建「上游货源代发」规则后将在此自动监控上游库存与进货成本。"
        />
      ) : (
        <>
          {/* Mobile Cards */}
          <div className="space-y-2.5 md:hidden">
            {rows.map((row) => {
              const isOos = row.in_stock === false || row.upstream_stock === 0
              const isInverted =
                row.margin_cny !== null && row.margin_cny < row.min_profit_cny
              const isNegative = row.margin_cny !== null && row.margin_cny < 0

              return (
                <Card key={row.product_id}>
                  <CardContent className="p-3.5 space-y-2.5 text-xs">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="font-medium text-sm truncate">{row.product_name}</div>
                        <div className="text-muted-foreground truncate">
                          {row.supplier_name} · {row.upstream_sku}
                        </div>
                      </div>
                      {isOos ? (
                        <StatusBadge tone="danger" label="上游缺货" dot />
                      ) : row.in_stock === true || (row.upstream_stock ?? 0) > 0 ? (
                        <StatusBadge
                          tone="success"
                          dot
                          label={`有货${row.upstream_stock !== null ? ` (${row.upstream_stock})` : ''}`}
                        />
                      ) : (
                        <StatusBadge tone="neutral" label="待巡检" />
                      )}
                    </div>

                    <div className="grid grid-cols-3 gap-2 rounded-md bg-muted/35 p-2.5">
                      <div>
                        <div className="text-muted-foreground">最新进价</div>
                        <div className="mt-0.5 font-semibold tabular-nums">
                          {formatPrice(row.upstream_cost_cny)}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">在售标价</div>
                        <div className="mt-0.5 font-semibold tabular-nums">
                          {row.has_online_listing && row.online_min_price_cny !== null ? (
                            row.online_max_price_cny ? (
                              `${formatPrice(row.online_min_price_cny)}–${formatPrice(row.online_max_price_cny)}`
                            ) : (
                              formatPrice(row.online_min_price_cny)
                            )
                          ) : (
                            <span className="font-normal text-muted-foreground">未上架</span>
                          )}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">单笔毛利</div>
                        {row.has_online_listing ? (
                          <div
                            className={cn(
                              'mt-0.5 font-semibold tabular-nums',
                              isNegative
                                ? 'text-destructive'
                                : isInverted
                                  ? 'text-amber-700 dark:text-amber-400'
                                  : 'text-emerald-700 dark:text-emerald-400'
                            )}
                          >
                            {row.margin_cny !== null ? formatPrice(row.margin_cny) : '—'}
                          </div>
                        ) : row.profit_floor_cny !== null ? (
                          <div className="mt-0.5">
                            <StatusBadge
                              tone="neutral"
                              label={`保底线 ${formatPrice(row.profit_floor_cny)}`}
                              className="text-[11px] tabular-nums"
                            />
                          </div>
                        ) : (
                          <div className="mt-0.5 text-muted-foreground">—</div>
                        )}
                      </div>
                    </div>

                    {row.price_protected && (
                      <StatusBadge
                        tone="warning"
                        dot
                        label="改价保护中，补货后自动恢复原价"
                      />
                    )}
                    {row.action_taken === 'price_follow' && (
                      <StatusBadge
                        tone="success"
                        dot
                        label={
                          row.follow_price_cny != null
                            ? `成本上涨已跟价 → ¥${Number(row.follow_price_cny).toFixed(2)}`
                            : '成本上涨已自动跟价'
                        }
                      />
                    )}
                  </CardContent>
                </Card>
              )
            })}
          </div>

          {/* Desktop Table */}
          <div className="hidden md:block overflow-hidden rounded-lg border bg-card">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>规则名称</TableHead>
                  <TableHead>上游供货商 / SKU</TableHead>
                  <TableHead className="text-center">库存状态</TableHead>
                  <TableHead className="text-right">最新进价</TableHead>
                  <TableHead className="text-right">在售标价</TableHead>
                  <TableHead>单笔毛利与保护状态</TableHead>
                  <TableHead>最近巡检</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((row) => {
                  const isOos = row.in_stock === false || row.upstream_stock === 0
                  const isInverted =
                    row.margin_cny !== null && row.margin_cny < row.min_profit_cny
                  const isNegative = row.margin_cny !== null && row.margin_cny < 0

                  return (
                    <TableRow key={row.product_id}>
                      <TableCell className="max-w-[240px]">
                        <div className="truncate font-medium" title={row.product_name}>
                          {row.product_name}
                        </div>
                        <CopyableText
                          value={row.sku_code}
                          label="规则编号"
                          truncateMaxWidth="max-w-[190px]"
                          className="text-xs text-muted-foreground"
                        />
                      </TableCell>
                      <TableCell className="max-w-[220px] text-xs">
                        <div className="truncate font-medium" title={row.supplier_name}>
                          {row.supplier_name}
                        </div>
                        {row.upstream_sku && row.upstream_sku !== '—' ? (
                          <CopyableText
                            value={row.upstream_sku}
                            label="上游商品编号"
                            truncateMaxWidth="max-w-[180px]"
                            className="text-xs text-muted-foreground"
                          />
                        ) : (
                          <div className="truncate text-muted-foreground font-mono">
                            {row.upstream_sku}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className="text-center tabular-nums">
                        {isOos ? (
                          <StatusBadge tone="danger" label="缺货" dot className="text-[11px]" />
                        ) : row.upstream_stock !== null ? (
                          <StatusBadge
                            tone="success"
                            label={`有货 (${row.upstream_stock})`}
                            dot
                            className="text-[11px]"
                          />
                        ) : row.in_stock === true ? (
                          <StatusBadge tone="success" label="有货" dot className="text-[11px]" />
                        ) : (
                          <StatusBadge tone="neutral" label="待巡检" className="text-[11px]" />
                        )}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {formatPrice(row.upstream_cost_cny)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums font-medium">
                        {row.has_online_listing && row.online_min_price_cny !== null ? (
                          row.online_max_price_cny ? (
                            `${formatPrice(row.online_min_price_cny)}–${formatPrice(row.online_max_price_cny)}`
                          ) : (
                            formatPrice(row.online_min_price_cny)
                          )
                        ) : (
                          <span className="text-xs font-normal text-muted-foreground">未上架</span>
                        )}
                      </TableCell>
                      <TableCell className="max-w-[240px]">
                        {row.error &&
                        row.alert_reason !== 'max_cost_breached' &&
                        row.alert_reason !== 'min_profit_breached' &&
                        row.alert_reason !== 'out_of_stock' ? (
                          <StatusBadge
                            tone="danger"
                            dot
                            label={row.alert_reason === 'not_found' ? '上游已下架' : '巡检异常'}
                            title={row.error}
                            className="text-[11px]"
                          />
                        ) : !row.has_online_listing ? (
                          row.profit_floor_cny !== null ? (
                            <StatusBadge
                              tone="neutral"
                              label={`保底线 ${formatPrice(row.profit_floor_cny)}`}
                              className="text-[11px] tabular-nums"
                            />
                          ) : (
                            <StatusBadge tone="neutral" label="待巡检" className="text-[11px]" />
                          )
                        ) : isNegative ? (
                          <StatusBadge
                            tone="danger"
                            dot
                            label={`亏本熔断 ${formatPrice(row.margin_cny)}`}
                            className="text-[11px]"
                          />
                        ) : isInverted ? (
                          <StatusBadge
                            tone="warning"
                            dot
                            label={`低于净利底线 ${formatPrice(row.margin_cny)}`}
                            className="text-[11px]"
                          />
                        ) : row.margin_cny !== null ? (
                          <StatusBadge
                            tone="success"
                            dot
                            label={`毛利 +${formatPrice(row.margin_cny)}`}
                            className="text-[11px]"
                          />
                        ) : (
                          <StatusBadge tone="neutral" label="待巡检" className="text-[11px]" />
                        )}
                        {(row.alert_message || row.error) && (
                          <div
                            className="mt-1 truncate text-[11px] text-muted-foreground"
                            title={row.alert_message || row.error || ''}
                          >
                            {row.alert_message || row.error}
                          </div>
                        )}
                        {row.action_taken && row.action_taken !== 'none' && (
                          <div className="mt-0.5 text-[11px] text-amber-700 dark:text-amber-400">
                            保护动作：
                            {row.action_taken === 'price_follow'
                              ? row.follow_price_cny != null
                                ? `成本上涨已跟价 → ¥${Number(row.follow_price_cny).toFixed(2)}`
                                : '成本上涨已自动跟价'
                              : row.action_taken === 'downshelf'
                                ? '已自动下架'
                                : row.action_taken === 'reshelf'
                                  ? '补货已自动重新上架'
                                  : row.action_taken === 'price_hike'
                                    ? '已临时改高价防误拍'
                                    : row.action_taken === 'price_restore' ||
                                        row.action_taken === 'price_restored'
                                      ? '已恢复原价'
                                      : row.action_taken === 'alert'
                                        ? '已发送通知'
                                        : row.action_taken}
                          </div>
                        )}
                        {(row.price_protected || row.price_restored) && (
                          <div className="mt-1 flex flex-wrap gap-1">
                            {row.price_protected && (
                              <StatusBadge
                                tone="warning"
                                dot
                                label="改价保护中"
                                className="text-[10px]"
                              />
                            )}
                            {row.price_restored && (
                              <StatusBadge
                                tone="success"
                                dot
                                label="已恢复原价"
                                className="text-[10px]"
                              />
                            )}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                        <RelativeTimeTicker value={row.checked_at} fallback="未巡检" />
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        </>
      )}
    </div>
  )
}
