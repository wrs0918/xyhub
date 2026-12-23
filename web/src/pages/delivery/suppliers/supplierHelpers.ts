import type { SupplierDeliveryProfile } from '@/types/index'

export interface CatalogItem {
  sku: string
  name: string
  price?: number | null
  currency?: string | null
  price_cny?: number | null
  stock?: number | null
  in_stock?: boolean | null
  requires_email?: boolean
  delivery_type?: string | null
  image_url?: string | null
  product_url?: string | null
  description?: string | null
  delivery_instructions?: string | null
  category?: string | null
  duration?: string | null
  region?: string | null
  warranty?: string | null
  required_params?: string[] | null
  auto_delivery?: boolean | null
  raw?: Record<string, unknown> | null
  supplier_id?: number
  supplier_name?: string
  delivery_profile?: SupplierDeliveryProfile
}

export interface CatalogResponse {
  ok: boolean
  supported?: boolean
  items?: CatalogItem[]
  products?: CatalogItem[]
  total?: number
  total_all?: number
  supplier_count?: number
  errors?: string[]
  fetched_at?: string | null
  error?: string | null
}

export interface SupplierTestResult {
  ok?: boolean
  status_code?: number | null
  latency_ms?: number | null
  amount?: number | null
  currency?: string | null
  balance?: { amount: number; currency: string } | null
  message?: string
  error?: string | null
}

export interface AdapterPreset {
  key: string
  label: string
  description?: string
  default_base_url?: string
  key_label?: string
  config_example?: Record<string, unknown>
}

export const CATALOG_PAGE_SIZE = 50

export const DEFAULT_ADAPTERS: AdapterPreset[] = [
  {
    key: 'generic_http',
    label: '通用 HTTP 货源 (generic_http)',
    description: '通过自定义 JSON 配置对接任意支持 REST API 的上游发卡/代发平台。',
    default_base_url: 'https://api.example.com/v1',
    key_label: 'API Key / Bearer Token',
    config_example: {
      currency: 'CNY',
      fx: 1,
      auth: { type: 'bearer' },
      balance: { path: '/balance', balance_path: 'data.balance' },
    },
  },
]

export function resolveTestBalance(
  res?: SupplierTestResult | null
): { amount: number; currency: string } | null {
  if (!res) return null
  if (res.balance && res.balance.amount !== undefined && res.balance.amount !== null) {
    return res.balance
  }
  if (res.amount !== undefined && res.amount !== null) {
    return { amount: res.amount, currency: res.currency || 'USD' }
  }
  return null
}

export function translateDeliveryType(
  raw?: string | null
): { label: string; detail: string } | null {
  const s = (raw || '').trim()
  if (!s) return null
  const lower = s.toLowerCase()
  if (lower.includes('email') || lower.includes('invite')) {
    return {
      label: '邮箱激活 / 邀请开通',
      detail: '需要提供买家邮箱，上游通过邮件邀请或绑定邮箱开通权益',
    }
  }
  if (lower.includes('manual') || lower.includes('人工')) {
    return {
      label: '人工发货 / 异步处理',
      detail: '上游下单后可能需要人工或异步队列处理，建议配合订单回查',
    }
  }
  if (lower.includes('activation')) {
    return {
      label: '自动激活 / 邀请开通',
      detail: '上游接收目标参数后通过自动工作流完成权益激活',
    }
  }
  if (lower.includes('account') || lower.includes('账号')) {
    return {
      label: '独享/成品账号直发',
      detail: '上游直接返回账号与密码（或带 2FA/邮箱凭证），站内自动发送给买家',
    }
  }
  if (
    lower.includes('key') ||
    lower.includes('code') ||
    lower.includes('cdk') ||
    lower.includes('redeem') ||
    lower.includes('voucher') ||
    lower.includes('卡密')
  ) {
    return {
      label: '激活码 / 卡密秒发',
      detail: '上游直接返回兑换码或序列号，买家按教程自助兑换激活',
    }
  }
  if (lower.includes('link') || lower.includes('url')) {
    return {
      label: '激活链接直发',
      detail: '上游返回专属兑换/激活链接，发送给买家点击即可完成开通',
    }
  }
  if (
    lower.includes('topup') ||
    lower.includes('recharge') ||
    lower.includes('direct') ||
    lower.includes('直充')
  ) {
    return { label: 'API 直充 / 代充', detail: '上游按目标账号/参数直接充值到账' }
  }
  if (
    lower.includes('instant') ||
    lower.includes('auto') ||
    lower.includes('api') ||
    lower.includes('自动')
  ) {
    return { label: 'API 自动秒发', detail: '下单后上游接口实时返回发货凭证，全程自动化交付' }
  }
  return { label: s, detail: `上游标注发货类型：${s}` }
}

export function analyzeDeliveryMode(
  item: CatalogItem,
  profile?: SupplierDeliveryProfile
): {
  tone: 'auto' | 'warning' | 'manual'
  badge: string
  headline: string
  summary: string
} {
  const delLower = (item.delivery_type || '').toLowerCase()
  const hasOrderApi = profile ? profile.has_order_api !== false : true
  const hasExtraParams = Boolean(item.required_params && item.required_params.length > 0)

  if (item.requires_email) {
    return {
      tone: 'warning',
      badge: '需买家邮箱 · 自动下单拦截',
      headline: '需要买家邮箱参数激活（Fail-Closed 保护）',
      summary:
        '该上游商品标记为需要买家邮箱。为防止盲目扣款，自动发货前会拦截未提供邮箱的订单；需向买家收集邮箱后通过参数下单或改为半自动协助开通。',
    }
  }
  if (!hasOrderApi) {
    return {
      tone: 'manual',
      badge: '仅查目录 / 未配下单接口',
      headline: '当前货源未配置自动下单接口 (order.path)',
      summary:
        '该货源当前仅配置了目录查询接口。如需全自动代发，请在编辑货源时补充 order 配置；或手动采购后导入「本地卡密库」实现秒发。',
    }
  }
  if (item.auto_delivery === false || delLower.includes('manual') || delLower.includes('人工')) {
    return {
      tone: 'manual',
      badge: '异步 / 人工发货',
      headline: '上游标注为人工或异步处理商品',
      summary:
        '系统自动提交采购订单后，上游可能返回 pending 状态，待上游处理完成后通过订单回查接口拉取结果并交付给买家。',
    }
  }
  if (hasExtraParams) {
    return {
      tone: 'warning',
      badge: '需附加参数',
      headline: `上游下单需附加参数（${item.required_params?.join(' / ')}）`,
      summary: '创建发货规则时请在规则扩展参数中确认所需字段，确保上游下单参数完整。',
    }
  }
  return {
    tone: 'auto',
    badge: '全自动 API 秒发',
    headline: '买家付款后全自动采购并秒发给买家',
    summary:
      '闲鱼买家付款后，系统自动执行查价/库存/毛利熔断校验，调用上游 API 幂等下单并提取卡密或账号，自动通过闲鱼聊天发送给买家并确认平台发货。',
  }
}

export function resolveCostCny(
  item: CatalogItem,
  profile?: SupplierDeliveryProfile
): number | null {
  if (item.price_cny !== null && item.price_cny !== undefined) {
    return item.price_cny
  }
  if (item.price !== null && item.price !== undefined) {
    const curr = (item.currency || profile?.currency || 'USD').trim().toUpperCase()
    const fx = curr === 'CNY' ? 1 : profile?.fx && profile.fx > 0 ? profile.fx : 7.25
    return Math.round(item.price * fx * 100) / 100
  }
  return null
}

export function isAutoDeliverable(item: CatalogItem, profile?: SupplierDeliveryProfile): boolean {
  if (item.requires_email) return false
  if (item.auto_delivery === false) return false
  if (profile && profile.has_order_api === false) return false
  const delLower = (item.delivery_type || '').toLowerCase()
  if (delLower.includes('manual') || delLower.includes('人工')) return false
  return true
}

export function formatRawValue(val: unknown): string {
  if (val === null || val === undefined) return '—'
  if (typeof val === 'boolean') return val ? '是 (true)' : '否 (false)'
  if (typeof val === 'string') return val
  if (typeof val === 'number') return String(val)
  try {
    return JSON.stringify(val, null, 2)
  } catch {
    return String(val)
  }
}
