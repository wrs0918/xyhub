import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Clock,
  MessageCircle,
  PackageCheck,
  Scale,
  Send,
  Truck,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatDateTime, formatPrice } from '@/lib/utils'
import type { OrderActionResponse, OrderRecord } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Separator } from '@/components/ui/separator'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { EvidencePackDialog } from './EvidencePackDialog'

export interface OrderDrawerProps {
  order: OrderRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
  onOpenChat?: (accountId: number, conversationId: string) => void
}

const CHANNEL_LABEL: Record<string, string> = {
  xianyu: '闲鱼',
  ggsel: 'GGSel',
  digiseller: 'GGSel',
  sellauth: 'SellAuth',
  redeem: '提卡页',
  inbound: 'Webhook',
  webhook: 'Webhook',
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

  const invalidateOrders = () => {
    void queryClient.invalidateQueries({ queryKey: ['orders'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }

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

  const amount = order ? (order.amount_cny ?? order.amount ?? 0) : 0
  const channelKey = (order?.channel || 'xianyu').toLowerCase()
  const channelName = CHANNEL_LABEL[channelKey] ?? order?.channel ?? '闲鱼'
  const isRefunding = Boolean(
    order && /refund|dispute|after_sale/i.test(order.status || '')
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
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>
                    数量 × {order.quantity} · 买家 {order.buyer_id}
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
                  <div className="flex items-center justify-between">
                    <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                      <CheckCircle2 className="size-3.5" />
                      订单状态
                    </span>
                    <Badge variant={isRefunding ? 'destructive' : 'secondary'}>
                      {order.status}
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
                    <Badge
                      variant={
                        order.fulfillment_status === 'delivered' ||
                        order.fulfillment_status === 'success'
                          ? 'success'
                          : order.fulfillment_status === 'failed'
                            ? 'destructive'
                            : 'warning'
                      }
                    >
                      {order.fulfillment_status || 'pending'}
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
                    size="sm"
                    disabled={fulfillMutation.isPending}
                    onClick={() =>
                      fulfillMutation.mutate({
                        id: order.id,
                        dry_run: false,
                        force_retry: order.fulfillment_status === 'failed',
                      })
                    }
                  >
                    <Send className="size-3.5" />
                    {order.fulfillment_status === 'failed' ? '重试发货' : '立即履约发货'}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    disabled={shipMutation.isPending}
                    onClick={() =>
                      shipMutation.mutate({ id: order.id, dry_run: false })
                    }
                  >
                    <Truck className="size-3.5" />
                    仅标记平台发货
                  </Button>
                  {order.conversation_id && onOpenChat && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() =>
                        onOpenChat(order.account_id, order.conversation_id)
                      }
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
