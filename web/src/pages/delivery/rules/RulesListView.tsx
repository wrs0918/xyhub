import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Database, Loader2, Pencil, Trash2 } from 'lucide-react'
import { CopyableText } from '@/components/common/CopyableText'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatusBadge } from '@/components/common/StatusBadge'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { getStockStatusToneMeta } from '@/lib/status-tokens'
import { cn, formatPrice } from '@/lib/utils'
import type { DeliveryProduct } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { MODE_LABELS } from './ruleHelpers'

export interface RulesListViewProps {
  products: DeliveryProduct[]
  isLocked: (key: string) => boolean
  onToggleActive: (id: number, active: boolean) => void
  onOpenDryRun: (product: DeliveryProduct) => void
  onOpenEdit: (product: DeliveryProduct) => void
  onDelete: (product: DeliveryProduct) => void
  onOpenStock?: (productId: number) => void
}

function aiBargainBadge(
  p: DeliveryProduct,
  bargainOn: boolean
): { label: string; tone: 'neutral' | 'success' | 'warning' } {
  if (
    p.delivery_mode !== 'supplier' ||
    p.upstream_cost_cny === null ||
    p.upstream_cost_cny === undefined ||
    p.upstream_cost_cny <= 0
  ) {
    return { label: 'AI不议价（无进价）', tone: 'neutral' }
  }
  const floor = computeProfitFloor(p.upstream_cost_cny, p.min_profit_cny)
  if (floor === null) {
    return { label: 'AI不议价（无进价）', tone: 'neutral' }
  }
  if (
    (p.listing_online_count ?? 0) > 0 &&
    p.listing_min_price_cny &&
    floor >= p.listing_min_price_cny - 1e-6
  ) {
    return { label: 'AI不让价（保底≥在售价）', tone: 'warning' }
  }
  if (bargainOn) {
    return { label: `AI议价最低 ${formatPrice(floor)}`, tone: 'success' }
  }
  return { label: `AI议价最低 ${formatPrice(floor)}（未开启）`, tone: 'neutral' }
}

function getLinkedListingsMeta(p: DeliveryProduct): {
  label: string
  to: string
  variant: 'online' | 'bound_offline' | 'unbound'
} {
  if ((p.listing_online_count ?? 0) > 0) {
    const priceText = p.listing_min_price_cny
      ? p.listing_max_price_cny &&
        Math.abs(p.listing_max_price_cny - p.listing_min_price_cny) > 1e-6
        ? `${formatPrice(p.listing_min_price_cny)}–${formatPrice(p.listing_max_price_cny)}`
        : formatPrice(p.listing_min_price_cny)
      : null
    return {
      label: priceText
        ? `在售 ${p.listing_online_count} 件 · ${priceText} →`
        : `在售 ${p.listing_online_count} 件 →`,
      to: `/items?productId=${p.id}`,
      variant: 'online',
    }
  }
  if ((p.listing_total_count ?? 0) > 0) {
    return {
      label: `已绑 ${p.listing_total_count} 件（未在售）→`,
      to: `/items?productId=${p.id}`,
      variant: 'bound_offline',
    }
  }
  return {
    label: '未绑定商品 · 去绑定 →',
    to: '/items?unbound=1',
    variant: 'unbound',
  }
}

export function RulesListView({
  products,
  isLocked,
  onToggleActive,
  onOpenDryRun,
  onOpenEdit,
  onDelete,
  onOpenStock,
}: RulesListViewProps) {
  const navigate = useNavigate()
  const aiCfg = useQuery({
    queryKey: ['ai-cs-config'],
    queryFn: () => apiClient.getAiCsConfig(),
    staleTime: 60_000,
  })
  const bargainOn = Boolean(aiCfg.data?.ai_cs_bargain_enabled)

  return (
    <>
      {/* Mobile Rule Cards */}
      <div className="space-y-2.5 md:hidden">
        {products.map((p) => {
          const modeMeta = MODE_LABELS[p.delivery_mode] || MODE_LABELS.text
          const stockThreshold = p.low_stock_threshold ?? p.low_stock_alert ?? 0
          const lowStock = p.delivery_mode === 'stock' && p.stock_available <= stockThreshold

          return (
            <Card key={p.id}>
              <CardContent className="p-3.5 space-y-3">
                <div className="flex items-start justify-between gap-2.5">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge tone="neutral" label={modeMeta.shortLabel} />
                      <StatusBadge
                        tone={p.active ? 'success' : 'neutral'}
                        label={p.active ? '已启用' : '已暂停'}
                        dot={Boolean(p.active)}
                      />
                    </div>
                    <div className="font-medium text-sm leading-snug break-words">{p.name}</div>
                    <div>
                      <CopyableText
                        value={p.sku_code}
                        label="规则编号"
                        size="xs"
                        truncateMaxWidth="max-w-[200px]"
                      />
                    </div>
                    {(() => {
                      const linked = getLinkedListingsMeta(p)
                      return (
                        <button
                          type="button"
                          onClick={() => navigate(linked.to)}
                          className={cn(
                            'inline-flex min-h-8 items-center rounded-md px-2 py-1 text-xs font-medium tabular-nums transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                            linked.variant === 'online'
                              ? 'bg-primary/[0.08] text-primary hover:bg-primary/15 dark:bg-primary/20 dark:text-blue-200'
                              : linked.variant === 'bound_offline'
                                ? 'bg-muted text-foreground hover:bg-muted/80'
                                : 'bg-amber-500/12 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300'
                          )}
                        >
                          {linked.label}
                        </button>
                      )
                    })()}
                  </div>
                  <Switch
                    checked={Boolean(p.active)}
                    disabled={isLocked(`rule:toggle:${p.id}`) || isLocked(`rule:del:${p.id}`)}
                    onCheckedChange={(active) => onToggleActive(p.id, active)}
                    aria-label={`启用规则 ${p.name}`}
                  />
                </div>

                {/* Stock or supplier status strip */}
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/35 px-3 py-2 text-xs">
                  {p.delivery_mode === 'stock' ? (
                    <>
                      <span
                        className={cn(
                          lowStock ? 'font-medium text-destructive' : 'text-muted-foreground'
                        )}
                      >
                        {p.stock_available === 0
                          ? '卡密已空（0 个）'
                          : lowStock
                            ? `库存预警（剩 ${p.stock_available} 个）`
                            : `可用卡密：${p.stock_available} 个`}
                      </span>
                      <Button
                        type="button"
                        size="sm"
                        variant={lowStock ? 'default' : 'outline'}
                        className="h-7 px-2.5 text-xs"
                        onClick={() => onOpenStock?.(p.id)}
                      >
                        <Database className="size-3" />
                        管理库存
                      </Button>
                    </>
                  ) : p.delivery_mode === 'supplier' ? (
                    <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground min-w-0">
                      <span className="truncate">
                        货源：{p.supplier_name || `货源#${p.supplier_id}`}
                      </span>
                      {p.upstream_sku ? (
                        <CopyableText
                          value={p.upstream_sku}
                          label="上游商品编号"
                          size="xs"
                          truncateMaxWidth="max-w-[140px]"
                        />
                      ) : (
                        <span>(未填编号)</span>
                      )}
                      {p.stock_available > 0 && (
                        <StatusBadge
                          tone="success"
                          dot
                          label={`卡密优先 · 余 ${p.stock_available}`}
                          className="text-[11px]"
                        />
                      )}
                      {p.upstream_stock !== null && p.upstream_stock !== undefined && (
                        <StatusBadge
                          tone={p.upstream_stock === 0 ? 'danger' : 'success'}
                          dot
                          label={`上游 ${p.upstream_stock}`}
                          className="text-[11px]"
                        />
                      )}
                      {p.upstream_cost_cny !== null && p.upstream_cost_cny !== undefined && (
                        <StatusBadge
                          tone="neutral"
                          label={`成本 ¥${Number(p.upstream_cost_cny).toFixed(2)}`}
                          className="text-[11px]"
                        />
                      )}
                      {Boolean(p.margin_guard) &&
                        Number(p.max_cost_cny ?? 0) > 0 &&
                        p.upstream_cost_cny !== null &&
                        p.upstream_cost_cny !== undefined &&
                        Number(p.upstream_cost_cny) > Number(p.max_cost_cny) && (
                          <StatusBadge
                            tone="danger"
                            dot
                            label={`成本超上限 ¥${Number(p.upstream_cost_cny).toFixed(2)} > ¥${Number(p.max_cost_cny).toFixed(2)}`}
                            className="text-[11px]"
                          />
                        )}
                      {p.upstream_checked_at && (
                        <RelativeTimeTicker
                          value={p.upstream_checked_at}
                          suffix="更新"
                          className="text-[11px] text-muted-foreground"
                        />
                      )}
                    </div>
                  ) : (
                    <span className="text-muted-foreground">无限自动发送固定内容</span>
                  )}
                </div>

                {(() => {
                  const badge = aiBargainBadge(p, bargainOn)
                  return (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge
                        tone={badge.tone}
                        label={badge.label}
                        className="font-mono text-[11px]"
                      />
                    </div>
                  )
                })()}

                <div className="flex items-center gap-2 pt-0.5">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-9 flex-1 text-xs"
                    disabled={isLocked(`rule:test:${p.id}`)}
                    onClick={() => onOpenDryRun(p)}
                  >
                    {isLocked(`rule:test:${p.id}`) && <Loader2 className="size-3.5 animate-spin" />}
                    测试发货
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    className="h-9 flex-1 text-xs"
                    disabled={isLocked(`rule:del:${p.id}`)}
                    onClick={() => onOpenEdit(p)}
                  >
                    <Pencil className="size-3.5" />
                    编辑
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-9 px-2.5 text-xs text-destructive hover:text-destructive"
                    aria-label={`删除规则 ${p.name}`}
                    disabled={isLocked(`rule:del:${p.id}`) || isLocked(`rule:toggle:${p.id}`)}
                    onClick={() => onDelete(p)}
                  >
                    <Trash2 className="size-3.5" />
                  </Button>
                </div>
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
              <TableHead>发货模式</TableHead>
              <TableHead className="text-right">关联商品</TableHead>
              <TableHead>风控与保护</TableHead>
              <TableHead className="text-center">库存状态</TableHead>
              <TableHead className="text-center">状态</TableHead>
              <TableHead className="text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {products.map((p) => {
              const modeMeta = MODE_LABELS[p.delivery_mode] || MODE_LABELS.text
              const stockThreshold = p.low_stock_threshold ?? p.low_stock_alert ?? 0

              return (
                <TableRow key={p.id}>
                  <TableCell className="max-w-[240px]">
                    <div className="truncate font-medium" title={p.name}>
                      {p.name}
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                      <CopyableText
                        value={p.sku_code}
                        label="规则编号"
                        size="xs"
                        truncateMaxWidth="max-w-[150px]"
                      />
                      {p.delivery_mode === 'supplier' && p.upstream_sku && (
                        <span className="inline-flex items-center gap-1 min-w-0">
                          <span
                            className="max-w-[110px] truncate"
                            title={p.supplier_name || `货源#${p.supplier_id}`}
                          >
                            → {p.supplier_name || `货源#${p.supplier_id}`}
                          </span>
                          <CopyableText
                            value={p.upstream_sku}
                            label="上游商品编号"
                            size="xs"
                            truncateMaxWidth="max-w-[110px]"
                          />
                        </span>
                      )}
                    </div>
                  </TableCell>
                  <TableCell>
                    <StatusBadge tone="neutral" label={modeMeta.shortLabel} />
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {(() => {
                      const linked = getLinkedListingsMeta(p)
                      return (
                        <button
                          type="button"
                          onClick={() => navigate(linked.to)}
                          className={cn(
                            'inline-flex min-h-8 items-center rounded-md px-2 py-1 text-xs font-medium whitespace-nowrap transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                            linked.variant === 'online'
                              ? 'text-primary hover:bg-primary/[0.08] dark:text-blue-300'
                              : linked.variant === 'bound_offline'
                                ? 'text-muted-foreground hover:bg-muted hover:text-foreground'
                                : 'text-amber-700 hover:bg-amber-500/12 dark:text-amber-300'
                          )}
                        >
                          {linked.label}
                        </button>
                      )
                    })()}
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap items-center gap-1">
                      {p.delivery_mode === 'supplier' &&
                        p.upstream_cost_cny !== null &&
                        p.upstream_cost_cny !== undefined &&
                        p.upstream_cost_cny > 0 && (
                          <StatusBadge
                            tone="neutral"
                            label={`进价 ${formatPrice(p.upstream_cost_cny)}`}
                            className="font-mono text-[11px]"
                          />
                        )}
                      {(() => {
                        const badge = aiBargainBadge(p, bargainOn)
                        return (
                          <StatusBadge
                            tone={badge.tone}
                            label={badge.label}
                            className="font-mono text-[11px]"
                          />
                        )
                      })()}
                      {p.margin_guard && p.delivery_mode === 'supplier' && (
                        <StatusBadge
                          tone="success"
                          dot
                          label={`保底净利 ¥${p.min_profit_cny ?? 0}`}
                          className="text-[11px]"
                        />
                      )}
                      {p.oos_strategy === 'price_hike' ? (
                        <StatusBadge
                          tone="warning"
                          label={`缺货改 ¥${p.oos_hike_price_cny || 999}`}
                          className="text-[11px]"
                        />
                      ) : p.oos_strategy === 'alert_only' ? (
                        <StatusBadge tone="neutral" label="缺货仅提醒" className="text-[11px]" />
                      ) : p.auto_downshelf_on_oos || p.oos_strategy === 'downshelf' ? (
                        <StatusBadge tone="neutral" label="缺货保护" className="text-[11px]" />
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell className="text-center tabular-nums">
                    {p.delivery_mode === 'stock' ? (
                      (() => {
                        const stockMeta = getStockStatusToneMeta({
                          available: p.stock_available,
                          threshold: stockThreshold,
                        })
                        return (
                          <button
                            type="button"
                            onClick={() => onOpenStock?.(p.id)}
                            title="点击管理该规则卡密库存"
                            className="cursor-pointer"
                          >
                            <StatusBadge
                              tone={stockMeta.tone}
                              dot={stockMeta.dot}
                              pulse={stockMeta.pulse}
                              label={
                                p.stock_available <= 0
                                  ? '缺货 · 补卡'
                                  : `可用 ${p.stock_available}`
                              }
                            />
                          </button>
                        )
                      })()
                    ) : p.delivery_mode === 'supplier' ? (
                      <div className="inline-flex flex-col items-center gap-1">
                        {p.stock_available > 0 && (
                          <StatusBadge
                            tone="success"
                            dot
                            label={`卡密优先 · 余 ${p.stock_available}`}
                            className="text-[10px]"
                          />
                        )}
                        <StatusBadge
                          tone={
                            p.upstream_stock === 0
                              ? 'danger'
                              : p.upstream_stock !== null && p.upstream_stock !== undefined
                                ? 'success'
                                : 'neutral'
                          }
                          dot={p.upstream_stock !== null && p.upstream_stock !== undefined}
                          label={
                            p.upstream_stock !== null && p.upstream_stock !== undefined
                              ? `上游 ${p.upstream_stock}`
                              : '实时查价'
                          }
                        />
                        {Boolean(p.margin_guard) &&
                          Number(p.max_cost_cny ?? 0) > 0 &&
                          p.upstream_cost_cny !== null &&
                          p.upstream_cost_cny !== undefined &&
                          Number(p.upstream_cost_cny) > Number(p.max_cost_cny) && (
                            <StatusBadge
                              tone="danger"
                              label="成本超上限"
                              title={`上游成本 ¥${Number(p.upstream_cost_cny).toFixed(2)} > 成本上限 ¥${Number(p.max_cost_cny).toFixed(2)}`}
                              className="text-[10px]"
                            />
                          )}
                      </div>
                    ) : (
                      <StatusBadge tone="success" label="无限发" dot />
                    )}
                  </TableCell>
                  <TableCell className="text-center">
                    <Switch
                      checked={Boolean(p.active)}
                      disabled={isLocked(`rule:toggle:${p.id}`) || isLocked(`rule:del:${p.id}`)}
                      onCheckedChange={(active) => onToggleActive(p.id, active)}
                      aria-label={`启用规则 ${p.name}`}
                    />
                  </TableCell>
                  <TableCell className="text-right whitespace-nowrap">
                    <div className="flex items-center justify-end gap-1">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 px-2.5 text-xs"
                        title="不扣卡密库存、不扣货源余额，预演买家实际收到的消息"
                        disabled={isLocked(`rule:test:${p.id}`)}
                        onClick={() => onOpenDryRun(p)}
                      >
                        {isLocked(`rule:test:${p.id}`) && (
                          <Loader2 className="size-3.5 animate-spin" />
                        )}
                        测试发货
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        disabled={isLocked(`rule:del:${p.id}`)}
                        onClick={() => onOpenEdit(p)}
                        title="编辑规则"
                        aria-label={`编辑规则 ${p.name}`}
                      >
                        <Pencil className="size-3.5" />
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        className="text-destructive hover:text-destructive"
                        disabled={isLocked(`rule:del:${p.id}`) || isLocked(`rule:toggle:${p.id}`)}
                        onClick={() => onDelete(p)}
                        title="删除规则"
                        aria-label={`删除规则 ${p.name}`}
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
    </>
  )
}
