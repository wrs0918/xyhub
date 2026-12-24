import type {
  Account,
  ExposureDiagnosis,
  OrderRecord,
} from '@/types/index'

export type StatusTone = 'success' | 'warning' | 'danger' | 'neutral'

export interface StatusMeta {
  tone: StatusTone
  label: string
  shortLabel: string
  description?: string
  plainAdvice?: string
  dot?: boolean
  pulse?: boolean
}

/**
 * Semantic 3+1 status visual classes passing WCAG AA (>= 4.5:1)
 * across both Light and Dark themes.
 */
export const STATUS_TONE_CLASSES: Record<StatusTone, string> = {
  success:
    'bg-emerald-500/10 text-emerald-800 border-emerald-600/20 dark:bg-emerald-500/18 dark:text-emerald-200 dark:border-emerald-400/30',
  warning:
    'bg-amber-500/12 text-amber-800 border-amber-600/25 dark:bg-amber-500/18 dark:text-amber-200 dark:border-amber-400/30',
  danger:
    'bg-rose-500/10 text-rose-800 border-rose-600/25 dark:bg-rose-500/20 dark:text-rose-200 dark:border-rose-400/30',
  neutral:
    'bg-slate-100/90 text-slate-700 border-slate-200/90 dark:bg-slate-700/45 dark:text-slate-200 dark:border-slate-600/60',
}

export const STATUS_DOT_CLASSES: Record<StatusTone, string> = {
  success: 'bg-emerald-600 dark:bg-emerald-400',
  warning: 'bg-amber-600 dark:bg-amber-400',
  danger: 'bg-rose-600 dark:bg-rose-400',
  neutral: 'bg-slate-500 dark:bg-slate-400',
}

export function getOrderStatusToneMeta(
  statusOrOrder: string | Pick<OrderRecord, 'status'> | null | undefined
): StatusMeta {
  const raw =
    typeof statusOrOrder === 'string'
      ? statusOrOrder
      : (statusOrOrder?.status ?? '')
  const s = raw.trim().toLowerCase()

  if (s === 'refunded' || s === '已退款' || s === '退款成功') {
    return {
      tone: 'neutral',
      label: '已退款·交易关闭',
      shortLabel: '已退款',
    }
  }
  if (/refund|dispute|after_sale|aftersale|退款|退货|售后/.test(s)) {
    return {
      tone: 'danger',
      label: '退款售后',
      shortLabel: '退款售后',
      dot: true,
      pulse: true,
    }
  }
  if (
    ['shipped', 'delivered', '已发货', '待收货', '卖家已发货', '等待买家确认收货'].includes(s)
  ) {
    return {
      tone: 'success',
      label: '已发货',
      shortLabel: '已发货',
      dot: true,
    }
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
    return {
      tone: 'warning',
      label: '待发货',
      shortLabel: '待发货',
      dot: true,
    }
  }
  if (['pending_rate', 'wait_rate', 'to_rate', '待评价'].includes(s)) {
    return {
      tone: 'warning',
      label: '待评价',
      shortLabel: '待评价',
      dot: true,
    }
  }
  if (
    ['completed', 'success', 'finished', 'trade_success', 'done', '已完成', '交易成功'].includes(s)
  ) {
    return {
      tone: 'success',
      label: '已完成',
      shortLabel: '已完成',
      dot: true,
    }
  }
  if (
    ['closed', 'cancelled', 'canceled', 'trade_closed', 'timeout', '已关闭', '交易关闭'].includes(s)
  ) {
    return {
      tone: 'neutral',
      label: '已关闭',
      shortLabel: '已关闭',
    }
  }
  if (['pending_pay', 'unpaid', 'pending_payment', '待付款'].includes(s)) {
    return {
      tone: 'neutral',
      label: '待付款',
      shortLabel: '待付款',
    }
  }
  return {
    tone: 'neutral',
    label: raw.trim() || '未知状态',
    shortLabel: raw.trim() || '未知',
  }
}

export function getFulfillmentStatusToneMeta(
  orderOrStatus:
    | string
    | Pick<OrderRecord, 'status' | 'fulfillment_status' | 'is_history'>
    | null
    | undefined
): StatusMeta {
  const fs = (
    typeof orderOrStatus === 'string'
      ? orderOrStatus
      : (orderOrStatus?.fulfillment_status ?? 'pending')
  )
    .trim()
    .toLowerCase()

  const orderStatus =
    typeof orderOrStatus === 'object' && orderOrStatus !== null
      ? (orderOrStatus.status ?? '').trim().toLowerCase()
      : ''
  const isHistory =
    typeof orderOrStatus === 'object' && orderOrStatus !== null
      ? Boolean(orderOrStatus.is_history)
      : false

  if (fs === 'delivered' || fs === 'success' || fs === 'fulfilled') {
    return {
      tone: 'success',
      label: '已发货',
      shortLabel: '已发货',
      description: '发货内容已送达买家并在平台标记发货',
      dot: true,
    }
  }
  if (fs === 'delivery_pending') {
    return {
      tone: 'warning',
      label: '待补推',
      shortLabel: '待补推',
      description: '内容已锁定，待补推私信或确认平台发货（补发不重复扣库存）',
      dot: true,
      pulse: true,
    }
  }
  if (fs === 'webhook_pending') {
    return {
      tone: 'warning',
      label: '待回调',
      shortLabel: '待回调',
      description: '已请求外部接口，等待返回发货内容',
      dot: true,
      pulse: true,
    }
  }
  if (fs === 'processing') {
    return {
      tone: 'warning',
      label: '发货中',
      shortLabel: '发货中',
      description: '系统正在准备发货内容并推送给买家',
      dot: true,
      pulse: true,
    }
  }
  if (fs === 'failed') {
    return {
      tone: 'danger',
      label: '发货受阻',
      shortLabel: '发货受阻',
      description: '自动发货暂停，排查原因后可安全补发',
      dot: true,
      pulse: true,
    }
  }

  if (fs === 'pending') {
    if (isHistory) {
      return {
        tone: 'neutral',
        label: '历史订单',
        shortLabel: '历史订单',
        description: '历史导入订单，不自动触发发货',
      }
    }
    if (
      [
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
      ].includes(orderStatus)
    ) {
      return {
        tone: 'success',
        label: '手动发货',
        shortLabel: '手动发货',
        description: '已在平台手动完成发货',
        dot: true,
      }
    }
    if (
      [
        'pending_pay',
        'unpaid',
        'pending_payment',
        '待付款',
        'closed',
        'cancelled',
        'canceled',
        'trade_closed',
        'timeout',
        '已关闭',
        '交易关闭',
        'refunded',
        '已退款',
      ].includes(orderStatus)
    ) {
      const isUnpaid = ['pending_pay', 'unpaid', 'pending_payment', '待付款'].includes(
        orderStatus
      )
      return {
        tone: 'neutral',
        label: isUnpaid ? '待付款' : '无需发货',
        shortLabel: isUnpaid ? '待付款' : '无需发货',
        description: isUnpaid
          ? '等待买家完成付款后触发发货'
          : '交易已关闭或已退款，无需发货',
      }
    }
    return {
      tone: 'warning',
      label: '待发货',
      shortLabel: '待发货',
      description: '买家已付款，等待匹配规则自动发货',
      dot: true,
    }
  }

  return {
    tone: 'neutral',
    label: fs || '待发货',
    shortLabel: fs || '待发货',
    description: '等待自动发货处理',
  }
}

export function getStockStatusToneMeta(
  statusOrSummary:
    | 'available'
    | 'locked'
    | 'consumed'
    | 'expired'
    | 'low_stock'
    | 'zero_stock'
    | string
    | { available: number; threshold?: number }
    | null
    | undefined
): StatusMeta {
  if (typeof statusOrSummary === 'object' && statusOrSummary !== null) {
    const avail = Number(statusOrSummary.available ?? 0)
    const threshold = Math.max(1, Number(statusOrSummary.threshold ?? 5))
    if (avail <= 0) {
      return {
        tone: 'danger',
        label: '缺货',
        shortLabel: '缺货 (0)',
        description: '可用卡密已耗尽，需补充库存',
        dot: true,
        pulse: true,
      }
    }
    if (avail <= threshold) {
      return {
        tone: 'warning',
        label: `库存偏低 (${avail})`,
        shortLabel: `余 ${avail}`,
        description: '可用卡密低于预警阈值，建议尽快补货',
        dot: true,
      }
    }
    return {
      tone: 'success',
      label: `可用 ${avail}`,
      shortLabel: `余 ${avail}`,
      description: '可用卡密充足',
      dot: true,
    }
  }

  const s = (statusOrSummary || 'available').trim().toLowerCase()
  switch (s) {
    case 'available':
      return {
        tone: 'success',
        label: '可用',
        shortLabel: '可用',
        dot: true,
      }
    case 'locked':
      return {
        tone: 'warning',
        label: '锁定中',
        shortLabel: '锁定中',
        description: '第一阶段锁定中，待私信与平台发货完成后核销',
        dot: true,
      }
    case 'low_stock':
      return {
        tone: 'warning',
        label: '库存偏低',
        shortLabel: '库存偏低',
        dot: true,
      }
    case 'zero_stock':
      return {
        tone: 'danger',
        label: '缺货',
        shortLabel: '缺货',
        dot: true,
        pulse: true,
      }
    case 'consumed':
    case 'used':
      return {
        tone: 'neutral',
        label: '已核销',
        shortLabel: '已核销',
      }
    case 'expired':
      return {
        tone: 'neutral',
        label: '已过期',
        shortLabel: '已过期',
      }
    default:
      return {
        tone: 'neutral',
        label: s,
        shortLabel: s,
      }
  }
}

export function getAccountStatusToneMeta(
  accountOrStatus:
    | Pick<Account, 'enabled' | 'cookie_status' | 'ws_connected'>
    | string
    | null
    | undefined
): StatusMeta {
  if (typeof accountOrStatus === 'string' || !accountOrStatus) {
    const s = (accountOrStatus || '').trim().toLowerCase()
    if (s === 'valid' || s === 'ok' || s === 'online') {
      return {
        tone: 'success',
        label: '在线',
        shortLabel: '在线',
        dot: true,
      }
    }
    if (s === 'expiring' || s === 'reconnecting' || s === 'warning') {
      return {
        tone: 'warning',
        label: '待续期',
        shortLabel: '待续期',
        dot: true,
      }
    }
    if (s === 'disabled' || s === 'paused' || s === 'inactive') {
      return {
        tone: 'neutral',
        label: '已停用',
        shortLabel: '已停用',
      }
    }
    return {
      tone: 'danger',
      label: s === 'risk_blocked' ? '风控受限' : '离线',
      shortLabel: '离线',
      dot: true,
      pulse: true,
    }
  }

  if (!accountOrStatus.enabled) {
    return {
      tone: 'neutral',
      label: '已停用',
      shortLabel: '已停用',
      description: '账号已手动停用，暂停收发消息与自动发货',
    }
  }

  const cs = (accountOrStatus.cookie_status || '').trim().toLowerCase()
  const cookieInvalid = Boolean(cs && cs !== 'valid' && cs !== 'ok' && cs !== 'expiring')
  if (cookieInvalid) {
    return {
      tone: 'danger',
      label: cs === 'risk_blocked' ? '风控受限' : '离线',
      shortLabel: '离线',
      description: '登录凭证已失效，请扫码重新登录',
      dot: true,
      pulse: true,
    }
  }

  if (cs === 'expiring' || !accountOrStatus.ws_connected) {
    return {
      tone: 'warning',
      label: !accountOrStatus.ws_connected ? '重连中' : '待续期',
      shortLabel: !accountOrStatus.ws_connected ? '重连中' : '待续期',
      description: '后台正在自动保活重连',
      dot: true,
    }
  }

  return {
    tone: 'success',
    label: '在线',
    shortLabel: '在线',
    description: '登录凭证与实时连接正常',
    dot: true,
  }
}

/**
 * Exposure diagnosis status mapping:
 * `hot` maps to `success` green. Zero emojis in labels.
 */
export function getExposureDiagnosisToneMeta(
  diagnosis: ExposureDiagnosis | null | undefined
): StatusMeta {
  const d = (diagnosis || 'healthy').trim().toLowerCase()
  switch (d) {
    case 'exposure_drop':
      return {
        tone: 'danger',
        label: '曝光腰斩',
        shortLabel: '曝光腰斩',
        plainAdvice: '日增曝光/浏览较前3日均值跌落≥50%，请排查屏蔽词或近期改价。',
        dot: true,
        pulse: true,
      }
    case 'hot':
      return {
        tone: 'success',
        label: '热销',
        shortLabel: '热销',
        plainAdvice: '浏览与咨询表现良好，保持每日定时擦亮即可。',
        dot: true,
      }
    case 'low_conversion':
      return {
        tone: 'warning',
        label: '低转化',
        shortLabel: '低转化',
        plainAdvice: '有浏览但转化偏低，建议优化售价、首图或标题描述。',
        dot: true,
      }
    case 'zombie':
      return {
        tone: 'warning',
        label: '低曝光',
        shortLabel: '低曝光',
        plainAdvice: '近期曝光偏低，建议翻新重发以获取新流量。',
        dot: true,
      }
    default:
      return {
        tone: 'success',
        label: '在售',
        shortLabel: '在售',
        plainAdvice: '曝光正常，系统按设定时段自动擦亮。',
        dot: true,
      }
  }
}

export function getShelfStatusToneMeta(
  status: string | null | undefined,
  oosInfo?: { oos_protected?: boolean; pre_oos_price_cny?: number | null }
): StatusMeta {
  const s = (status || '').trim().toLowerCase()
  if (s === 'online' && oosInfo?.oos_protected) {
    const priceNote =
      oosInfo.pre_oos_price_cny != null ? ` (原 ¥${oosInfo.pre_oos_price_cny})` : ''
    return {
      tone: 'warning',
      label: `缺货保护${priceNote}`,
      shortLabel: '缺货保护',
      description: '上游断货或成本倒挂，系统已临时调高售价防止误拍',
      dot: true,
    }
  }

  switch (s) {
    case 'online':
    case 'published':
      return {
        tone: 'success',
        label: '在售',
        shortLabel: '在售',
        dot: true,
      }
    case 'auditing':
    case 'publishing':
    case 'needs_check':
    case 'approved':
      return {
        tone: 'warning',
        label: s === 'publishing' ? '发布中' : '审核中',
        shortLabel: s === 'publishing' ? '发布中' : '审核中',
        dot: true,
      }
    case 'failed':
    case 'rejected':
      return {
        tone: 'danger',
        label: '发布受阻',
        shortLabel: '发布受阻',
        dot: true,
      }
    case 'sold':
      return {
        tone: 'neutral',
        label: '已售出',
        shortLabel: '已售出',
      }
    case 'preset':
      return {
        tone: 'neutral',
        label: '模板',
        shortLabel: '模板',
      }
    case 'draft':
      return {
        tone: 'neutral',
        label: '草稿',
        shortLabel: '草稿',
      }
    case 'offline':
    default:
      return {
        tone: 'neutral',
        label: '已下架',
        shortLabel: '已下架',
      }
  }
}
