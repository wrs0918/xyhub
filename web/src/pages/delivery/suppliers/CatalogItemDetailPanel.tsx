import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  ChevronDown,
  ChevronRight,
  Copy,
  ExternalLink,
  FileText,
  Loader2,
  Mail,
  Package,
  Plus,
  RefreshCw,
  ShieldCheck,
  Truck,
  X,
  Zap,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, copyToClipboard, errorMessage, formatCurrency, formatPrice } from '@/lib/utils'
import type { SupplierRecord } from '@/types/index'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Separator } from '@/components/ui/separator'
import {
  analyzeDeliveryMode,
  formatRawValue,
  resolveCostCny,
  translateDeliveryType,
  type CatalogItem,
} from './supplierHelpers'

export interface CatalogItemDetailPanelProps {
  item: CatalogItem
  supplier: SupplierRecord | null
  mappedLocalSku?: string
  catalogOpen: boolean
  isLocked: (key: string) => boolean
  onClose: () => void
  onQuickCreateRule?: (supplier: SupplierRecord, item: CatalogItem) => void
}

export function CatalogItemDetailPanel({
  item: selectedCatalogItem,
  supplier: detailSup,
  mappedLocalSku,
  catalogOpen,
  isLocked,
  onClose,
  onQuickCreateRule,
}: CatalogItemDetailPanelProps) {
  const [detailSellPrice, setDetailSellPrice] = React.useState<string>('')
  const [showRawFields, setShowRawFields] = React.useState(false)

  React.useEffect(() => {
    setShowRawFields(false)
    const costCny = resolveCostCny(
      selectedCatalogItem,
      selectedCatalogItem.delivery_profile ?? detailSup?.delivery_profile
    )
    const suggested =
      costCny !== null ? Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10) : null
    setDetailSellPrice(suggested !== null ? String(suggested) : '')
  }, [selectedCatalogItem, detailSup])

  const liveDetailQuery = useQuery({
    queryKey: ['supplier-product-detail', detailSup?.id, selectedCatalogItem.sku],
    enabled: Boolean(
      catalogOpen && detailSup?.id && detailSup?.capabilities?.price_lookup
    ),
    staleTime: 30_000,
    retry: false,
    queryFn: async () => {
      if (!detailSup) return null
      const res = await apiClient.getSupplierProduct(detailSup.id, selectedCatalogItem.sku)
      return res as unknown as CatalogItem
    },
  })

  const activeDetailItem = React.useMemo<CatalogItem>(() => {
    const live = liveDetailQuery.data
    if (!live) return selectedCatalogItem
    return {
      ...selectedCatalogItem,
      ...live,
      description: live.description || selectedCatalogItem.description,
      delivery_instructions:
        live.delivery_instructions || selectedCatalogItem.delivery_instructions,
      delivery_type: live.delivery_type || selectedCatalogItem.delivery_type,
      category: live.category || selectedCatalogItem.category,
      product_url: live.product_url || selectedCatalogItem.product_url,
      duration: live.duration || selectedCatalogItem.duration,
      region: live.region || selectedCatalogItem.region,
      warranty: live.warranty || selectedCatalogItem.warranty,
      required_params:
        live.required_params && live.required_params.length > 0
          ? live.required_params
          : selectedCatalogItem.required_params,
      raw:
        live.raw && Object.keys(live.raw).length > 0
          ? { ...(selectedCatalogItem.raw || {}), ...live.raw }
          : selectedCatalogItem.raw,
    }
  }, [selectedCatalogItem, liveDetailQuery.data])

  const profile = activeDetailItem.delivery_profile ?? detailSup?.delivery_profile
  const deliveryAnalysis = analyzeDeliveryMode(activeDetailItem, profile)
  const delTypeMeta = translateDeliveryType(activeDetailItem.delivery_type)
  const outOfStock = activeDetailItem.in_stock === false || activeDetailItem.stock === 0
  const costCny = resolveCostCny(activeDetailItem, profile)
  const suggestedPrice =
    costCny !== null ? Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10) : null
  const simSellPrice =
    detailSellPrice.trim() !== '' && Number.isFinite(Number(detailSellPrice))
      ? Math.max(0, Number(detailSellPrice))
      : suggestedPrice
  const xianyuFee =
    simSellPrice !== null ? Math.min(60, Math.round(simSellPrice * 0.006 * 100) / 100) : null
  const estProfit =
    costCny !== null && simSellPrice !== null && xianyuFee !== null
      ? Math.round((simSellPrice - xianyuFee - costCny) * 100) / 100
      : null
  const estMarginPct =
    estProfit !== null && simSellPrice !== null && simSellPrice > 0
      ? Math.round((estProfit / simSellPrice) * 1000) / 10
      : null
  const rawEntries = activeDetailItem.raw
    ? Object.entries(activeDetailItem.raw).filter(
        ([, v]) => v !== null && v !== undefined && String(v).trim() !== ''
      )
    : []

  return (
    <aside className="flex flex-1 lg:flex-none lg:w-[430px] xl:w-[460px] shrink-0 flex-col min-h-0 border-l bg-muted/10 overflow-hidden">
      {/* Detail Header */}
      <div className="shrink-0 border-b bg-background px-4 py-3 space-y-2">
        <div className="flex items-center justify-between gap-2">
          <button
            type="button"
            onClick={onClose}
            className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground lg:hidden cursor-pointer"
          >
            <ArrowLeft className="size-3.5" />
            返回商品列表
          </button>
          <span className="hidden lg:inline-flex items-center gap-1.5 text-xs font-semibold text-muted-foreground">
            <Package className="size-3.5 text-primary" />
            商品详情与发货说明
          </span>
          <div className="flex items-center gap-1">
            {detailSup?.capabilities?.price_lookup && (
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                title="刷新上游单品实时详情"
                disabled={liveDetailQuery.isFetching}
                onClick={() => void liveDetailQuery.refetch()}
              >
                <RefreshCw
                  className={cn('size-3.5', liveDetailQuery.isFetching && 'animate-spin')}
                />
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              title="关闭详情面板"
              onClick={onClose}
            >
              <X className="size-3.5" />
            </Button>
          </div>
        </div>

        <div className="flex items-start gap-2.5 min-w-0">
          {activeDetailItem.image_url && (
            <img
              src={activeDetailItem.image_url}
              alt=""
              className="size-11 shrink-0 rounded-lg border bg-muted object-cover"
              onError={(e) => {
                e.currentTarget.style.display = 'none'
              }}
            />
          )}
          <div className="min-w-0 flex-1 space-y-1">
            <h3 className="text-sm font-semibold leading-snug break-words">
              {activeDetailItem.name}
            </h3>
            <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
              <CopyableText
                value={activeDetailItem.sku}
                label="上游商品编号"
                truncateMaxWidth="max-w-[190px]"
                className="text-[11px] text-foreground"
              />
              {detailSup && (
                <Badge variant="secondary" className="text-[10px]">
                  {detailSup.name}
                </Badge>
              )}
              {activeDetailItem.product_url &&
                /^https?:\/\//i.test(activeDetailItem.product_url.trim()) && (
                  <a
                    href={activeDetailItem.product_url.trim()}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center gap-1 rounded-md border border-border bg-background px-1.5 py-0.5 text-[10px] font-medium text-primary hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  >
                    <ExternalLink className="size-3" />
                    查看官网商品页
                  </a>
                )}
              {liveDetailQuery.isFetching ? (
                <span className="inline-flex items-center gap-1 text-muted-foreground">
                  <Loader2 className="size-3 animate-spin" />
                  同步实时详情…
                </span>
              ) : liveDetailQuery.isError ? (
                <span
                  className="text-[10px] text-muted-foreground"
                  title={errorMessage(liveDetailQuery.error, '单品接口暂不可用，已展示目录快照')}
                >
                  目录快照
                </span>
              ) : null}
            </div>
          </div>
        </div>
      </div>

      {/* Detail Scrollable Body */}
      <div className="flex-1 min-h-0 overflow-y-auto p-4 space-y-4">
        {/* 1. Core Delivery Mechanism Card ("是怎么发货的") */}
        <div
          className={cn(
            'rounded-xl border p-3.5 space-y-2.5',
            deliveryAnalysis.tone === 'auto'
              ? 'border-emerald-500/35 bg-emerald-500/[0.06]'
              : deliveryAnalysis.tone === 'warning'
                ? 'border-amber-500/40 bg-amber-500/[0.07]'
                : 'border-border bg-card'
          )}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 text-xs font-semibold">
              {deliveryAnalysis.tone === 'auto' ? (
                <Zap className="size-3.5 text-emerald-600 dark:text-emerald-400" />
              ) : deliveryAnalysis.tone === 'warning' ? (
                <AlertTriangle className="size-3.5 text-amber-600 dark:text-amber-400" />
              ) : (
                <Truck className="size-3.5 text-primary" />
              )}
              <span>发货方式</span>
            </div>
            <StatusBadge
              tone={
                deliveryAnalysis.tone === 'auto'
                  ? 'success'
                  : deliveryAnalysis.tone === 'warning'
                    ? 'warning'
                    : 'neutral'
              }
              dot={deliveryAnalysis.tone !== 'manual'}
              label={deliveryAnalysis.badge}
              className="text-[10px]"
            />
          </div>

          <div className="text-xs font-medium text-foreground">{deliveryAnalysis.headline}</div>
          <p className="text-[11px] leading-relaxed text-muted-foreground">
            {deliveryAnalysis.summary}
          </p>

          {delTypeMeta && (
            <div className="rounded-lg border bg-background/80 px-2.5 py-2 text-[11px] space-y-0.5">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium text-foreground">
                  上游发货类型：{delTypeMeta.label}
                </span>
                {activeDetailItem.delivery_type && (
                  <code className="rounded bg-muted px-1 py-0.5 font-mono text-[10px] text-muted-foreground">
                    {activeDetailItem.delivery_type}
                  </code>
                )}
              </div>
              <div className="text-muted-foreground">{delTypeMeta.detail}</div>
            </div>
          )}

          {(activeDetailItem.requires_email ||
            (activeDetailItem.required_params && activeDetailItem.required_params.length > 0)) && (
            <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
              <span className="inline-flex items-center gap-1 text-[11px] font-medium text-amber-700 dark:text-amber-400">
                <Mail className="size-3" />
                所需买家参数：
              </span>
              {activeDetailItem.requires_email && (
                <Badge variant="warning" className="text-[10px]">
                  买家邮箱 (email)
                </Badge>
              )}
              {(activeDetailItem.required_params ?? []).map((param) => (
                <Badge key={param} variant="outline" className="text-[10px] font-mono">
                  {param}
                </Badge>
              ))}
            </div>
          )}
        </div>

        {/* 2. Price, Stock & Interactive Margin Simulator */}
        <div className="rounded-xl border bg-background p-3 space-y-2.5 text-xs">
          <div className="grid grid-cols-3 gap-2">
            <div>
              <div className="text-[11px] text-muted-foreground">上游成本</div>
              <div className="mt-1 font-semibold tabular-nums">
                {costCny !== null ? formatPrice(costCny) : '—'}
              </div>
              {activeDetailItem.price !== null &&
                activeDetailItem.price !== undefined &&
                activeDetailItem.currency &&
                activeDetailItem.currency !== 'CNY' && (
                  <div className="text-[10px] text-muted-foreground tabular-nums">
                    {formatCurrency(activeDetailItem.price, activeDetailItem.currency)}
                  </div>
                )}
            </div>
            <div>
              <div className="text-[11px] text-muted-foreground">上游库存</div>
              <div className="mt-1">
                {outOfStock ? (
                  <StatusBadge tone="danger" label="缺货" dot className="text-[10px]" />
                ) : activeDetailItem.stock !== null && activeDetailItem.stock !== undefined ? (
                  <span className="font-semibold text-emerald-700 dark:text-emerald-400 tabular-nums">
                    {activeDetailItem.stock} 件
                  </span>
                ) : (
                  <span className="font-semibold text-emerald-700 dark:text-emerald-400">有货</span>
                )}
              </div>
            </div>
            <div>
              <div className="text-[11px] text-muted-foreground">预计单笔净利</div>
              <div
                className={cn(
                  'mt-1 font-semibold tabular-nums',
                  estProfit !== null && estProfit < 0
                    ? 'text-destructive'
                    : 'text-emerald-700 dark:text-emerald-400'
                )}
              >
                {estProfit !== null
                  ? `${estProfit >= 0 ? '+' : ''}${formatPrice(estProfit)}`
                  : '—'}
              </div>
              {estMarginPct !== null && (
                <div className="text-[10px] text-muted-foreground tabular-nums">
                  净利率 {estMarginPct}%
                </div>
              )}
            </div>
          </div>
          {costCny !== null && (
            <div className="flex items-center justify-between gap-2 border-t pt-2">
              <label
                htmlFor="detail-sim-price"
                className="text-[11px] text-muted-foreground shrink-0"
              >
                试算闲鱼售价 ¥
              </label>
              <div className="flex items-center gap-1.5">
                <Input
                  id="detail-sim-price"
                  type="number"
                  step="0.5"
                  min="0"
                  value={detailSellPrice}
                  onChange={(e) => setDetailSellPrice(e.target.value)}
                  className="h-7 w-24 text-right font-mono text-xs"
                />
                {xianyuFee !== null && (
                  <span className="text-[10px] text-muted-foreground tabular-nums shrink-0">
                    服务费 {formatPrice(xianyuFee)}
                  </span>
                )}
              </div>
            </div>
          )}
        </div>

        {/* 3. xyhub Automated Fulfillment Flow Breakdown */}
        <div className="rounded-xl border bg-background p-3.5 space-y-2.5">
          <div className="flex items-center gap-1.5 text-xs font-semibold">
            <ShieldCheck className="size-3.5 text-primary" />
            <span>本系统履约执行流程</span>
          </div>
          <ol className="space-y-2 text-[11px]">
            <li className="flex items-start gap-2">
              <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                1
              </span>
              <div className="min-w-0">
                <span className="font-medium text-foreground">买家付款命中规则：</span>
                <span className="text-muted-foreground">
                  {mappedLocalSku
                    ? `已绑定本地发货规则「${mappedLocalSku}」`
                    : '尚未绑定本地规则，点击下方「一键建发货规则」即可启用'}
                </span>
              </div>
            </li>
            <li className="flex items-start gap-2">
              <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                2
              </span>
              <div className="min-w-0">
                <span className="font-medium text-foreground">下单前风控熔断：</span>
                <span className="text-muted-foreground">
                  {profile?.supports_price_lookup
                    ? '实时查价与库存校验（缺货/涨价倒挂自动拦截，不扣余额）'
                    : '当前货源未配置单品实时查价，按规则成本上限保护'}
                </span>
              </div>
            </li>
            <li className="flex items-start gap-2">
              <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                3
              </span>
              <div className="min-w-0">
                <span className="font-medium text-foreground">上游 API 下单取货：</span>
                <span className="text-muted-foreground">
                  {profile?.has_order_api ? (
                    <>
                      调用{' '}
                      <code className="rounded bg-muted px-1 font-mono text-[10px]">
                        {profile.order_method || 'POST'} {profile.order_path}
                      </code>
                      {profile.content_path ? (
                        <>
                          ，提取字段{' '}
                          <code className="rounded bg-muted px-1 font-mono text-[10px]">
                            {profile.content_path}
                          </code>
                        </>
                      ) : null}
                      {profile.content_multi_path ? (
                        <>
                          （多件提取{' '}
                          <code className="rounded bg-muted px-1 font-mono text-[10px]">
                            {profile.content_multi_path}
                          </code>
                          ）
                        </>
                      ) : null}
                      {profile.supports_order_lookup ? '，支持订单回查防丢单' : ''}
                    </>
                  ) : (
                    '未配置上游下单路径，需手动发货或配置 order.path'
                  )}
                </span>
              </div>
            </li>
            <li className="flex items-start gap-2">
              <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                4
              </span>
              <div className="min-w-0">
                <span className="font-medium text-foreground">自动交付买家：</span>
                <span className="text-muted-foreground">
                  按话术模板将卡密/账号发送至闲鱼站内聊天，并自动触发虚拟发货确认。
                </span>
              </div>
            </li>
          </ol>
        </div>

        {/* 4. Upstream Delivery Instructions & Description */}
        {activeDetailItem.delivery_instructions && (
          <div className="rounded-xl border border-sky-500/30 bg-sky-500/[0.05] p-3.5 space-y-1.5">
            <div className="flex items-center gap-1.5 text-xs font-semibold text-sky-800 dark:text-sky-300">
              <FileText className="size-3.5" />
              <span>上游发货 / 激活说明</span>
            </div>
            <div className="whitespace-pre-wrap break-words text-xs leading-relaxed text-foreground/90">
              {activeDetailItem.delivery_instructions}
            </div>
          </div>
        )}

        {activeDetailItem.description && (
          <div className="rounded-xl border bg-background p-3.5 space-y-1.5">
            <div className="text-xs font-semibold">上游商品描述</div>
            <div className="whitespace-pre-wrap break-words text-xs leading-relaxed text-muted-foreground">
              {activeDetailItem.description}
            </div>
          </div>
        )}

        {/* 5. Structured Attributes */}
        {(activeDetailItem.category ||
          activeDetailItem.duration ||
          activeDetailItem.region ||
          activeDetailItem.warranty) && (
          <div className="flex flex-wrap gap-1.5">
            {activeDetailItem.category && (
              <Badge variant="outline" className="text-[11px]">
                分类：{activeDetailItem.category}
              </Badge>
            )}
            {activeDetailItem.duration && (
              <Badge variant="outline" className="text-[11px]">
                时长：{activeDetailItem.duration}
              </Badge>
            )}
            {activeDetailItem.region && (
              <Badge variant="outline" className="text-[11px]">
                区域：{activeDetailItem.region}
              </Badge>
            )}
            {activeDetailItem.warranty && (
              <Badge variant="outline" className="text-[11px]">
                质保：{activeDetailItem.warranty}
              </Badge>
            )}
          </div>
        )}

        {/* 6. Collapsible Raw Upstream Fields */}
        {rawEntries.length > 0 && (
          <div className="rounded-xl border bg-background overflow-hidden">
            <button
              type="button"
              onClick={() => setShowRawFields((v) => !v)}
              className="flex w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/40 cursor-pointer"
            >
              <span>上游接口返回全部字段 ({rawEntries.length})</span>
              {showRawFields ? (
                <ChevronDown className="size-3.5 text-muted-foreground" />
              ) : (
                <ChevronRight className="size-3.5 text-muted-foreground" />
              )}
            </button>
            {showRawFields && (
              <>
                <Separator />
                <div className="divide-y text-[11px]">
                  {rawEntries.map(([k, v]) => (
                    <div key={k} className="grid grid-cols-3 gap-2 px-3.5 py-2">
                      <span className="truncate font-mono text-muted-foreground" title={k}>
                        {k}
                      </span>
                      <span className="col-span-2 whitespace-pre-wrap break-all font-mono text-foreground">
                        {formatRawValue(v)}
                      </span>
                    </div>
                  ))}
                </div>
              </>
            )}
          </div>
        )}
      </div>

      {/* Detail Sticky Footer */}
      <div className="shrink-0 flex items-center gap-2 border-t bg-background px-4 py-3">
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            void copyToClipboard(activeDetailItem.sku).then((ok) => {
              if (ok) toast.success(`已复制 SKU：${activeDetailItem.sku}`)
              else toast.error('复制失败')
            })
          }}
        >
          <Copy className="size-3.5" />
          复制 SKU
        </Button>
        {onQuickCreateRule && detailSup && (
          <Button
            type="button"
            size="sm"
            className="flex-1"
            disabled={isLocked(`sup:quickrule:${detailSup.id}:${activeDetailItem.sku}`)}
            onClick={() => onQuickCreateRule(detailSup, activeDetailItem)}
          >
            <Plus className="size-3.5" />
            {mappedLocalSku ? '再建一条发货规则' : '一键建发货规则'}
          </Button>
        )}
      </div>
    </aside>
  )
}
