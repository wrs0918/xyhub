import type { OrderRecord } from '@/types/index'
import { parseApiTimestampMs } from '@/lib/utils'
import { getFulfillmentStatusToneMeta, type StatusTone } from '@/lib/status-tokens'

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
  if (s === 'refunded' || s === '已退款' || s === '退款成功') {
    return 'closed'
  }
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
  if (!isTerminal && !order.is_history && cat === 'pending_ship' && (fs === 'pending' || !fs)) {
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

export function formatLogEventLabel(eventType: string): string {
  const key = (eventType || '').trim().toUpperCase()
  return LOG_EVENT_LABELS[key] || eventType || '履约事件'
}

export function formatLogActorLabel(actor: string): string {
  const key = (actor || '').trim().toLowerCase()
  return LOG_ACTOR_LABELS[key] || actor || '系统'
}

export function parseLogMetadata(raw?: string): Record<string, unknown> | null {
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
