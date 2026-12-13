import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, KeyRound, PackageCheck, Send } from 'lucide-react'
import type { DeliveryProduct, OrderRecord } from '@/types/index'
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { cn } from '@/lib/utils'

const DELIVERED_FULFILL_STATUSES = new Set(['delivered', 'success', 'fulfilled'])

const SHIPPED_ORDER_STATUSES = new Set([
  'shipped',
  'delivered',
  '已发货',
  '待收货',
  '卖家已发货',
  '等待买家确认收货',
  'pending_rate',
  'wait_rate',
  'to_rate',
  '待评价',
  'completed',
  'success',
  'finished',
  'trade_success',
  'done',
  '已完成',
  '交易成功',
])

/**
 * Returns true when an order has already completed delivery (or was manually marked
 * shipped/completed without a pending failure/recovery state), requiring explicit
 * secondary confirmation before force-resending.
 */
export function isAlreadyFulfilledOrder(
  order: Pick<OrderRecord, 'status' | 'fulfillment_status'> | null | undefined
): boolean {
  if (!order) return false
  const fs = (order.fulfillment_status || 'pending').trim().toLowerCase()
  if (DELIVERED_FULFILL_STATUSES.has(fs)) {
    return true
  }
  const st = (order.status || '').trim().toLowerCase()
  return fs === 'pending' && SHIPPED_ORDER_STATUSES.has(st)
}

export interface ForceFulfillConfirmDialogProps {
  order: OrderRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
  deliveryMode?: string | null
  loading?: boolean
  onConfirm: (order: OrderRecord) => Promise<unknown> | void
}

export function ForceFulfillConfirmDialog({
  order,
  open,
  onOpenChange,
  deliveryMode,
  loading = false,
  onConfirm,
}: ForceFulfillConfirmDialogProps): React.JSX.Element {
  const queryClient = useQueryClient()
  const [inFlight, setInFlight] = React.useState(false)
  const inFlightRef = React.useRef(false)

  React.useEffect(() => {
    if (!open) {
      inFlightRef.current = false
      setInFlight(false)
    }
  }, [open])

  const cachedProducts = queryClient.getQueryData<DeliveryProduct[]>(['products'])

  const effectiveMode = React.useMemo(() => {
    const explicit = (deliveryMode ?? order?.fulfillment_mode ?? '').trim().toLowerCase()
    if (explicit) return explicit
    if (order?.product_id && Array.isArray(cachedProducts)) {
      const matched = cachedProducts.find((p) => p.id === order.product_id)
      if (matched?.delivery_mode) {
        return matched.delivery_mode.trim().toLowerCase()
      }
    }
    if (order?.supplier_id) return 'supplier'
    return ''
  }, [cachedProducts, deliveryMode, order?.fulfillment_mode, order?.product_id, order?.supplier_id])

  const fsLower = (order?.fulfillment_status || '').trim().toLowerCase()
  const qty = Math.max(1, order?.quantity ?? 1)
  const isSafeRedeliver = fsLower === 'delivery_pending' || effectiveMode === 'text'
  const isStockMode = effectiveMode === 'stock'
  const isUpstreamMode = effectiveMode === 'supplier' || effectiveMode === 'webhook'
  const busy = loading || inFlight

  const modeLabel = isStockMode
    ? '本地卡密池 (stock)'
    : effectiveMode === 'supplier'
      ? '上游货源代发 (supplier)'
      : effectiveMode === 'webhook'
        ? '外部接口取货 (webhook)'
        : effectiveMode === 'text'
          ? '固定文本内容 (text)'
          : fsLower === 'delivery_pending'
            ? '已锁定待补推 (delivery_pending)'
            : '按绑定规则履约'

  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (busy && !next) return
        onOpenChange(next)
      }}
    >
      <AlertDialogContent className="sm:max-w-lg overscroll-contain">
        <AlertDialogHeader>
          <AlertDialogTitle className="flex items-center gap-2 text-base">
            {isSafeRedeliver ? (
              <PackageCheck className="size-5 shrink-0 text-amber-600 dark:text-amber-400" />
            ) : (
              <AlertTriangle className="size-5 shrink-0 text-destructive" />
            )}
            <span>确认对已发货订单强制重新补发？</span>
          </AlertDialogTitle>
          <AlertDialogDescription>
            该订单此前已完成发货，请核对下方履约模式与库存/货源影响后再确认执行。
          </AlertDialogDescription>
        </AlertDialogHeader>

        {order ? (
          <div className="space-y-3 text-xs">
            {/* Order Context Strip */}
            <div className="rounded-xl border bg-muted/35 p-3 space-y-1.5">
              <div className="flex items-start justify-between gap-2">
                <div className="font-semibold text-sm text-foreground line-clamp-2">
                  {order.item_title}
                </div>
                <Badge variant="outline" className="shrink-0 font-mono text-[11px] tabular-nums">
                  × {qty}
                </Badge>
              </div>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                <span>买家：{order.buyer_nick || order.buyer_id}</span>
                <span className="font-mono tabular-nums">单号：{order.order_no}</span>
              </div>
              <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                <Badge variant="secondary" className="text-[11px]">
                  履约方式：{modeLabel}
                </Badge>
                {order.sku_spec ? (
                  <Badge variant="outline" className="text-[11px]">
                    规格：{order.sku_spec}
                  </Badge>
                ) : null}
              </div>
              {order.delivered_preview ? (
                <div className="mt-1.5 rounded-lg border bg-background/85 px-2.5 py-1.5 space-y-0.5">
                  <div className="text-[11px] text-muted-foreground">此前已发出内容摘要：</div>
                  <div className="font-mono text-[11px] text-foreground break-all line-clamp-2">
                    {order.delivered_preview}
                  </div>
                </div>
              ) : null}
            </div>

            {/* Risk / Mode Distinction Callout */}
            <div
              role="alert"
              className={cn(
                'rounded-xl border-2 p-3.5 space-y-1.5 leading-relaxed',
                isSafeRedeliver
                  ? 'border-amber-500/45 bg-amber-500/12 text-amber-950 dark:text-amber-200'
                  : 'border-rose-500/45 bg-rose-500/12 text-rose-900 dark:text-rose-200'
              )}
            >
              <div className="flex items-center gap-1.5 font-bold">
                {isSafeRedeliver ? (
                  <>
                    <PackageCheck className="size-4 shrink-0" />
                    <span>安全重推提示：补推原已锁定内容，不会重复扣库存</span>
                  </>
                ) : (
                  <>
                    <KeyRound className="size-4 shrink-0" />
                    <span>
                      {isStockMode
                        ? `库存扣减警告：将新消耗 ${qty} 个本地卡密`
                        : isUpstreamMode
                          ? '二次采购警告：将重新请求上游货源接口'
                          : '二次履约警告：可能消耗新卡密或触发上游采购'}
                    </span>
                  </>
                )}
              </div>
              <p className="text-xs opacity-95">
                {isSafeRedeliver
                  ? '当前为固定文本或待补推已锁定内容模式：补推原已锁定内容，不会重复扣库存，也不会产生额外上游采购费用。'
                  : isStockMode
                    ? `强制重发将重新锁定/消耗新卡密或再次请求上游货源（本次将从卡密库存新取 ${qty} 个可用卡密发送给买家，原已发卡密已核销不会回滚重卖）。`
                    : isUpstreamMode
                      ? '强制重发将重新锁定/消耗新卡密或再次请求上游货源，可能产生二次采购扣款，请确认买家确实未收到或需要补发新凭证！'
                      : '若绑定的是卡密池或货源代发规则，强制重发将重新锁定/消耗新卡密或再次请求上游货源；若为固定文本规则，则补推原已锁定内容，不会重复扣库存。'}
              </p>
            </div>
          </div>
        ) : null}

        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy} className="min-h-10">
            取消
          </AlertDialogCancel>
          <ActionLockButton
            lockKey={order ? `force-fulfill:${order.id}` : 'force-fulfill:none'}
            variant={isSafeRedeliver ? 'default' : 'destructive'}
            className="min-h-10 font-semibold"
            externalLoading={busy}
            loadingText="正在补发…"
            disabled={!order}
            onAction={async () => {
              if (!order || inFlightRef.current) return
              inFlightRef.current = true
              setInFlight(true)
              try {
                await onConfirm(order)
              } finally {
                inFlightRef.current = false
                setInFlight(false)
              }
            }}
          >
            <Send className="size-3.5" />
            {isSafeRedeliver ? '确认补推内容' : '确认强制重发'}
          </ActionLockButton>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
