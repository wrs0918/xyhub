import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Clock,
  DollarSign,
  MessageCircle,
  PackageCheck,
  Scale,
  Send,
  Star,
  Truck,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatDateTime, formatPrice, getChannelMeta } from '@/lib/utils'
import type { OrderActionResponse, OrderRecord } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Separator } from '@/components/ui/separator'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { EvidencePackDialog } from './EvidencePackDialog'

export type OrderTab =
  | 'all'
  | 'pending_pay'
  | 'pending_ship'
  | 'shipped'
  | 'pending_rate'
  | 'refund'
  | 'completed'
  | 'closed'

export type OrderStatusCategory = Exclude<OrderTab, 'all'> | 'other'

export type StatusBadgeVariant =
  | 'default'
  | 'secondary'
  | 'destructive'
  | 'success'
  | 'warning'
  | 'info'
  | 'outline'

export interface OpenChatTarget {
  accountId: number
  conversationId?: string
  buyerId?: string
  orderNo?: string
  itemId?: string
}

export function classifyOrderTab(status: string): OrderStatusCategory {
  const s = (status || '').trim().toLowerCase()
  if (/refund|dispute|after_sale|aftersale|退款|退货|售后/.test(s)) {
    return 'refund'
  }
  if (
    ['shipped', 'delivered', '已发货', '待收货', '卖家已发货', '等待买家确认收货'].includes(
      s
    )
  ) {
    return 'shipped'
  }
  if (
    [
      'paid',
      'pending_ship',
      'wait_ship',
      'to_ship',
      'wait_seller_send',
      '待发货',
      '已付款',
      '买家已付款',
      '等待卖家发货',
    ].includes(s)
  ) {
    return 'pending_ship'
  }
  if (['pending_rate', 'wait_rate', 'to_rate', '待评价'].includes(s)) {
    return 'pending_rate'
  }
  if (
    ['completed', 'success', 'finished', 'trade_success', 'done', '已完成', '交易成功'].includes(
      s
    )
  ) {
    return 'completed'
  }
  if (
    ['closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭'].includes(
      s
    )
  ) {
    return 'closed'
  }
  if (['pending_pay', 'unpaid', 'pending_payment', '待付款'].includes(s)) {
    return 'pending_pay'
  }
  return 'other'
}

export function classifyOrderForTab(
  order: Pick<OrderRecord, 'status' | 'rated_at' | 'channel'>
): OrderStatusCategory {
  const s = (order.status || '').trim().toLowerCase()
  if (['pending_rate', 'wait_rate', 'to_rate', '待评价'].includes(s)) {
    return 'pending_rate'
  }
  return classifyOrderTab(order.status)
}

export function formatOrderStatusLabel(status: string): string {
  const s = (status || '').trim().toLowerCase()
  if (s === 'refunded' || s === '已退款') return '已退款'
  if (
    s === 'refunding' ||
    /refund|dispute|after_sale|aftersale|退款|退货|售后/.test(s)
  ) {
    return '退款中'
  }
  const tab = classifyOrderTab(status)
  switch (tab) {
    case 'pending_pay':
      return '待付款'
    case 'pending_ship':
      return '待发货'
    case 'shipped':
      return '待收货 / 已发货'
    case 'pending_rate':
      return '待评价'
    case 'completed':
      return '已完成'
    case 'closed':
      return '已关闭'
    default:
      return status || '未知状态'
  }
}

export function getOrderStatusBadgeVariant(status: string): StatusBadgeVariant {
  const tab = classifyOrderTab(status)
  switch (tab) {
    case 'pending_ship':
      return 'warning'
    case 'shipped':
      return 'info'
    case 'pending_rate':
      return 'warning'
    case 'completed':
      return 'success'
    case 'refund':
      return 'destructive'
    case 'closed':
      return 'secondary'
    case 'pending_pay':
      return 'outline'
    default:
      return 'secondary'
  }
}

export function getFulfillmentStatusMeta(
  order: Pick<OrderRecord, 'status' | 'fulfillment_status'>
): { label: string; variant: StatusBadgeVariant } {
  const fs = (order.fulfillment_status || 'pending').trim().toLowerCase()
  const tab = classifyOrderTab(order.status)
  if (fs === 'pending' && (tab === 'shipped' || tab === 'completed' || tab === 'pending_rate')) {
    return { label: '手动已发货', variant: 'secondary' }
  }
  if (fs === 'delivered' || fs === 'success') {
    return { label: '自动已交付', variant: 'success' }
  }
  if (fs === 'failed') {
    return { label: '履约失败', variant: 'destructive' }
  }
  if (fs === 'processing') {
    return { label: '处理中', variant: 'info' }
  }
  if (fs === 'pending') {
    return { label: '待履约', variant: 'warning' }
  }
  return { label: order.fulfillment_status || '待履约', variant: 'outline' }
}

export interface OrderDrawerProps {
  order: OrderRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
  onOpenChat?: (target: OpenChatTarget) => void
}

export function OrderDrawer({
  order,
  open,
  onOpenChange,
  onOpenChat,
}: OrderDrawerProps) {
  const queryClient = useQueryClient()
  const [dryRunResult, setDryRunResult] = useState<OrderActionResponse | null>(null)
  const [evidenceOpen, setEvidenceOpen] = useState(false)
  const [costInput, setCostInput] = useState('')
  const [costCurrency, setCostCurrency] = useState<'USD' | 'CNY'>('USD')
  const [upstreamOrderIdInput, setUpstreamOrderIdInput] = useState('')
  const [savedCostCny, setSavedCostCny] = useState<number | null>(null)

  useEffect(() => {
    setSavedCostCny(order?.cost_cny ?? null)
    setCostInput(order?.cost_cny != null && order.cost_cny > 0 ? String(order.cost_cny) : '')
    setCostCurrency(order?.cost_cny != null && order.cost_cny > 0 ? 'CNY' : 'USD')
    setUpstreamOrderIdInput(order?.upstream_order_id ?? '')
  }, [order?.id, order?.cost_cny, order?.upstream_order_id])

  const invalidateOrders = () => {
    void queryClient.invalidateQueries({ queryKey: ['orders'] })
    void queryClient.invalidateQueries({ queryKey: ['analytics-profit'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }

  const costMutation = useMutation({
    mutationFn: ({
      id,
      cost,
      currency,
      upstream_order_id,
    }: {
      id: number
      cost: number
      currency: 'USD' | 'CNY'
      upstream_order_id?: string
    }) =>
      apiClient.updateOrderCost(id, {
        cost,
        currency,
        ...(upstream_order_id ? { upstream_order_id } : {}),
      }),
    onSuccess: (res) => {
      setSavedCostCny(res.cost_cny)
      invalidateOrders()
      toast.success(
        `已保存上游成本：${formatPrice(res.cost_cny)}${res.currency === 'USD' ? ` ($${res.cost} × ${res.fx_rate})` : ''}`
      )
    },
    onError: (err) => toast.error(errorMessage(err, '保存上游成本失败')),
  })

  const fulfillMutation = useMutation({
    mutationFn: ({
      id,
      dry_run,
      force_retry,
    }: {
      id: number
      dry_run: boolean
      force_retry?: boolean
    }) => apiClient.fulfillOrder(id, { dry_run, force_retry }),
    onSuccess: (res, vars) => {
      if (vars.dry_run) {
        setDryRunResult(res)
        toast.info('已生成发货试运行预览')
      } else {
        setDryRunResult(res)
        invalidateOrders()
        toast.success(res.message || '订单履约已执行')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '执行订单履约失败')),
  })

  const shipMutation = useMutation({
    mutationFn: ({ id, dry_run }: { id: number; dry_run: boolean }) =>
      apiClient.shipOrder(id, dry_run),
    onSuccess: (res, vars) => {
      setDryRunResult(res)
      if (!vars.dry_run) {
        invalidateOrders()
        toast.success(res.message || '已标记平台发货')
      } else {
        toast.info('已生成发货确认试运行结果')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '标记发货失败')),
  })

  const rateMutation = useMutation({
    mutationFn: (id: number) => apiClient.rateOrder(id),
    onSuccess: (res) => {
      invalidateOrders()
      toast.success(res.message || '已评价买家')
    },
    onError: (err) => toast.error(errorMessage(err, '评价买家失败')),
  })

  const amount = order ? (order.amount_cny ?? order.amount ?? 0) : 0
  const channelKey = (order?.channel || 'xianyu').toLowerCase()
  const channelName = getChannelMeta(order?.channel).label
  const statusCategory = order ? classifyOrderTab(order.status) : 'other'
  const statusLower = (order?.status || '').trim().toLowerCase()
  const isShipped = statusCategory === 'shipped'
  const isPendingRate = statusCategory === 'pending_rate'
  const isCompleted = statusCategory === 'completed'
  const isClosed = statusCategory === 'closed'
  const isRefunded = statusLower === 'refunded' || statusLower === '已退款'
  const isRefunding = statusCategory === 'refund'
  const isShipDisabled =
    shipMutation.isPending || isShipped || isPendingRate || isCompleted || isClosed || isRefunded
  const isFulfillDisabled =
    fulfillMutation.isPending || isClosed || isRefunded
  const canRate = Boolean(
    order &&
      (isCompleted || isPendingRate) &&
      !order.rated_at &&
      channelKey === 'xianyu'
  )
  const fulfillmentMeta = order ? getFulfillmentStatusMeta(order) : null
  const canOpenChat = Boolean(
    order && (order.conversation_id || order.buyer_id) && onOpenChat
  )

  return (
    <>
      <Sheet
        open={open}
        onOpenChange={(next) => {
          if (!next) setDryRunResult(null)
          onOpenChange(next)
        }}
      >
        <SheetContent className="sm:max-w-lg overflow-y-auto">
          <SheetHeader>
            <div className="flex items-center gap-2 flex-wrap">
              <SheetTitle className="text-base">订单详情</SheetTitle>
              <Badge variant="outline">{channelName}</Badge>
              {isRefunding && <Badge variant="destructive">退款/纠纷中</Badge>}
            </div>
            <SheetDescription className="font-mono text-xs">
              {order?.order_no}
            </SheetDescription>
          </SheetHeader>

          {order && (
            <div className="space-y-5 px-4 pb-6">
              {/* Item & Amount Summary */}
              <div className="rounded-lg border bg-muted/30 p-3.5 space-y-2">
                <div className="text-sm font-semibold leading-snug">
                  {order.item_title}
                </div>
                {(order.sku_spec || order.quantity > 1) && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {order.sku_spec && (
                      <Badge variant="info" className="text-[11px]">
                        规格：{order.sku_spec}
                      </Badge>
                    )}
                    {order.quantity > 1 && (
                      <Badge variant="warning" className="font-mono text-[11px] font-semibold">
                        多件连发 × {order.quantity}
                      </Badge>
                    )}
                  </div>
                )}
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>
                    数量 × {order.quantity} · 买家 {order.buyer_nick || order.buyer_id}
                  </span>
                  <span className="text-base font-bold text-primary tabular-nums">
                    {formatPrice(amount)}
                  </span>
                </div>
              </div>

              {/* Order Timeline */}
              <div className="space-y-2.5">
                <h4 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                  订单时间线
                </h4>
                <div className="space-y-2 rounded-lg border p-3 text-xs">
                  {order.order_created_at && (
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                        <Clock className="size-3.5" />
                        下单时间
                      </span>
                      <span className="font-mono">{formatDateTime(order.order_created_at)}</span>
                    </div>
                  )}
                  <div className="flex items-center justify-between">
                    <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                      <Clock className="size-3.5" />
                      付款时间
                    </span>
                    <span className="font-mono">{formatDateTime(order.paid_at)}</span>
                  </div>
                  <div className="flex items-center justify-between">
                    <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                      <Truck className="size-3.5" />
                      发货时间
                    </span>
                    <span className="font-mono">{formatDateTime(order.shipped_at)}</span>
                  </div>
                  {order.completed_at && (
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                        <CheckCircle2 className="size-3.5" />
                        完成时间
                      </span>
                      <span className="font-mono">{formatDateTime(order.completed_at)}</span>
                    </div>
                  )}
                  {order.rated_at && (
                    <div className="flex items-center justify-between">
                      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                        <Star className="size-3.5" />
                        评价时间
                      </span>
                      <span className="font-mono">{formatDateTime(order.rated_at)}</span>
                    </div>
                  )}
                  <div className="flex items-center justify-between">
                    <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                      <CheckCircle2 className="size-3.5" />
                      订单状态
                    </span>
                    <Badge variant={getOrderStatusBadgeVariant(order.status)}>
                      {formatOrderStatusLabel(order.status)}
                    </Badge>
                  </div>
                </div>
              </div>

              {/* Fulfillment Record */}
              <div className="space-y-2.5">
                <h4 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                  履约与发货记录
                </h4>
                <div className="space-y-2 rounded-lg border p-3 text-xs">
                  <div className="flex items-center justify-between">
                    <span className="text-muted-foreground">履约状态</span>
                    <Badge variant={fulfillmentMeta?.variant ?? 'warning'}>
                      {fulfillmentMeta?.label ?? '待履约'}
                    </Badge>
                  </div>
                  {order.fulfillment_mode && (
                    <div className="flex items-center justify-between">
                      <span className="text-muted-foreground">履约方式</span>
                      <span className="font-mono">{order.fulfillment_mode}</span>
                    </div>
                  )}
                  {order.delivered_preview && (
                    <div className="space-y-1 pt-1">
                      <div className="text-muted-foreground">已发内容摘要（脱敏）</div>
                      <div className="rounded bg-muted p-2 font-mono text-[11px] break-all">
                        {order.delivered_preview}
                      </div>
                    </div>
                  )}
                  {order.fulfillment_error && (
                    <div className="rounded border border-destructive/30 bg-destructive/5 p-2 text-destructive">
                      错误：{order.fulfillment_error}
                    </div>
                  )}
                </div>
              </div>

              {/* Upstream Cost Reconciliation */}
              <div className="space-y-2.5">
                <div className="flex items-center justify-between">
                  <h4 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                    上游采购成本
                  </h4>
                  <span className="text-xs font-semibold tabular-nums">
                    {savedCostCny != null && savedCostCny > 0
                      ? formatPrice(savedCostCny)
                      : '未记录 (¥0)'}
                  </span>
                </div>
                <div className="space-y-2 rounded-lg border p-3 text-xs">
                  <div className="flex items-center gap-2">
                    <Select
                      value={costCurrency}
                      onValueChange={(v) => setCostCurrency(v as 'USD' | 'CNY')}
                    >
                      <SelectTrigger className="w-[84px] h-8 text-xs">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="USD">USD $</SelectItem>
                        <SelectItem value="CNY">CNY ¥</SelectItem>
                      </SelectContent>
                    </Select>
                    <Input
                      type="number"
                      step="0.01"
                      min="0"
                      value={costInput}
                      onChange={(e) => setCostInput(e.target.value)}
                      placeholder={costCurrency === 'USD' ? '如 0.95' : '如 6.89'}
                      className="h-8 text-xs font-mono"
                    />
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-8 shrink-0 text-xs"
                      disabled={costMutation.isPending}
                      onClick={() => {
                        const val = Number(costInput)
                        if (!Number.isFinite(val) || val < 0 || costInput.trim() === '') {
                          toast.error('请输入有效的成本金额')
                          return
                        }
                        costMutation.mutate({
                          id: order.id,
                          cost: val,
                          currency: costCurrency,
                          upstream_order_id: upstreamOrderIdInput.trim() || undefined,
                        })
                      }}
                    >
                      <DollarSign className="size-3.5" />
                      {costMutation.isPending ? '保存中…' : '保存成本'}
                    </Button>
                  </div>
                  <Input
                    value={upstreamOrderIdInput}
                    onChange={(e) => setUpstreamOrderIdInput(e.target.value)}
                    placeholder="上游单号（可选，如 Prodseller 订单号）"
                    className="h-8 text-xs font-mono"
                  />
                </div>
              </div>

              {/* Action Buttons */}
              <div className="space-y-2.5">
                <h4 className="text-xs font-semibold uppercase tracking-wider text-muted-foreground">
                  履约与售后操作
                </h4>
                <div className="grid grid-cols-2 gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={fulfillMutation.isPending}
                    onClick={() =>
                      fulfillMutation.mutate({ id: order.id, dry_run: true })
                    }
                  >
                    <PackageCheck className="size-3.5" />
                    试运行履约预览
                  </Button>
                  <Button
                    type="button"
                    variant={isShipped ? 'outline' : 'default'}
                    size="sm"
                    disabled={isFulfillDisabled}
                    onClick={() =>
                      fulfillMutation.mutate({
                        id: order.id,
                        dry_run: false,
                        force_retry: order.fulfillment_status === 'failed' || isShipped,
                      })
                    }
                  >
                    <Send className="size-3.5" />
                    {isShipped
                      ? '补发/重发卡密'
                      : order.fulfillment_status === 'failed'
                        ? '重试发货'
                        : '立即履约发货'}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    disabled={isShipDisabled}
                    onClick={() =>
                      shipMutation.mutate({ id: order.id, dry_run: false })
                    }
                  >
                    <Truck className="size-3.5" />
                    {isShipped || isCompleted || isPendingRate ? '平台已发货' : '仅标记平台发货'}
                  </Button>
                  {canRate && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={rateMutation.isPending}
                      onClick={() => rateMutation.mutate(order.id)}
                    >
                      <Star className="size-3.5" />
                      {rateMutation.isPending ? '评价中…' : '评价买家'}
                    </Button>
                  )}
                  {canOpenChat && onOpenChat && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        onOpenChat({
                          accountId: order.account_id,
                          conversationId: order.conversation_id || undefined,
                          buyerId: order.buyer_id || undefined,
                          orderNo: order.order_no || undefined,
                          itemId: order.platform_item_id || undefined,
                        })
                        onOpenChange(false)
                      }}
                    >
                      <MessageCircle className="size-3.5" />
                      打开买家会话
                    </Button>
                  )}
                </div>

                <Separator className="my-2" />

                {/* 1-Click Xianyu Small-Court Dispute Evidence Pack */}
                <Button
                  type="button"
                  variant={isRefunding ? 'destructive' : 'outline'}
                  className="w-full"
                  onClick={() => setEvidenceOpen(true)}
                >
                  <Scale className="size-4" />
                  一键生成闲鱼小法庭维权证据包
                </Button>
              </div>

              {/* Dry-run / Action Result Preview */}
              {dryRunResult && (
                <div className="rounded-lg border border-sky-500/30 bg-sky-500/5 p-3 text-xs space-y-2">
                  <div className="flex items-center justify-between font-semibold">
                    <span>{dryRunResult.dry_run ? '试运行预览' : '执行结果'}</span>
                    <Badge variant={dryRunResult.ok ? 'success' : 'destructive'}>
                      {dryRunResult.ok ? '成功' : '异常'}
                    </Badge>
                  </div>
                  <p className="text-muted-foreground">{dryRunResult.message}</p>
                  {dryRunResult.preview && (
                    <pre className="max-h-40 overflow-auto rounded bg-background/80 p-2 font-mono text-[11px]">
                      {JSON.stringify(dryRunResult.preview, null, 2)}
                    </pre>
                  )}
                </div>
              )}
            </div>
          )}
        </SheetContent>
      </Sheet>

      <EvidencePackDialog
        orderId={order?.id ?? null}
        orderNo={order?.order_no}
        open={evidenceOpen}
        onOpenChange={setEvidenceOpen}
      />
    </>
  )
}
