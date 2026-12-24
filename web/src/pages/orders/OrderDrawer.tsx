import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Check,
  ChevronDown,
  ChevronRight,
  Eye,
  EyeOff,
  Loader2,
  Lock,
  MessageCircle,
  MessageSquareHeart,
  RefreshCw,
  Scale,
  Send,
  ShieldAlert,
  Star,
  Unlock,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { useNavigate } from 'react-router-dom'
import { apiClient } from '@/lib/api'
import { useActionLock } from '@/hooks/useActionLock'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { CopyableText, CopyButton } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { getOrderStatusToneMeta } from '@/lib/status-tokens'
import {
  ForceFulfillConfirmDialog,
  isAlreadyFulfilledOrder,
} from '@/components/common/ForceFulfillConfirmDialog'
import {
  cn,
  errorMessage,
  formatDateTime,
  formatPrice,
  getChannelMeta,
} from '@/lib/utils'
import type {
  OrderActionResponse,
  OrderOperationLogEntry,
  OrderRecord,
} from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { EvidencePackDialog } from './EvidencePackDialog'
import {
  classifyOrderTab,
  diagnoseOrderError,
  getFulfillmentStatusMeta,
  type ErrorCategoryDiagnosis,
  type OpenChatTarget,
} from './orderHelpers'
import { OrderNudgeDialog } from './OrderNudgeDialog'
import { OrderDiagnosisPanel } from './OrderDiagnosisPanel'
import { OrderLogsTimeline } from './OrderLogsTimeline'
import { OrderAdvancedPanel } from './OrderAdvancedPanel'

export {
  classifyOrderForTab,
  classifyOrderTab,
  compareOrdersAbnormalFirst,
  diagnoseOrderError,
  formatFulfillmentErrorPlain,
  formatOrderStatusLabel,
  getConciseErrorTag,
  getFulfillmentStatusMeta,
  getOrderPriorityMeta,
  getOrderStatusBadgeVariant,
  type ErrorCategoryDiagnosis,
  type FulfillmentStatusMeta,
  type OpenChatTarget,
  type OrderPriorityMeta,
  type OrderStatusCategory,
  type OrderTab,
  type StatusBadgeVariant,
} from './orderHelpers'
export { OrderNudgeDialog, type OrderNudgeDialogProps } from './OrderNudgeDialog'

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
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [dryRunResult, setDryRunResult] = useState<OrderActionResponse | null>(null)
  const [evidenceOpen, setEvidenceOpen] = useState(false)
  const [nudgeOpen, setNudgeOpen] = useState(false)
  const [forceConfirmOpen, setForceConfirmOpen] = useState(false)
  const [showAdvancedOps, setShowAdvancedOps] = useState(false)
  const [showTechDetails, setShowTechDetails] = useState(false)
  const [showDiagRaw, setShowDiagRaw] = useState(false)
  const [previewRevealed, setPreviewRevealed] = useState(false)
  const [expandedLogIds, setExpandedLogIds] = useState<Record<number, boolean>>({})
  const [costInput, setCostInput] = useState('')
  const [costCurrency, setCostCurrency] = useState<'USD' | 'CNY'>('USD')
  const [upstreamOrderIdInput, setUpstreamOrderIdInput] = useState('')
  const [savedCostCny, setSavedCostCny] = useState<number | null>(null)

  useEffect(() => {
    setDryRunResult(null)
    setShowAdvancedOps(false)
    setShowTechDetails(false)
    setShowDiagRaw(false)
    setForceConfirmOpen(false)
    setPreviewRevealed(false)
    setExpandedLogIds({})
  }, [order?.id])

  useEffect(() => {
    setSavedCostCny(order?.cost_cny ?? null)
    setCostInput(order?.cost_cny != null && order.cost_cny > 0 ? String(order.cost_cny) : '')
    setCostCurrency(order?.cost_cny != null && order.cost_cny > 0 ? 'CNY' : 'USD')
    setUpstreamOrderIdInput(order?.upstream_order_id ?? '')
  }, [order?.id, order?.cost_cny, order?.upstream_order_id])

  const orderLogsQuery = useQuery({
    queryKey: ['order-logs', order?.id],
    queryFn: () => apiClient.getOrderLogs(order!.id),
    enabled: open && Boolean(order?.id),
  })

  const logs: OrderOperationLogEntry[] = orderLogsQuery.data?.logs ?? []

  const invalidateOrdersAndLogs = (oid?: number) => {
    void queryClient.invalidateQueries({ queryKey: ['orders'] })
    void queryClient.invalidateQueries({ queryKey: ['orders-for-chat'] })
    void queryClient.invalidateQueries({ queryKey: ['orders-refunding-preview'] })
    void queryClient.invalidateQueries({ queryKey: ['analytics-profit'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    const targetId = oid ?? order?.id
    if (targetId) {
      void queryClient.invalidateQueries({ queryKey: ['order-logs', targetId] })
    }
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
      invalidateOrdersAndLogs(res.order_id)
      toast.success(
        `已记录进货成本：${formatPrice(res.cost_cny)}${
          res.currency === 'USD' ? ` ($${res.cost} × ${res.fx_rate})` : ''
        }`
      )
    },
    onError: (err) => toast.error(errorMessage(err, '保存进货成本失败')),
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
      setDryRunResult(res)
      if (vars.dry_run) {
        toast.info('已生成模拟发货预览（未实际发送）')
      } else {
        invalidateOrdersAndLogs(vars.id)
        void queryClient.invalidateQueries({ queryKey: ['inventory'] })
        void queryClient.invalidateQueries({ queryKey: ['products'] })
        toast.success(res.message || '已完成自动发货并标记平台状态')
      }
    },
    onError: (err, vars) => {
      if (vars?.id) {
        void queryClient.invalidateQueries({ queryKey: ['order-logs', vars.id] })
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
      }
      toast.error(errorMessage(err, '发货或补发执行失败'))
    },
  })

  const shipMutation = useMutation({
    mutationFn: ({ id, dry_run }: { id: number; dry_run: boolean }) =>
      apiClient.shipOrder(id, dry_run),
    onSuccess: (res, vars) => {
      setDryRunResult(res)
      if (!vars.dry_run) {
        invalidateOrdersAndLogs(vars.id)
        toast.success(res.message || '已在平台标记发货状态')
      } else {
        toast.info('已生成标记发货试运行结果')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '标记发货失败')),
  })

  const rateMutation = useMutation({
    mutationFn: (id: number) => apiClient.rateOrder(id),
    onSuccess: (res, id) => {
      invalidateOrdersAndLogs(id)
      toast.success(res.message || '已回评买家')
    },
    onError: (err) => toast.error(errorMessage(err, '回评失败')),
  })

  const flowerMutation = useMutation({
    mutationFn: (id: number) => apiClient.requireOrderFlower(id),
    onSuccess: (res) => {
      toast.success(res.message || '已发送求小红花卡片')
    },
    onError: (err) => toast.error(errorMessage(err, '求小红花失败')),
  })

  const adjustPriceMutation = useMutation({
    mutationFn: ({ id, price }: { id: number; price: number }) =>
      apiClient.adjustOrderPrice(id, price),
    onSuccess: (res, vars) => {
      invalidateOrdersAndLogs(vars.id)
      toast.success(res.message || `已改价为 ¥${res.amount.toFixed(2)}`)
    },
    onError: (err) => toast.error(errorMessage(err, '改价失败')),
  })

  const releaseStockMutation = useMutation({
    mutationFn: (id: number) => apiClient.releaseOrderStock(id),
    onSuccess: (res, id) => {
      invalidateOrdersAndLogs(id)
      void queryClient.invalidateQueries({ queryKey: ['inventory'] })
      void queryClient.invalidateQueries({ queryKey: ['products'] })
      toast.success(res.message || `已释放 ${res.released} 个锁定卡密回可用库存`)
    },
    onError: (err) => toast.error(errorMessage(err, '释放锁定卡密失败')),
  })

  const refreshOrderMutation = useMutation({
    mutationFn: (id: number) => apiClient.refreshOrder(id),
    onSuccess: (res, id) => {
      invalidateOrdersAndLogs(id)
      const rawText = res.raw?.status_text ? `（平台：${res.raw.status_text}）` : ''
      toast.success(`订单状态已同步：${res.status}${rawText}`)
    },
    onError: (err) => toast.error(errorMessage(err, '刷新订单状态失败')),
  })

  const amount = order ? (order.amount_cny ?? order.amount ?? 0) : 0
  const effectiveCost = savedCostCny ?? order?.cost_cny ?? null
  const estimatedNetProfit =
    effectiveCost !== null && effectiveCost !== undefined ? amount - effectiveCost : null
  const channelKey = (order?.channel || 'xianyu').toLowerCase()
  const channelName = getChannelMeta(order?.channel).label
  const statusCategory = order ? classifyOrderTab(order.status) : 'other'
  const statusLower = (order?.status || '').trim().toLowerCase()
  const isShipped = statusCategory === 'shipped'
  const isPendingShip = statusCategory === 'pending_ship'
  const isPendingRate = statusCategory === 'pending_rate'
  const isCompleted = statusCategory === 'completed'
  const isClosed = statusCategory === 'closed'
  const isRefunded = statusLower === 'refunded' || statusLower === '已退款'
  const isRefunding = statusCategory === 'refund' && !isRefunded

  const liveFulfillLockKey = order ? `fulfill:${order.id}` : 'fulfill:none'
  const dryRunFulfillLockKey = order ? `fulfill:dry:${order.id}` : 'fulfill:dry:none'
  const shipLockKey = order ? `ship:${order.id}` : 'ship:none'
  const rateLockKey = order ? `rate:${order.id}` : 'rate:none'
  const costLockKey = order ? `cost:${order.id}` : 'cost:none'
  const releaseStockLockKey = order ? `release-stock:${order.id}` : 'release-stock:none'

  const isLiveFulfillBusy = isLocked(liveFulfillLockKey)
  const isDryRunFulfillBusy = isLocked(dryRunFulfillLockKey)
  const isShipBusy = isLocked(shipLockKey) || shipMutation.isPending
  const isRateBusy = isLocked(rateLockKey) || rateMutation.isPending
  const isCostBusy = isLocked(costLockKey) || costMutation.isPending
  const isReleaseStockBusy = isLocked(releaseStockLockKey) || releaseStockMutation.isPending

  const isShipDisabled =
    isShipBusy || isShipped || isPendingRate || isCompleted || isClosed || isRefunded
  const isFulfillDisabled = isLiveFulfillBusy || isClosed || isRefunded
  const canRate = Boolean(
    order &&
      (isCompleted || isPendingRate) &&
      !order.rated_at &&
      channelKey === 'xianyu'
  )
  const fulfillmentMeta = order ? getFulfillmentStatusMeta(order) : null
  const fsLower = (order?.fulfillment_status || 'pending').trim().toLowerCase()
  const diagnosis = useMemo(() => diagnoseOrderError(order), [order])
  const showDiagnosticCard = Boolean(
    order &&
      !isClosed &&
      !isRefunded &&
      (diagnosis !== null ||
        fsLower === 'failed' ||
        fsLower === 'delivery_pending' ||
        fsLower === 'webhook_pending' ||
        fsLower === 'processing')
  )
  const canOpenChat = Boolean(
    order && (order.conversation_id || order.buyer_id)
  )

  const isDelivered =
    fsLower === 'delivered' || fsLower === 'success' || fsLower === 'fulfilled'
  const msgSentDone = Boolean(order?.msg_sent || isDelivered)
  const shipConfirmedDone = Boolean(
    order?.ship_confirmed ||
      isShipped ||
      isCompleted ||
      isPendingRate ||
      isDelivered
  )
  const stockLockState = (order?.stock_lock_state || 'none').trim().toLowerCase()
  const canReleaseLockedStock = Boolean(
    order && stockLockState === 'locked' && !order.msg_sent
  )

  const progressSteps = useMemo(() => {
    if (!order) return []
    const hasLog = (ev: string) => logs.some((l) => l.event_type === ev && l.status === 'ok')
    const failedStage = (order.failed_stage || '').trim().toLowerCase()

    const lockDone =
      isDelivered ||
      fsLower === 'delivery_pending' ||
      stockLockState === 'locked' ||
      stockLockState === 'consumed' ||
      Boolean(order.delivered_preview) ||
      hasLog('STOCK_LOCKED') ||
      hasLog('SUPPLIER_PURCHASED') ||
      hasLog('STOCK_COMMITTED')

    const lockError =
      fsLower === 'failed' &&
      !lockDone &&
      (failedStage === 'idempotency' ||
        failedStage === 'match' ||
        failedStage === 'stock' ||
        failedStage === 'supplier' ||
        !failedStage)

    const msgError =
      (fsLower === 'failed' || fsLower === 'delivery_pending') &&
      !msgSentDone &&
      (failedStage === 'im' || lockDone)

    const shipError =
      (fsLower === 'failed' || fsLower === 'delivery_pending') &&
      msgSentDone &&
      !shipConfirmedDone

    const commitDone =
      stockLockState === 'consumed' ||
      hasLog('STOCK_COMMITTED') ||
      (isDelivered && shipConfirmedDone && stockLockState !== 'locked')

    const rawSteps: Array<{
      key: 'lock' | 'msg' | 'ship' | 'commit'
      label: string
      sublabel: string
      state: 'done' | 'active' | 'error' | 'pending'
    }> = [
      {
        key: 'lock',
        label: '锁货',
        sublabel:
          stockLockState === 'locked'
            ? '已锁定'
            : lockDone
              ? '已就绪'
              : lockError
                ? '受阻'
                : '待执行',
        state: lockDone ? 'done' : lockError ? 'error' : 'pending',
      },
      {
        key: 'msg',
        label: channelKey === 'xianyu' ? '私信' : '交付',
        sublabel: msgSentDone ? '已送达' : msgError ? '未送达' : '待发送',
        state: msgSentDone ? 'done' : msgError ? 'error' : 'pending',
      },
      {
        key: 'ship',
        label: '发货',
        sublabel: shipConfirmedDone ? '已确认' : shipError ? '待同步' : '待确认',
        state: shipConfirmedDone ? 'done' : shipError ? 'error' : 'pending',
      },
      {
        key: 'commit',
        label: '核销',
        sublabel:
          stockLockState === 'consumed'
            ? '已核销'
            : stockLockState === 'locked'
              ? '待核销'
              : commitDone
                ? '已完成'
                : '待核销',
        state: commitDone ? 'done' : 'pending',
      },
    ]

    if (!isClosed && !isRefunded && !rawSteps.some((s) => s.state === 'error')) {
      const firstPendingIdx = rawSteps.findIndex((s) => s.state === 'pending')
      if (firstPendingIdx !== -1) {
        rawSteps[firstPendingIdx] = {
          ...rawSteps[firstPendingIdx],
          state: 'active',
        }
      }
    }

    return rawSteps
  }, [
    order,
    logs,
    isDelivered,
    isClosed,
    isRefunded,
    fsLower,
    stockLockState,
    msgSentDone,
    shipConfirmedDone,
    channelKey,
  ])

  const executeLiveFulfill = async (targetOrder: OrderRecord, forceRetry: boolean) => {
    await runLocked(`fulfill:${targetOrder.id}`, async () => {
      try {
        await fulfillMutation.mutateAsync({
          id: targetOrder.id,
          dry_run: false,
          force_retry: forceRetry,
        })
        setForceConfirmOpen(false)
      } catch {
        // handled by fulfillMutation.onError
      }
    })
  }

  const handleRequestLiveFulfill = (forceRetryOverride?: boolean) => {
    if (!order || isFulfillDisabled) return
    if (isAlreadyFulfilledOrder(order)) {
      setForceConfirmOpen(true)
      return
    }
    const forceRetry =
      forceRetryOverride ??
      (fsLower === 'failed' ||
        fsLower === 'delivery_pending' ||
        fsLower === 'webhook_pending' ||
        fsLower === 'processing')
    void executeLiveFulfill(order, forceRetry)
  }

  const handleOpenBuyerChat = () => {
    if (!order) return
    const target: OpenChatTarget = {
      accountId: order.account_id,
      conversationId: order.conversation_id || undefined,
      buyerId: order.buyer_id || undefined,
      orderNo: order.order_no || undefined,
      itemId: order.platform_item_id || undefined,
    }
    onOpenChange(false)
    if (onOpenChat) {
      onOpenChat(target)
      return
    }
    const params = new URLSearchParams()
    params.set('accountId', String(target.accountId))
    if (target.conversationId) params.set('conversationId', target.conversationId)
    if (target.buyerId) params.set('buyerId', target.buyerId)
    if (target.orderNo) params.set('orderNo', target.orderNo)
    if (target.itemId) params.set('itemId', target.itemId)
    navigate(`/chat?${params.toString()}`)
  }

  const handleDiagnosisFixAction = (kind?: ErrorCategoryDiagnosis['ctaKind']) => {
    if (!order || !kind) return
    if (kind === 'chat') {
      handleOpenBuyerChat()
      return
    }
    onOpenChange(false)
    switch (kind) {
      case 'accounts':
        navigate('/accounts')
        break
      case 'items_unbound':
        navigate('/items?unbound=1')
        break
      case 'stock':
        navigate(
          order.product_id
            ? `/delivery/stock?productId=${order.product_id}`
            : '/delivery/stock'
        )
        break
      case 'suppliers':
        navigate('/delivery/suppliers')
        break
      case 'rules':
        navigate('/delivery/rules')
        break
    }
  }

  const needsFulfillPrimary = Boolean(
    !isRefunding && (isPendingShip || fulfillmentMeta?.needsRecovery)
  )

  return (
    <>
      <Sheet
        open={open}
        onOpenChange={(next) => {
          if (!next) {
            setDryRunResult(null)
            setForceConfirmOpen(false)
          }
          onOpenChange(next)
        }}
      >
        <SheetContent className="sm:max-w-xl overflow-x-hidden overflow-y-auto overscroll-contain">
          <SheetHeader className="border-b border-border pb-3.5">
            <div className="flex flex-wrap items-center gap-1.5 pr-6">
              <SheetTitle className="text-base font-semibold">订单详情</SheetTitle>
              {channelKey !== 'xianyu' && (
                <StatusBadge tone="neutral" label={channelName} />
              )}
              {order && (() => {
                const orderTone = getOrderStatusToneMeta(order)
                return (
                  <StatusBadge
                    tone={orderTone.tone}
                    label={orderTone.shortLabel || orderTone.label}
                    dot={orderTone.dot}
                    pulse={orderTone.pulse}
                  />
                )
              })()}
              {fulfillmentMeta && (
                <StatusBadge
                  tone={fulfillmentMeta.tone}
                  label={fulfillmentMeta.label}
                  dot={fulfillmentMeta.dot}
                  pulse={fulfillmentMeta.pulse}
                />
              )}
              {order?.nudge_sent_at && (
                <StatusBadge tone="neutral" label="已催收" />
              )}
              {order?.rated_at && (
                <StatusBadge tone="success" label="已回评" dot />
              )}
            </div>
            <SheetDescription asChild>
              <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 pt-0.5 text-xs text-muted-foreground">
                {order ? (
                  <>
                    <span className="inline-flex items-center gap-1">
                      <span>单号</span>
                      <CopyableText
                        value={order.order_no}
                        label="订单号"
                        size="xs"
                        className="font-medium text-foreground"
                      />
                    </span>
                    <span>·</span>
                    <span className="inline-flex items-center gap-1">
                      <span>买家</span>
                      <CopyableText
                        value={order.buyer_id}
                        display={order.buyer_nick || order.buyer_id}
                        label="买家 ID"
                        mono={!order.buyer_nick}
                        size="xs"
                        className="text-foreground"
                      />
                    </span>
                  </>
                ) : null}
              </div>
            </SheetDescription>
          </SheetHeader>

          {order && (
            <div className="min-w-0 space-y-4 px-4 pb-8 pt-1">
              {/* SECTION 1: Item Snapshot & 3-Column Financial Summary */}
              <section
                aria-label="商品与收支摘要"
                className="rounded-lg border border-border bg-card p-3.5 space-y-3"
              >
                <div className="space-y-1.5">
                  <div className="text-sm font-medium leading-snug text-foreground">
                    {order.item_title}
                  </div>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                    {order.sku_spec && (
                      <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-foreground">
                        {order.sku_spec}
                      </span>
                    )}
                    {order.quantity > 1 && (
                      <span className="rounded bg-amber-500/14 px-1.5 py-0.5 font-mono text-[11px] font-medium text-amber-800 dark:text-amber-300 tabular-nums">
                        × {order.quantity}
                      </span>
                    )}
                    {order.platform_item_id && (
                      <span className="inline-flex items-center gap-1">
                        <span>商品ID</span>
                        <CopyableText
                          value={order.platform_item_id}
                          label="商品 ID"
                          size="xs"
                          truncateMaxWidth="max-w-[120px]"
                        />
                      </span>
                    )}
                    {order.upstream_order_id && (
                      <span className="inline-flex items-center gap-1">
                        <span>上游单号</span>
                        <CopyableText
                          value={order.upstream_order_id}
                          label="上游单号"
                          size="xs"
                          truncateMaxWidth="max-w-[120px]"
                        />
                      </span>
                    )}
                  </div>
                </div>

                {/* Compact 3-Column Financial Summary (tabular-nums) */}
                <div className="grid grid-cols-3 divide-x divide-border rounded-md border border-border bg-muted/25 py-2 text-xs">
                  <div className="px-3">
                    <div className="text-[11px] text-muted-foreground">实付</div>
                    <div className="mt-0.5 text-sm font-semibold text-foreground tabular-nums">
                      {formatPrice(amount)}
                    </div>
                  </div>
                  <div className="px-3">
                    <div className="text-[11px] text-muted-foreground">成本</div>
                    <div className="mt-0.5 text-sm font-medium text-foreground tabular-nums">
                      {effectiveCost !== null && effectiveCost > 0
                        ? formatPrice(effectiveCost)
                        : '¥0.00'}
                    </div>
                  </div>
                  <div className="px-3">
                    <div className="text-[11px] text-muted-foreground">毛利</div>
                    <div
                      className={cn(
                        'mt-0.5 text-sm font-semibold tabular-nums',
                        estimatedNetProfit === null
                          ? 'text-muted-foreground'
                          : estimatedNetProfit >= 0
                            ? 'text-emerald-700 dark:text-emerald-400'
                            : 'text-rose-700 dark:text-rose-400'
                      )}
                    >
                      {estimatedNetProfit !== null ? formatPrice(estimatedNetProfit) : '—'}
                    </div>
                  </div>
                </div>

                {/* Concise Contextual Action Bar */}
                <div className="flex flex-wrap items-center gap-2 pt-0.5">
                  {isRefunding ? (
                    <Button
                      type="button"
                      variant="destructive"
                      size="sm"
                      className="h-8 px-3 text-xs font-medium"
                      onClick={() => setEvidenceOpen(true)}
                    >
                      <Scale className="size-3.5" />
                      举证包
                    </Button>
                  ) : needsFulfillPrimary ? (
                    <Button
                      type="button"
                      variant={fsLower === 'failed' ? 'destructive' : 'default'}
                      size="sm"
                      className="h-8 px-3 text-xs font-medium"
                      disabled={isFulfillDisabled}
                      onClick={() => handleRequestLiveFulfill()}
                    >
                      {isLiveFulfillBusy ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Send className="size-3.5" />
                      )}
                      {fsLower === 'pending' && isPendingShip ? '发货' : '补发'}
                    </Button>
                  ) : isShipped ? (
                    <Button
                      type="button"
                      variant="default"
                      size="sm"
                      className="h-8 px-3 text-xs font-medium"
                      onClick={() => setNudgeOpen(true)}
                    >
                      <MessageSquareHeart className="size-3.5" />
                      提醒收货
                    </Button>
                  ) : null}

                  {!needsFulfillPrimary && !isClosed && !isRefunded && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={isFulfillDisabled}
                      onClick={() => handleRequestLiveFulfill(true)}
                    >
                      {isLiveFulfillBusy ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Send className="size-3.5" />
                      )}
                      补发
                    </Button>
                  )}

                  {canOpenChat && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      onClick={handleOpenBuyerChat}
                    >
                      <MessageCircle className="size-3.5" />
                      联系买家
                    </Button>
                  )}

                  {channelKey === 'xianyu' && statusCategory === 'pending_pay' && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={adjustPriceMutation.isPending}
                      onClick={() => {
                        const raw = window.prompt(
                          `输入订单 ${order.order_no} 改价后的总金额（元，免运费）`,
                          String(amount > 0 ? amount : '')
                        )
                        if (raw === null) return
                        const val = Number(raw.trim())
                        if (!Number.isFinite(val) || val <= 0) {
                          toast.warning('请输入大于 0 的有效金额')
                          return
                        }
                        void runLocked(`order:adjust:${order.id}`, () =>
                          adjustPriceMutation.mutateAsync({ id: order.id, price: val })
                        )
                      }}
                    >
                      {adjustPriceMutation.isPending ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : null}
                      修改价格
                    </Button>
                  )}

                  {channelKey === 'xianyu' && statusCategory === 'completed' && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={flowerMutation.isPending}
                      onClick={() => {
                        void runLocked(`order:flower:${order.id}`, () =>
                          flowerMutation.mutateAsync(order.id)
                        )
                      }}
                    >
                      {flowerMutation.isPending ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : null}
                      求小红花
                    </Button>
                  )}

                  {canRate && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={isRateBusy}
                      onClick={() => {
                        void runLocked(rateLockKey, async () => {
                          try {
                            await rateMutation.mutateAsync(order.id)
                          } catch {
                            // handled by onError
                          }
                        })
                      }}
                    >
                      {isRateBusy ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Star className="size-3.5" />
                      )}
                      回好评
                    </Button>
                  )}

                  {!isRefunding && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      onClick={() => setEvidenceOpen(true)}
                    >
                      <Scale className="size-3.5" />
                      举证包
                    </Button>
                  )}

                  {channelKey === 'xianyu' && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={refreshOrderMutation.isPending}
                      onClick={() => refreshOrderMutation.mutate(order.id)}
                    >
                      {refreshOrderMutation.isPending ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <RefreshCw className="size-3.5" />
                      )}
                      刷新状态
                    </Button>
                  )}
                </div>
              </section>

              {/* SECTION 2: Structured Error Diagnosis Card & Dry-run Preview */}
              <OrderDiagnosisPanel
                showDiagnosticCard={showDiagnosticCard}
                fsLower={fsLower}
                diagnosis={diagnosis}
                fulfillmentMeta={fulfillmentMeta}
                canOpenChat={canOpenChat}
                isFulfillDisabled={isFulfillDisabled}
                isLiveFulfillBusy={isLiveFulfillBusy}
                showDiagRaw={showDiagRaw}
                onToggleDiagRaw={() => setShowDiagRaw((v) => !v)}
                onDiagnosisFixAction={handleDiagnosisFixAction}
                onOpenBuyerChat={handleOpenBuyerChat}
                onRequestLiveFulfill={() => handleRequestLiveFulfill(true)}
                dryRunResult={dryRunResult}
              />

              {/* SECTION 3: Horizontal 4-Step Progress Bar (锁货 → 私信 → 发货 → 核销) */}
              <section
                aria-label="履约进度与两阶段核销"
                className="rounded-lg border border-border bg-card p-3.5 space-y-3 text-xs"
              >
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground">履约进度</h3>
                  <div className="flex items-center gap-2">
                    {stockLockState === 'locked' ? (
                      <StatusBadge
                        tone="warning"
                        label="卡密锁定中"
                        icon={<Lock className="size-3" />}
                      />
                    ) : stockLockState === 'consumed' ? (
                      <StatusBadge tone="success" dot label="卡密已核销" />
                    ) : null}
                    <button
                      type="button"
                      aria-expanded={showTechDetails}
                      onClick={() => setShowTechDetails((v) => !v)}
                      className="inline-flex items-center gap-0.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                    >
                      {showTechDetails ? (
                        <ChevronDown className="size-3" />
                      ) : (
                        <ChevronRight className="size-3" />
                      )}
                      技术参数
                    </button>
                  </div>
                </div>

                {/* Horizontal 4-Step Stepper */}
                <div className="grid grid-cols-4 gap-1 pt-1">
                  {progressSteps.map((step, idx) => {
                    const prevDone = idx > 0 && progressSteps[idx - 1].state === 'done'
                    const nextDone = step.state === 'done'
                    const isCurrentActive = step.state === 'active'
                    return (
                      <div key={step.key} className="relative flex flex-col items-center text-center">
                        {idx > 0 && (
                          <span
                            aria-hidden="true"
                            className={cn(
                              'absolute top-2.5 right-1/2 left-[-50%] h-0.5 -translate-y-1/2 transition-colors',
                              prevDone
                                ? isCurrentActive
                                  ? 'bg-primary/60'
                                  : 'bg-emerald-500/70'
                                : 'bg-border'
                            )}
                          />
                        )}
                        {idx < progressSteps.length - 1 && (
                          <span
                            aria-hidden="true"
                            className={cn(
                              'absolute top-2.5 left-1/2 right-[-50%] h-0.5 -translate-y-1/2 transition-colors',
                              nextDone
                                ? 'bg-emerald-500/70'
                                : isCurrentActive
                                  ? 'bg-primary/35'
                                  : 'bg-border'
                            )}
                          />
                        )}
                        <span
                          className={cn(
                            'relative z-10 flex size-5 items-center justify-center rounded-full border text-[10px] font-semibold tabular-nums transition-colors',
                            step.state === 'done'
                              ? 'border-emerald-600 bg-emerald-600 text-white dark:border-emerald-500 dark:bg-emerald-500 dark:text-slate-950'
                              : step.state === 'active'
                                ? 'border-primary bg-primary text-primary-foreground shadow-2xs ring-2 ring-primary/15'
                                : step.state === 'error'
                                  ? 'border-rose-600 bg-rose-600 text-white dark:border-rose-500 dark:bg-rose-500'
                                  : 'border-border bg-background text-muted-foreground'
                          )}
                        >
                          {step.state === 'done' ? (
                            <Check className="size-3 stroke-[2.5]" />
                          ) : step.state === 'error' ? (
                            <X className="size-3 stroke-[2.5]" />
                          ) : (
                            idx + 1
                          )}
                        </span>
                        <span
                          className={cn(
                            'mt-1.5 text-xs font-medium',
                            step.state === 'active'
                              ? 'font-semibold text-primary dark:text-blue-300'
                              : 'text-foreground'
                          )}
                        >
                          {step.label}
                        </span>
                        <span
                          className={cn(
                            'text-[11px]',
                            step.state === 'error'
                              ? 'font-medium text-rose-700 dark:text-rose-300'
                              : step.state === 'active'
                                ? 'font-medium text-primary dark:text-blue-300'
                                : 'text-muted-foreground'
                          )}
                        >
                          {step.sublabel}
                        </span>
                      </div>
                    )
                  })}
                </div>

                {/* Collapsible Technical Parameters Line */}
                {showTechDetails && (
                  <div className="rounded-md border border-border bg-muted/30 px-2.5 py-2 font-mono text-[11px] text-muted-foreground space-y-0.5 break-all">
                    <div>
                      idem_key: {order.order_no}::{order.sku_key || 'default'}
                    </div>
                    <div>
                      stock_lock_state: {stockLockState} · msg_sent: {order.msg_sent ? 1 : 0} · ship_confirmed:{' '}
                      {shipConfirmedDone ? 1 : 0}
                    </div>
                  </div>
                )}

                {/* Masked / Revealable Delivered Content Preview + CopyButton */}
                {order.delivered_preview && (
                  <div className="space-y-1.5 rounded-md border border-border bg-muted/25 p-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[11px] font-medium text-muted-foreground">
                        {fsLower === 'delivery_pending' ? '已锁定发货内容摘要' : '发货内容摘要'}
                      </span>
                      <div className="flex items-center gap-1">
                        <button
                          type="button"
                          onClick={() => setPreviewRevealed((v) => !v)}
                          className="inline-flex min-h-6 items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground hover:bg-background hover:text-foreground cursor-pointer"
                        >
                          {previewRevealed ? (
                            <>
                              <EyeOff className="size-3" />
                              隐藏
                            </>
                          ) : (
                            <>
                              <Eye className="size-3" />
                              查看
                            </>
                          )}
                        </button>
                        <CopyButton
                          value={order.delivered_preview}
                          label="发货内容摘要"
                          buttonText="复制"
                          size="xs"
                          variant="outline"
                        />
                      </div>
                    </div>
                    <div
                      translate="no"
                      className="rounded border border-border/60 bg-background px-2.5 py-1.5 font-mono text-[11px] break-all"
                    >
                      {previewRevealed
                        ? order.delivered_preview
                        : '••••••••••••••••（点击右上角查看）'}
                    </div>
                  </div>
                )}

                {/* Strictly Gated Release Locked Stock Action (stock_lock_state === 'locked' && !msg_sent) */}
                {canReleaseLockedStock ? (
                  <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2.5 text-amber-950 dark:text-amber-200">
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="font-medium">私信尚未发出，可安全释放锁定卡密</div>
                      <p className="text-[11px] opacity-85">
                        如需更换发货规则或取消发货，可将当前锁定的卡密退回可用库存。
                      </p>
                    </div>
                    <ActionLockButton
                      lockKey={releaseStockLockKey}
                      variant="outline"
                      size="sm"
                      className="h-8 shrink-0 border-amber-600/40 bg-background text-xs font-medium hover:bg-background/80"
                      externalLoading={isReleaseStockBusy}
                      loadingText="释放中…"
                      onAction={async () => {
                        await runLocked(releaseStockLockKey, async () => {
                          try {
                            await releaseStockMutation.mutateAsync(order.id)
                          } catch {
                            // handled by releaseStockMutation.onError
                          }
                        })
                      }}
                    >
                      <Unlock className="size-3.5" />
                      释放锁定卡密
                    </ActionLockButton>
                  </div>
                ) : stockLockState === 'locked' && Boolean(order.msg_sent) ? (
                  <div className="flex items-center gap-2 rounded-md border border-rose-500/35 bg-rose-500/10 px-3 py-2 text-[11px] text-rose-800 dark:text-rose-200">
                    <ShieldAlert className="size-3.5 shrink-0" />
                    <span>发货内容已通过私信发出，禁止回滚卡密至可用库存以防重卖。</span>
                  </div>
                ) : null}
              </section>

              {/* SECTION 4: Full-Link Operation Log Timeline */}
              <OrderLogsTimeline
                order={order}
                logs={logs}
                isLoading={orderLogsQuery.isLoading}
                isFetching={orderLogsQuery.isFetching}
                expandedLogIds={expandedLogIds}
                onToggleLogExpanded={(logId) =>
                  setExpandedLogIds((prev) => ({ ...prev, [logId]: !prev[logId] }))
                }
                onRefetch={() => void orderLogsQuery.refetch()}
              />

              {/* SECTION 5: Collapsible Cost & Advanced Controls */}
              <OrderAdvancedPanel
                showAdvancedOps={showAdvancedOps}
                onToggleAdvancedOps={() => setShowAdvancedOps((prev) => !prev)}
                isDryRunFulfillBusy={isDryRunFulfillBusy}
                onDryRunFulfill={() => {
                  void runLocked(dryRunFulfillLockKey, async () => {
                    try {
                      await fulfillMutation.mutateAsync({ id: order.id, dry_run: true })
                    } catch {
                      // handled by onError
                    }
                  })
                }}
                isShipDisabled={isShipDisabled}
                isShipBusy={isShipBusy}
                isAlreadyPlatformShipped={isShipped || isCompleted || isPendingRate}
                onShipOnly={() => {
                  void runLocked(shipLockKey, async () => {
                    try {
                      await shipMutation.mutateAsync({ id: order.id, dry_run: false })
                    } catch {
                      // handled by onError
                    }
                  })
                }}
                savedCostCny={savedCostCny}
                costCurrency={costCurrency}
                onCostCurrencyChange={setCostCurrency}
                costInput={costInput}
                onCostInputChange={setCostInput}
                upstreamOrderIdInput={upstreamOrderIdInput}
                onUpstreamOrderIdInputChange={setUpstreamOrderIdInput}
                isCostBusy={isCostBusy}
                onSaveCost={() => {
                  if (isLocked(costLockKey)) return
                  const val = Number(costInput)
                  if (!Number.isFinite(val) || val < 0 || costInput.trim() === "") {
                    toast.error("请输入有效的成本金额")
                    return
                  }
                  void runLocked(costLockKey, async () => {
                    try {
                      await costMutation.mutateAsync({
                        id: order.id,
                        cost: val,
                        currency: costCurrency,
                        upstream_order_id: upstreamOrderIdInput.trim() || undefined,
                      })
                    } catch {
                      // handled by onError
                    }
                  })
                }}
              />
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

      <OrderNudgeDialog
        order={order}
        open={nudgeOpen}
        onOpenChange={setNudgeOpen}
      />

      <ForceFulfillConfirmDialog
        order={order}
        open={forceConfirmOpen && Boolean(order)}
        onOpenChange={setForceConfirmOpen}
        loading={isLiveFulfillBusy}
        onConfirm={async (targetOrder) => {
          await executeLiveFulfill(targetOrder, true)
        }}
      />
    </>
  )
}
