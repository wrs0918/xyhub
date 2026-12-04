import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Loader2,
  Play,
  RefreshCw,
  ShieldAlert,
  TrendingDown,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatDateTime, formatPrice } from '@/lib/utils'
import { EmptyState } from '@/components/common/EmptyState'
import { StatCard } from '@/components/common/StatCard'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

export function WatchdogTab() {
  const qc = useQueryClient()

  const watchdogQuery = useQuery({
    queryKey: ['watchdog-status'],
    queryFn: apiClient.getWatchdogStatus,
  })

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
  })

  const runMutation = useMutation({
    mutationFn: () => apiClient.runWatchdog({ dry_run: false }),
    onSuccess: (res) => {
      toast.success(
        `巡检完成：已检 ${res.checked_count} 个商品，缺货 ${res.oos_count}，倒挂 ${res.inversion_count}`
      )
      void qc.invalidateQueries({ queryKey: ['watchdog-status'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '触发上游巡检失败')),
  })

  const status = watchdogQuery.data
  const products = productsQuery.data ?? []

  // Merge watchdog results with supplier-mode products so the table is always informative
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
      const price = check?.default_price_cny ?? p.default_price_cny ?? 0
      const margin =
        check?.margin_cny !== undefined && check?.margin_cny !== null
          ? check.margin_cny
          : upstreamCost !== null
            ? price - upstreamCost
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
        supplier_name: check?.supplier_name || p.supplier_name || (p.supplier_id ? `货源#${p.supplier_id}` : '—'),
        upstream_sku: check?.upstream_sku || p.upstream_sku || '—',
        in_stock: inStock,
        upstream_stock: upstreamStock,
        upstream_cost_cny: upstreamCost,
        default_price_cny: price,
        min_profit_cny: p.min_profit_cny ?? 0,
        margin_cny: margin,
        action_taken: check?.action_taken || 'none',
        checked_at: check?.checked_at || p.upstream_checked_at || null,
        error: check?.error || null,
      }
    })
  }, [products, status?.results])

  if (watchdogQuery.isLoading && productsQuery.isLoading) {
    return <Skeleton className="h-64 w-full rounded-xl" />
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">上游库存与成本巡检 (Watchdog)</h2>
          <p className="text-xs text-muted-foreground">
            定时扫描所有货源代发商品的上游库存与进价波动，发现缺货或成本倒挂时自动下架闲鱼在售商品并告警。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              void watchdogQuery.refetch()
              void productsQuery.refetch()
            }}
            disabled={watchdogQuery.isFetching}
          >
            <RefreshCw className={`size-3.5 ${watchdogQuery.isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={runMutation.isPending || status?.running}
            onClick={() => runMutation.mutate()}
          >
            {runMutation.isPending || status?.running ? (
              <Loader2 className="size-4 animate-spin" />
            ) : (
              <Play className="size-3.5" />
            )}
            立即巡检
          </Button>
        </div>
      </div>

      {/* KPI Summary */}
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <StatCard
          label="最近巡检商品数"
          value={status?.checked_count ?? rows.length}
          hint={
            status?.last_run_at
              ? `上次运行：${formatDateTime(status.last_run_at)}`
              : '尚未执行过巡检'
          }
          icon={Activity}
          tone="primary"
        />
        <StatCard
          label="上游缺货数"
          value={status?.oos_count ?? 0}
          hint="上游无货或库存为 0"
          icon={AlertTriangle}
          tone={(status?.oos_count ?? 0) > 0 ? 'warning' : 'success'}
        />
        <StatCard
          label="成本倒挂数"
          value={status?.inversion_count ?? 0}
          hint="上游涨价导致毛利低于阈值"
          icon={TrendingDown}
          tone={(status?.inversion_count ?? 0) > 0 ? 'destructive' : 'success'}
        />
        <StatCard
          label="已自动下架"
          value={status?.downshelf_count ?? 0}
          hint={status?.interval_sec ? `巡检间隔 ${Math.round(status.interval_sec / 60)} 分钟` : '防超卖保护'}
          icon={ShieldAlert}
          tone={(status?.downshelf_count ?? 0) > 0 ? 'warning' : 'default'}
        />
      </div>

      {status?.last_error && (
        <Alert variant="destructive">
          <AlertTriangle className="size-4" />
          <AlertDescription className="text-xs">最近巡检异常：{status.last_error}</AlertDescription>
        </Alert>
      )}

      {rows.length === 0 ? (
        <EmptyState
          icon={Activity}
          title="暂无需要巡检的上游货源商品"
          description="当发货规则选择「货源自动代发」模式后，此处会自动追踪其上游库存、实时进价与毛利健康度。"
        />
      ) : (
        <Card>
          <CardContent className="p-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>商品 / SKU</TableHead>
                  <TableHead>货源 &amp; 上游 SKU</TableHead>
                  <TableHead className="text-center">上游库存</TableHead>
                  <TableHead className="text-right">上游进价</TableHead>
                  <TableHead className="text-right">默认售价</TableHead>
                  <TableHead>毛利健康度</TableHead>
                  <TableHead>巡检时间</TableHead>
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
                      <TableCell>
                        <div className="font-medium">{row.product_name}</div>
                        <code className="text-xs text-muted-foreground">{row.sku_code}</code>
                      </TableCell>
                      <TableCell className="text-xs">
                        <div className="font-medium">{row.supplier_name}</div>
                        <div className="text-muted-foreground font-mono">{row.upstream_sku}</div>
                      </TableCell>
                      <TableCell className="text-center tabular-nums">
                        {isOos ? (
                          <Badge variant="destructive" className="text-[11px]">
                            缺货
                          </Badge>
                        ) : row.upstream_stock !== null ? (
                          <Badge variant="outline" className="text-[11px] text-emerald-600">
                            {row.upstream_stock}
                          </Badge>
                        ) : row.in_stock === true ? (
                          <Badge variant="outline" className="text-[11px] text-emerald-600">
                            有货
                          </Badge>
                        ) : (
                          <span className="text-xs text-muted-foreground">未检测</span>
                        )}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        {formatPrice(row.upstream_cost_cny)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums font-medium">
                        {formatPrice(row.default_price_cny)}
                      </TableCell>
                      <TableCell>
                        {row.error ? (
                          <Badge variant="destructive" className="text-[11px]">
                            检测异常
                          </Badge>
                        ) : isNegative ? (
                          <Badge variant="destructive" className="text-[11px]">
                            倒挂 {formatPrice(row.margin_cny)}
                          </Badge>
                        ) : isInverted ? (
                          <Badge
                            variant="outline"
                            className="border-amber-500/40 bg-amber-500/12 text-amber-700 dark:text-amber-400 text-[11px]"
                          >
                            低毛利 {formatPrice(row.margin_cny)}
                          </Badge>
                        ) : row.margin_cny !== null ? (
                          <Badge
                            variant="outline"
                            className="border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 text-[11px]"
                          >
                            <CheckCircle2 className="mr-1 size-3" />
                            健康 +{formatPrice(row.margin_cny)}
                          </Badge>
                        ) : (
                          <span className="text-xs text-muted-foreground">待巡检</span>
                        )}
                        {row.action_taken && row.action_taken !== 'none' && (
                          <div className="mt-1 text-[11px] text-amber-600 dark:text-amber-400">
                            动作：{row.action_taken}
                          </div>
                        )}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                        {formatDateTime(row.checked_at)}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      )}
    </div>
  )
}
