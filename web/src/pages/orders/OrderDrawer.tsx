import { useEffect, useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  DollarSign,
  Eye,
  EyeOff,
  History,
  Loader2,
  Lock,
  MessageCircle,
  MessageSquareHeart,
  PackageCheck,
  RefreshCw,
  Scale,
  Send,
  ShieldAlert,
  Star,
  Truck,
  Unlock,
  Wrench,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { useNavigate } from 'react-router-dom'
import { apiClient } from '@/lib/api'
import { useActionLock } from '@/hooks/useActionLock'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { CopyableText, CopyButton } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import {
  getFulfillmentStatusToneMeta,
  getOrderStatusToneMeta,
  type StatusTone,
} from '@/lib/status-tokens'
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
  parseApiTimestampMs,
} from '@/lib/utils'
import type {
  OrderActionResponse,
  OrderOperationLogEntry,
  OrderRecord,
} from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Textarea } from '@/components/ui/textarea'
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
    return '退款售后中'
  }
  const tab = classifyOrderTab(status)
  switch (tab) {
    case 'pending_pay':
      return '待付款'
    case 'pending_ship':
      return '待发货'
    case 'shipped':
      return '已发货'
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

const ERROR_CATEGORY_META: Record<
  string,
  {
    shortTag: string
    title: string
    guidance: string
    defaultRetryable: boolean
    ctaLabel?: string
    ctaKind?: 'accounts' | 'items_unbound' | 'stock' | 'suppliers' | 'rules' | 'chat'
  }
> = {
  AUTH_EXPIRED: {
    shortTag: '登录过期',
    title: '闲鱼账号登录已过期',
    guidance: '前往账号设置扫码刷新登录凭证，恢复在线后点击补发。',
    defaultRetryable: false,
    ctaLabel: '去扫码重登',
    ctaKind: 'accounts',
  },
  RISK_RGV587: {
    shortTag: '频控保护',
    title: '触发闲鱼接口频控保护',
    guidance: '触发接口频控或滑块校验，建议等待冷却或刷新登录凭证后补发。',
    defaultRetryable: false,
    ctaLabel: '检查账号',
    ctaKind: 'accounts',
  },
  RULE_UNBOUND: {
    shortTag: '未绑规则',
    title: '未绑定有效发货规则',
    guidance: '该商品未关联发货规则、规则已停用、规格未命中或自动发货总开关已暂停。',
    defaultRetryable: false,
    ctaLabel: '去绑定规则',
    ctaKind: 'items_unbound',
  },
  STOCK_INSUFFICIENT: {
    shortTag: '库存不足',
    title: '可用卡密库存不足',
    guidance: '可用且未过期卡密数量少于购买件数，补充库存后点击补发。',
    defaultRetryable: false,
    ctaLabel: '去补库存',
    ctaKind: 'stock',
  },
  SUPPLIER_TIMEOUT: {
    shortTag: '货源超时',
    title: '上游货源接口响应超时',
    guidance: '货源接口超时或排队处理中，系统将自动退避重试，也可手动补发。',
    defaultRetryable: true,
    ctaLabel: '查看货源',
    ctaKind: 'suppliers',
  },
  SUPPLIER_COST_INVERTED: {
    shortTag: '成本熔断',
    title: '触发成本熔断或货源余额不足',
    guidance: '上游进价超出上限导致利润倒挂，或货源账户余额不足，核查后补发。',
    defaultRetryable: false,
    ctaLabel: '核查货源',
    ctaKind: 'suppliers',
  },
  IM_DISCONNECTED: {
    shortTag: '通道重连',
    title: '聊天通道重连中',
    guidance: '聊天连接重连期间未送达（已锁定卡密不会重复扣减），连接恢复后自动补推或手动补发。',
    defaultRetryable: true,
    ctaLabel: '查看账号',
    ctaKind: 'accounts',
  },
  IM_SEND_REJECTED: {
    shortTag: '私信受阻',
    title: '私信发送受阻或会话缺失',
    guidance: '请检查发货话术是否含敏感词，或打开买家会话手动发送发货内容。',
    defaultRetryable: false,
    ctaLabel: '检查规则',
    ctaKind: 'rules',
  },
  CONSIGN_STATUS_MISMATCH: {
    shortTag: '状态不匹配',
    title: '平台发货状态不匹配',
    guidance: '订单在闲鱼后台可能已退款、已关闭或非待发货状态，请核实平台实时状态。',
    defaultRetryable: false,
  },
  DB_CONTENTION: {
    shortTag: '系统繁忙',
    title: '数据库短暂繁忙',
    guidance: '并发读写繁忙，系统将自动安全重试，也可稍后手动补发。',
    defaultRetryable: true,
  },
  INTERNAL_ERR: {
    shortTag: '配置异常',
    title: '发货模板或内部配置异常',
    guidance: '请检查发货规则模板或接口配置，并结合下方操作日志排查。',
    defaultRetryable: false,
    ctaLabel: '检查规则',
    ctaKind: 'rules',
  },
}

export interface ErrorCategoryDiagnosis {
  category: string
  code: string
  shortTag: string
  title: string
  guidance: string
  retryable: boolean
  failedStage: string
  retryCount: number
  rawDetail: string | null
  ctaLabel?: string
  ctaKind?: 'accounts' | 'items_unbound' | 'stock' | 'suppliers' | 'rules' | 'chat'
}

function inferCategoryFromRawError(rawError?: string | null): string {
  const err = (rawError || '').trim()
  if (!err) return ''
  if (/rgv587|user_validate|滑块|风控|频控/i.test(err)) return 'RISK_RGV587'
  if (/cookie|登录已过期|session|失效|掉线|未登录|auth_expired/i.test(err)) return 'AUTH_EXPIRED'
  if (/未匹配|未绑定|no matching product|product not found|未关联商品|rule_unbound/i.test(err)) {
    return 'RULE_UNBOUND'
  }
  if (/库存不足|没有可用卡密|可用库存不足|out_of_stock|empty stock|no available stock|stock_insufficient/i.test(err)) {
    return 'STOCK_INSUFFICIENT'
  }
  if (/price_inversion|倒挂|利润不足|低于最低利润|margin|insufficient_balance|余额不足|cost_inverted/i.test(err)) {
    return 'SUPPLIER_COST_INVERTED'
  }
  if (/im_send_rejected|敏感词|拒绝发送|conversation_id/i.test(err)) return 'IM_SEND_REJECTED'
  if (/websocket|ws|未连接|连接断开|im_ws|im_disconnected/i.test(err)) return 'IM_DISCONNECTED'
  if (/timeout|deadline|超时/i.test(err)) return 'SUPPLIER_TIMEOUT'
  if (/trade_closed|refunding|状态不匹配|consign/i.test(err)) return 'CONSIGN_STATUS_MISMATCH'
  if (/sqlite_busy|database is locked/i.test(err)) return 'DB_CONTENTION'
  return ''
}

export function getConciseErrorTag(
  errorCategory?: string | null,
  rawError?: string | null
): string | null {
  const catKey = ((errorCategory || '').trim().toUpperCase()) || inferCategoryFromRawError(rawError)
  if (catKey && ERROR_CATEGORY_META[catKey]) {
    return ERROR_CATEGORY_META[catKey].shortTag
  }
  if ((rawError || '').trim()) {
    return '履约异常'
  }
  return null
}

export function formatFulfillmentErrorPlain(
  rawError?: string | null,
  errorCategory?: string | null
): string | null {
  const catKey = ((errorCategory || '').trim().toUpperCase()) || inferCategoryFromRawError(rawError)
  if (catKey && ERROR_CATEGORY_META[catKey]) {
    return ERROR_CATEGORY_META[catKey].title
  }
  const err = (rawError || '').trim()
  if (!err) return null
  return err
}

export function diagnoseOrderError(order: OrderRecord | null | undefined): ErrorCategoryDiagnosis | null {
  if (!order) return null
  const fs = (order.fulfillment_status || '').trim().toLowerCase()
  const rawCat = (order.error_category || '').trim().toUpperCase()
  const rawErr = (order.fulfillment_error || '').trim()

  if (!rawCat && !rawErr && fs !== 'failed' && fs !== 'delivery_pending' && fs !== 'webhook_pending') {
    return null
  }

  const effectiveCat = rawCat || inferCategoryFromRawError(rawErr)
  const meta = effectiveCat ? ERROR_CATEGORY_META[effectiveCat] : undefined

  if (meta) {
    const retryable =
      order.retryable !== undefined && order.retryable !== null
        ? Boolean(order.retryable)
        : meta.defaultRetryable
    return {
      category: effectiveCat,
      code: (order.error_code || '').trim(),
      shortTag: meta.shortTag,
      title: meta.title,
      guidance: meta.guidance,
      retryable,
      failedStage: (order.failed_stage || '').trim(),
      retryCount: Number(order.retry_count ?? 0),
      rawDetail: rawErr || null,
      ctaLabel: meta.ctaLabel,
      ctaKind: meta.ctaKind,
    }
  }

  if (fs === 'delivery_pending') {
    return {
      category: 'IM_DISCONNECTED',
      code: (order.error_code || '').trim(),
      shortTag: '待补推消息',
      title: '发货内容已锁定，待补推消息或同步平台发货',
      guidance: '卡密或货源内容已安全锁定，点击补发直接重推消息，不会重复扣减库存。',
      retryable: true,
      failedStage: (order.failed_stage || 'im').trim(),
      retryCount: Number(order.retry_count ?? 0),
      rawDetail: rawErr || null,
    }
  }

  if (fs === 'webhook_pending') {
    return {
      category: 'SUPPLIER_TIMEOUT',
      code: (order.error_code || '').trim(),
      shortTag: '等待回调',
      title: '外部接口处理中，等待回调',
      guidance: '已向外部接口发起请求，正在等待返回发货内容，也可手动补发重试。',
      retryable: true,
      failedStage: (order.failed_stage || 'supplier').trim(),
      retryCount: Number(order.retry_count ?? 0),
      rawDetail: rawErr || null,
    }
  }

  return {
    category: effectiveCat || 'INTERNAL_ERR',
    code: (order.error_code || '').trim(),
    shortTag: '履约受阻',
    title: '自动发货受阻',
    guidance: formatFulfillmentErrorPlain(rawErr) || '请结合下方操作日志排查原因后点击补发。',
    retryable: Boolean(order.retryable),
    failedStage: (order.failed_stage || '').trim(),
    retryCount: Number(order.retry_count ?? 0),
    rawDetail: rawErr || null,
    ctaLabel: '检查规则',
    ctaKind: 'rules',
  }
}

export interface OrderPriorityMeta {
  tier: 0 | 1 | 2 | 3 | 4 | 5
  tone: 'danger' | 'warning' | 'normal'
  isOverduePaid: boolean
}

export function getOrderPriorityMeta(
  order: OrderRecord,
  nowMs: number = Date.now()
): OrderPriorityMeta {
  const cat = classifyOrderTab(order.status)
  const statusLower = (order.status || '').trim().toLowerCase()
  const isRefundedTerminal = statusLower === 'refunded' || statusLower === '已退款'
  const isTerminal = cat === 'closed' || isRefundedTerminal
  const fs = (order.fulfillment_status || 'pending').trim().toLowerCase()

  if (!isTerminal && fs === 'failed') {
    return { tier: 0, tone: 'danger', isOverduePaid: false }
  }
  if (!isTerminal && (fs === 'delivery_pending' || fs === 'webhook_pending')) {
    return { tier: 1, tone: 'warning', isOverduePaid: false }
  }
  if (cat === 'refund' && !isRefundedTerminal) {
    return { tier: 2, tone: 'danger', isOverduePaid: false }
  }
  if (!isTerminal && !Boolean(order.is_history) && cat === 'pending_ship' && (fs === 'pending' || !fs)) {
    const paidMs = parseApiTimestampMs(order.paid_at || order.order_created_at)
    const isOverduePaid = paidMs > 0 && nowMs - paidMs >= 120_000
    return { tier: 3, tone: 'warning', isOverduePaid }
  }
  if (!isTerminal && fs === 'processing') {
    return { tier: 4, tone: 'warning', isOverduePaid: false }
  }
  return { tier: 5, tone: 'normal', isOverduePaid: false }
}

export function compareOrdersAbnormalFirst(
  a: OrderRecord,
  b: OrderRecord,
  nowMs: number = Date.now()
): number {
  const pa = getOrderPriorityMeta(a, nowMs)
  const pb = getOrderPriorityMeta(b, nowMs)
  if (pa.tier !== pb.tier) {
    return pa.tier - pb.tier
  }

  if (pa.tier === 3) {
    if (pa.isOverduePaid !== pb.isOverduePaid) {
      return pa.isOverduePaid ? -1 : 1
    }
    const tsA = parseApiTimestampMs(a.paid_at || a.order_created_at)
    const tsB = parseApiTimestampMs(b.paid_at || b.order_created_at)
    if (tsA > 0 && tsB > 0 && tsA !== tsB) {
      return tsA - tsB
    }
    return b.id - a.id
  }

  if (pa.tier < 5) {
    const tsA = parseApiTimestampMs(a.last_error_at || a.paid_at || a.order_created_at)
    const tsB = parseApiTimestampMs(b.last_error_at || b.paid_at || b.order_created_at)
    if (tsA > 0 && tsB > 0 && tsA !== tsB) {
      return tsA - tsB
    }
    return b.id - a.id
  }

  const tsA = parseApiTimestampMs(a.order_created_at || a.paid_at)
  const tsB = parseApiTimestampMs(b.order_created_at || b.paid_at)
  if (tsA !== tsB) {
    return tsB - tsA
  }
  return b.id - a.id
}

export interface FulfillmentStatusMeta {
  label: string
  stageSummary: string
  variant: StatusBadgeVariant
  tone: StatusTone
  dot?: boolean
  pulse?: boolean
  needsRecovery: boolean
  isPreparedPending: boolean
}

export function getFulfillmentStatusMeta(
  order: Pick<OrderRecord, 'status' | 'fulfillment_status' | 'is_history'>
): FulfillmentStatusMeta {
  const fs = (order.fulfillment_status || 'pending').trim().toLowerCase()
  const toneMeta = getFulfillmentStatusToneMeta(order)
  const variantMap: Record<StatusTone, StatusBadgeVariant> = {
    success: 'success',
    warning: 'warning',
    danger: 'destructive',
    neutral: 'secondary',
  }

  return {
    label: toneMeta.label,
    stageSummary: toneMeta.description || '等待自动发货处理',
    variant: variantMap[toneMeta.tone],
    tone: toneMeta.tone,
    dot: toneMeta.dot,
    pulse: toneMeta.pulse,
    needsRecovery:
      fs === 'failed' ||
      fs === 'delivery_pending' ||
      fs === 'webhook_pending' ||
      (fs === 'pending' && toneMeta.tone === 'warning'),
    isPreparedPending: fs === 'delivery_pending',
  }
}

const LOG_EVENT_LABELS: Record<string, string> = {
  ORDER_SYNCED: '订单同步入库',
  SKU_MATCHED: '匹配发货规则与规格',
  IDEMPOTENCY_CLAIMED: '抢占幂等锁',
  STOCK_LOCKED: '锁定本地卡密',
  SUPPLIER_PURCHASED: '上游货源取货',
  IM_MSG_SENT: '私信发送发货内容',
  PLATFORM_SHIPPED: '平台确认发货',
  STOCK_COMMITTED: '卡密核销完成',
  STOCK_ROLLED_BACK: '回滚释放锁定卡密',
  FULFILL_FAILED: '自动发货受阻',
  MANUAL_RETRY: '手动触发补发',
  NUDGE_SENT: '发送收货提醒',
  AUTO_RATED: '自动回评',
  REFUND_ALERT: '触发退款售后告警',
}

const LOG_ACTOR_LABELS: Record<string, string> = {
  system_ws: '消息推送',
  scheduler: '定时巡检',
  admin: '手动操作',
  webhook: '渠道回调',
  watchdog: '缺货巡检',
  system: '系统自动',
}

function formatLogEventLabel(eventType: string): string {
  const key = (eventType || '').trim().toUpperCase()
  return LOG_EVENT_LABELS[key] || eventType || '履约事件'
}

function formatLogActorLabel(actor: string): string {
  const key = (actor || '').trim().toLowerCase()
  return LOG_ACTOR_LABELS[key] || actor || '系统'
}

function parseLogMetadata(raw?: string): Record<string, unknown> | null {
  const trimmed = (raw || '').trim()
  if (!trimmed || trimmed === '{}' || trimmed === 'null') return null
  try {
    const parsed = JSON.parse(trimmed) as unknown
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const obj = parsed as Record<string, unknown>
      return Object.keys(obj).length > 0 ? obj : null
    }
    return null
  } catch {
    return { detail: trimmed }
  }
}

export interface OrderNudgeDialogProps {
  order: OrderRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function OrderNudgeDialog({ order, open, onOpenChange }: OrderNudgeDialogProps) {
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [nudgeText, setNudgeText] = useState('')
  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewNote, setPreviewNote] = useState('')

  useEffect(() => {
    if (!open || !order) return
    let cancelled = false
    setPreviewLoading(true)
    setPreviewNote('')
    setNudgeText('')
    apiClient
      .nudgeOrder(order.id, { dry_run: true })
      .then((res) => {
        if (cancelled) return
        setNudgeText(res.nudge_text || '')
        setPreviewNote(res.message || '')
      })
      .catch((err) => {
        if (cancelled) return
        toast.error(errorMessage(err, '生成提醒话术失败'))
      })
      .finally(() => {
        if (!cancelled) setPreviewLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [open, order])

  const sendMutation = useMutation({
    mutationFn: () => {
      if (!order) throw new Error('未选择订单')
      return apiClient.nudgeOrder(order.id, {
        dry_run: false,
        custom_text: nudgeText.trim() || undefined,
      })
    },
    onSuccess: (res) => {
      void queryClient.invalidateQueries({ queryKey: ['orders'] })
      if (order?.id) {
        void queryClient.invalidateQueries({ queryKey: ['order-logs', order.id] })
      }
      if (res.sent) {
        toast.success(res.message || '收货提醒已发送给买家')
        onOpenChange(false)
      } else {
        toast.info(res.message || '提醒未发送')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '发送提醒失败')),
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg overscroll-contain">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <MessageSquareHeart className="size-4 text-muted-foreground" />
            提醒收货
          </DialogTitle>
          <DialogDescription>
            买家 {order?.buyer_nick || order?.buyer_id} · 订单 {order?.order_no}
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3 py-1">
          {order?.nudge_sent_at && (
            <div className="rounded-md border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
              该订单已于 {formatDateTime(order.nudge_sent_at)} 发送过提醒，请确认是否再次发送。
            </div>
          )}

          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <Label htmlFor="order-nudge-text" className="text-xs font-medium">
                提醒内容（可按需修改）
              </Label>
              {previewLoading && (
                <span className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                  <Loader2 className="size-3 animate-spin" /> 生成预览中…
                </span>
              )}
            </div>
            <Textarea
              id="order-nudge-text"
              rows={4}
              disabled={previewLoading}
              value={nudgeText}
              onChange={(e) => setNudgeText(e.target.value)}
              placeholder="您好，商品已发出，如使用正常请协助确认收货，有问题随时留言联系。"
            />
            {previewNote && (
              <p className="text-[11px] text-muted-foreground">{previewNote}</p>
            )}
          </div>
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={
              previewLoading ||
              sendMutation.isPending ||
              (order ? isLocked(`nudge:${order.id}`) : false) ||
              !nudgeText.trim()
            }
            onClick={() => {
              if (!order) return
              void runLocked(`nudge:${order.id}`, async () => {
                try {
                  await sendMutation.mutateAsync()
                } catch {
                  // handled by sendMutation.onError
                }
              })
            }}
          >
            {sendMutation.isPending || (order ? isLocked(`nudge:${order.id}`) : false) ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Send className="size-3.5" />
            )}
            发送提醒
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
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
    order && stockLockState === 'locked' && !Boolean(order.msg_sent)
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
                </div>
              </section>

              {/* SECTION 2: Structured Error Diagnosis Card */}
              {showDiagnosticCard && (
                <section
                  role="region"
                  aria-label="异常诊断"
                  className={cn(
                    'rounded-lg border border-l-2 p-3.5 space-y-2.5 text-xs',
                    fsLower === 'failed'
                      ? 'border-rose-200/90 border-l-rose-500 bg-rose-50/60 dark:border-rose-500/30 dark:border-l-rose-400 dark:bg-rose-500/10'
                      : 'border-amber-200/90 border-l-amber-500 bg-amber-50/70 dark:border-amber-500/30 dark:border-l-amber-400 dark:bg-amber-500/10'
                  )}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-1.5 font-semibold text-foreground">
                      <AlertTriangle
                        className={cn(
                          'size-3.5 shrink-0',
                          fsLower === 'failed'
                            ? 'text-rose-700 dark:text-rose-400'
                            : 'text-amber-700 dark:text-amber-400'
                        )}
                      />
                      <span>{diagnosis?.title || fulfillmentMeta?.label || '履约异常'}</span>
                    </div>

                    <div className="flex flex-wrap items-center gap-1.5">
                      {diagnosis && (
                        <StatusBadge
                          tone={diagnosis.retryable ? 'warning' : 'danger'}
                          label={diagnosis.retryable ? '可自动重试' : '需修复后补发'}
                        />
                      )}
                      {diagnosis && diagnosis.retryCount > 0 && (
                        <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground tabular-nums">
                          重试 {diagnosis.retryCount} 次
                        </span>
                      )}
                    </div>
                  </div>

                  <p className="leading-relaxed text-muted-foreground">
                    {diagnosis?.guidance || fulfillmentMeta?.stageSummary}
                  </p>

                  <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      {diagnosis?.ctaLabel && diagnosis?.ctaKind && (
                        <Button
                          type="button"
                          size="sm"
                          variant="default"
                          className="h-7 px-2.5 text-xs"
                          onClick={() => handleDiagnosisFixAction(diagnosis.ctaKind)}
                        >
                          <Wrench className="size-3" />
                          {diagnosis.ctaLabel}
                        </Button>
                      )}

                      {diagnosis?.category === 'IM_SEND_REJECTED' && canOpenChat && (
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          className="h-7 px-2.5 text-xs"
                          onClick={handleOpenBuyerChat}
                        >
                          <MessageCircle className="size-3" />
                          手动私信
                        </Button>
                      )}

                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="h-7 px-2.5 text-xs"
                        disabled={isFulfillDisabled}
                        onClick={() => handleRequestLiveFulfill(true)}
                      >
                        {isLiveFulfillBusy ? (
                          <Loader2 className="size-3 animate-spin" />
                        ) : (
                          <RefreshCw className="size-3" />
                        )}
                        立即补发
                      </Button>
                    </div>

                    {(diagnosis?.category || diagnosis?.rawDetail) && (
                      <button
                        type="button"
                        onClick={() => setShowDiagRaw((v) => !v)}
                        className="inline-flex items-center gap-0.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                      >
                        {showDiagRaw ? (
                          <ChevronDown className="size-3" />
                        ) : (
                          <ChevronRight className="size-3" />
                        )}
                        技术错误码
                      </button>
                    )}
                  </div>

                  {showDiagRaw && (diagnosis?.category || diagnosis?.rawDetail) && (
                    <div className="rounded border border-border bg-background/90 px-2.5 py-2 font-mono text-[11px] text-muted-foreground space-y-0.5 break-all">
                      {diagnosis?.category && (
                        <div>
                          分类：{diagnosis.category}
                          {diagnosis.code && diagnosis.code !== diagnosis.category
                            ? ` (${diagnosis.code})`
                            : ''}
                          {diagnosis.failedStage ? ` · 阶段 ${diagnosis.failedStage}` : ''}
                        </div>
                      )}
                      {diagnosis?.rawDetail && <div>详情：{diagnosis.rawDetail}</div>}
                    </div>
                  )}
                </section>
              )}

              {/* Dry-run / Action Result Preview */}
              {dryRunResult && (
                <div className="rounded-lg border border-border bg-muted/25 p-3 text-xs space-y-1.5">
                  <div className="flex items-center justify-between font-medium">
                    <span>{dryRunResult.dry_run ? '模拟预览结果' : '执行结果'}</span>
                    <StatusBadge
                      tone={dryRunResult.ok ? 'success' : 'danger'}
                      label={dryRunResult.ok ? '成功' : '异常'}
                    />
                  </div>
                  <p className="text-muted-foreground">{dryRunResult.message}</p>
                  {dryRunResult.preview && (
                    <pre className="max-h-36 overflow-auto rounded border border-border bg-background p-2 font-mono text-[11px]">
                      {JSON.stringify(dryRunResult.preview, null, 2)}
                    </pre>
                  )}
                </div>
              )}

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
              <section
                aria-label="全链路操作日志"
                className="rounded-lg border border-border bg-card p-3.5 space-y-3 text-xs"
              >
                <div className="flex items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground tabular-nums">
                    全链路操作日志 ({logs.length})
                  </h3>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="h-7 px-2 text-[11px] text-muted-foreground hover:text-foreground"
                    disabled={orderLogsQuery.isFetching}
                    onClick={() => void orderLogsQuery.refetch()}
                  >
                    <RefreshCw
                      className={cn('size-3', orderLogsQuery.isFetching && 'animate-spin')}
                    />
                    刷新
                  </Button>
                </div>

                {/* Compact Platform Milestone Strip */}
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-border pb-2.5 text-[11px] text-muted-foreground">
                  {order.order_created_at && (
                    <span>
                      拍下{' '}
                      <span className="font-mono text-foreground tabular-nums">
                        {formatDateTime(order.order_created_at)}
                      </span>
                    </span>
                  )}
                  {order.paid_at && (
                    <span>
                      付款{' '}
                      <span className="font-mono text-foreground tabular-nums">
                        {formatDateTime(order.paid_at)}
                      </span>
                    </span>
                  )}
                  {order.shipped_at && (
                    <span>
                      发货{' '}
                      <span className="font-mono text-foreground tabular-nums">
                        {formatDateTime(order.shipped_at)}
                      </span>
                    </span>
                  )}
                  {order.completed_at && (
                    <span>
                      收货{' '}
                      <span className="font-mono text-foreground tabular-nums">
                        {formatDateTime(order.completed_at)}
                      </span>
                    </span>
                  )}
                </div>

                {orderLogsQuery.isLoading ? (
                  <div className="space-y-2 py-1">
                    <Skeleton className="h-11 w-full rounded-md" />
                    <Skeleton className="h-11 w-full rounded-md" />
                  </div>
                ) : logs.length === 0 ? (
                  <div className="flex items-center gap-2 py-4 text-muted-foreground">
                    <History className="size-3.5 shrink-0" />
                    <span>暂无操作日志记录</span>
                  </div>
                ) : (
                  <ol className="relative ml-2 space-y-3 border-l border-border pl-4">
                    {logs.map((log) => {
                      const statusNorm = (log.status || 'ok').toLowerCase()
                      const dotCls =
                        statusNorm === 'error'
                          ? 'bg-rose-500'
                          : statusNorm === 'warn'
                            ? 'bg-amber-500'
                            : 'bg-emerald-500'
                      const metaObj = parseLogMetadata(log.metadata_json)
                      const isMetaOpen = Boolean(expandedLogIds[log.id])
                      const errTag = log.error_category
                        ? getConciseErrorTag(log.error_category)
                        : null

                      return (
                        <li key={log.id} className="relative space-y-1">
                          <span
                            aria-hidden="true"
                            className={cn(
                              'absolute -left-[20.5px] top-1.5 size-2 rounded-full ring-2 ring-card',
                              dotCls
                            )}
                          />
                          <div className="flex flex-wrap items-center justify-between gap-1.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="font-medium text-foreground">
                                {formatLogEventLabel(log.event_type)}
                              </span>
                              <Badge
                                variant="secondary"
                                className="h-4 px-1.5 text-[10px] font-normal"
                              >
                                {formatLogActorLabel(log.actor)}
                              </Badge>
                              {log.duration_ms > 0 && (
                                <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground tabular-nums">
                                  {log.duration_ms}ms
                                </span>
                              )}
                              {errTag && (
                                <StatusBadge
                                  tone="danger"
                                  label={errTag}
                                  className="px-1.5 py-0 text-[10px]"
                                />
                              )}
                            </div>
                            <span className="font-mono text-[11px] text-muted-foreground tabular-nums">
                              {formatDateTime(log.created_at)}
                            </span>
                          </div>

                          {log.summary && (
                            <p
                              className={cn(
                                'leading-relaxed break-words',
                                statusNorm === 'error'
                                  ? 'font-medium text-rose-700 dark:text-rose-300'
                                  : 'text-muted-foreground'
                              )}
                            >
                              {log.summary}
                            </p>
                          )}

                          {(metaObj || log.error_category) && (
                            <div>
                              <button
                                type="button"
                                aria-expanded={isMetaOpen}
                                onClick={() =>
                                  setExpandedLogIds((prev) => ({
                                    ...prev,
                                    [log.id]: !prev[log.id],
                                  }))
                                }
                                className="inline-flex items-center gap-0.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                              >
                                {isMetaOpen ? (
                                  <ChevronDown className="size-3" />
                                ) : (
                                  <ChevronRight className="size-3" />
                                )}
                                {isMetaOpen ? '收起参数' : '详情参数'}
                              </button>
                              {isMetaOpen && (
                                <pre className="mt-1 max-h-36 overflow-auto rounded-md border border-border bg-muted/35 p-2 font-mono text-[11px] text-foreground">
                                  {JSON.stringify(
                                    {
                                      ...(log.error_category
                                        ? {
                                            error_category: log.error_category,
                                            ...(log.error_code
                                              ? { error_code: log.error_code }
                                              : {}),
                                          }
                                        : {}),
                                      ...(metaObj ?? {}),
                                    },
                                    null,
                                    2
                                  )}
                                </pre>
                              )}
                            </div>
                          )}
                        </li>
                      )
                    })}
                  </ol>
                )}
              </section>

              {/* SECTION 5: Collapsible Cost & Advanced Controls */}
              <div className="rounded-lg border border-border bg-card">
                <button
                  type="button"
                  aria-expanded={showAdvancedOps}
                  onClick={() => setShowAdvancedOps((prev) => !prev)}
                  className="flex min-h-10 w-full items-center justify-between gap-2 px-3.5 py-2.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  <span>成本记账与调试操作</span>
                  {showAdvancedOps ? (
                    <ChevronDown className="size-4 shrink-0" />
                  ) : (
                    <ChevronRight className="size-4 shrink-0" />
                  )}
                </button>

                {showAdvancedOps && (
                  <div className="space-y-3.5 border-t border-border p-3.5 text-xs">
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 text-xs"
                        disabled={isDryRunFulfillBusy}
                        onClick={() => {
                          void runLocked(dryRunFulfillLockKey, async () => {
                            try {
                              await fulfillMutation.mutateAsync({
                                id: order.id,
                                dry_run: true,
                              })
                            } catch {
                              // handled by onError
                            }
                          })
                        }}
                      >
                        {isDryRunFulfillBusy ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <PackageCheck className="size-3.5" />
                        )}
                        {isDryRunFulfillBusy ? '测试中…' : '模拟发货预览'}
                      </Button>

                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 text-xs"
                        disabled={isShipDisabled}
                        onClick={() => {
                          void runLocked(shipLockKey, async () => {
                            try {
                              await shipMutation.mutateAsync({
                                id: order.id,
                                dry_run: false,
                              })
                            } catch {
                              // handled by onError
                            }
                          })
                        }}
                      >
                        {isShipBusy ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <Truck className="size-3.5" />
                        )}
                        {isShipped || isCompleted || isPendingRate
                          ? '平台已发货'
                          : isShipBusy
                            ? '标记中…'
                            : '仅标记平台发货'}
                      </Button>
                    </div>

                    <div className="space-y-2 rounded-md border border-border bg-muted/20 p-3">
                      <div className="flex items-center justify-between">
                        <span className="font-medium text-foreground">进货成本录入</span>
                        <span className="font-mono tabular-nums text-muted-foreground">
                          {savedCostCny != null && savedCostCny > 0
                            ? formatPrice(savedCostCny)
                            : '未记录'}
                        </span>
                      </div>
                      <div className="flex items-center gap-2">
                        <Select
                          value={costCurrency}
                          onValueChange={(v) => setCostCurrency(v as 'USD' | 'CNY')}
                        >
                          <SelectTrigger aria-label="成本币种" className="h-8 w-[88px] text-xs">
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value="CNY">CNY ¥</SelectItem>
                            <SelectItem value="USD">USD $</SelectItem>
                          </SelectContent>
                        </Select>
                        <Input
                          type="number"
                          step="0.01"
                          min="0"
                          aria-label="进货成本金额"
                          value={costInput}
                          onChange={(e) => setCostInput(e.target.value)}
                          placeholder={costCurrency === 'USD' ? '0.95' : '6.80'}
                          className="h-8 font-mono text-xs"
                        />
                        <Button
                          type="button"
                          size="sm"
                          variant="outline"
                          className="h-8 shrink-0 text-xs"
                          disabled={isCostBusy}
                          onClick={() => {
                            if (isLocked(costLockKey)) return
                            const val = Number(costInput)
                            if (!Number.isFinite(val) || val < 0 || costInput.trim() === '') {
                              toast.error('请输入有效的成本金额')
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
                        >
                          {isCostBusy ? (
                            <Loader2 className="size-3.5 animate-spin" />
                          ) : (
                            <DollarSign className="size-3.5" />
                          )}
                          保存
                        </Button>
                      </div>
                      <Input
                        aria-label="上游采购单号"
                        spellCheck={false}
                        autoComplete="off"
                        value={upstreamOrderIdInput}
                        onChange={(e) => setUpstreamOrderIdInput(e.target.value)}
                        placeholder="上游采购单号（选填）"
                        className="h-8 font-mono text-xs"
                      />
                    </div>
                  </div>
                )}
              </div>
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
