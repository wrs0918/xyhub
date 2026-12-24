import type {
  DeliveryMode,
  DeliveryProduct,
  ProductSupplierBinding,
  SupplierRecord,
} from '@/types/index'
import type { CatalogItem } from '../SuppliersTab'

export interface RulePrefill {
  supplier: SupplierRecord
  item: CatalogItem
}

export interface DryRunResult {
  ok?: boolean
  mode?: string
  dry_run?: boolean
  spent?: boolean
  available?: number
  expired?: number
  message?: string
  upstream_sku?: string
  upstream?: {
    checked?: boolean
    found?: boolean
    name?: string | null
    price?: number | null
    currency?: string | null
    price_cny?: number | null
    cost_cny?: number | null
    stock?: number | null
    in_stock?: boolean | null
  } | null
  amount_cny?: number
  cost_cny?: number | null
  margin_cny?: number | null
  min_profit_cny?: number
  balance?: { amount: number; currency: string } | null
  blocked?: boolean
  blocked_reason?: string | null
  sample_content?: string | null
  preview?: string | null
  warnings?: string[]
  error?: string | null
  canonical_warranty_tier?: string
  canonical_delivery_method?: string
  selected_binding?: {
    binding: ProductSupplierBinding
    supplier_name?: string
    supplier_adapter?: string
    cost_cny?: number | null
    margin_cny?: number | null
  } | null
  binding_evaluations?: Array<{
    binding: ProductSupplierBinding
    supplier_name?: string
    supplier_adapter?: string
    eligible: boolean
    passed: boolean
    blocked_reason?: string
    error?: string
    cost_cny?: number | null
    margin_cny?: number | null
  }>
}

export interface RuleFormState {
  sku_code: string
  name: string
  delivery_mode: DeliveryMode
  delivery_method: string
  delivery_template: string
  title_keywords: string
  low_stock_alert: string
  auto_relist: boolean
  active: boolean
  supplier_id: string
  upstream_sku: string
  margin_guard: boolean
  min_profit_cny: string
  max_cost_cny: string
  warranty_type: string
  auto_downshelf_on_oos: boolean
  oos_strategy: string
  oos_hike_price_cny: string
  auto_reprice_cny: string
  rate_gift_enabled: boolean
  rate_gift_content: string
  rate_gift_buyer_daily_once: boolean
  webhook_url: string
  webhook_method: string
  webhook_headers: string
  webhook_body_template: string
  webhook_response_field: string
  webhook_timeout_sec: string
}

export type ModeFilterKey = 'all' | DeliveryMode

export const MODE_LABELS: Record<
  DeliveryMode,
  {
    shortLabel: string
    cardTitle: string
    desc: string
  }
> = {
  text: {
    shortLabel: '固定内容',
    cardTitle: '固定内容',
    desc: '网盘/教程无限发',
  },
  stock: {
    shortLabel: '卡密库存',
    cardTitle: '一单一码卡密',
    desc: '从库存扣减防重发',
  },
  supplier: {
    shortLabel: '货源代发',
    cardTitle: '上游货源代发',
    desc: '自动进货免囤卡密',
  },
  webhook: {
    shortLabel: 'Webhook',
    cardTitle: '自定义 Webhook',
    desc: '请求外部服务接口',
  },
}

export const PRIMARY_MODES: DeliveryMode[] = ['text', 'stock', 'supplier']

export const BEGINNER_TEMPLATES: Record<DeliveryMode, string> = {
  text: `感谢您的支持，您拍下的商品内容如下：

网盘链接：https://pan.baidu.com/s/请替换为实际链接
提取码：8888
使用说明：打开链接保存后即可使用

温馨提示：虚拟数字商品发货后不支持退款，使用中有问题可随时留言联系。`,
  stock: `感谢您的支持，系统已自动发货，您的专属卡密/账号如下：

{{content}}

温馨提示：请尽快复制保存并激活使用；虚拟商品发货后不支持退款，有问题可随时留言。`,
  supplier: `感谢您的支持，系统已自动发货，您的专属凭证如下：

{{content}}

温馨提示：请尽快登录或激活使用；虚拟商品发货后不支持退款，有问题可随时留言。`,
  webhook: `感谢您的支持，您的自动发货内容如下：

{{content}}

温馨提示：虚拟商品发货后不支持退款，有问题可随时留言。`,
}

export const DEFAULT_TEMPLATE_SET = new Set<string>([
  '感谢购买！您的发货内容如下：\n{{content}}\n\n如有问题请随时联系客服。',
  ...Object.values(BEGINNER_TEMPLATES),
])

export const WARRANTY_OPTIONS = [
  { value: 'first_login', label: '账号类仅保首次登录' },
  { value: 'full_period', label: '全程质保 / 到期包赔' },
  { value: 'redeem_code', label: '激活码 / 兑换码保成功激活' },
  { value: 'custom', label: '按发货话术约定质保' },
  { value: 'none', label: '无额外质保承诺' },
]

export const DELIVERY_METHOD_OPTIONS = [
  { value: 'auto', label: '自动直发 / 通用' },
  { value: 'card', label: '卡密 / 激活码' },
  { value: 'account', label: '成品账号' },
  { value: 'email', label: '邮箱激活 / 代充' },
  { value: 'manual', label: '人工处理' },
]

export const PRODUCT_OOS_STRATEGY_OPTIONS = [
  { value: 'inherit', label: '跟随全局缺货保护设置（推荐）' },
  { value: 'price_hike', label: '缺货改 ¥999 防误拍；成本上涨按比例跟价' },
  { value: 'downshelf', label: '缺货自动下架（补货重上）；成本上涨按比例跟价' },
  { value: 'alert_only', label: '仅发送通知提醒，不改商品' },
]

export const BLOCKED_REASON_MAP: Record<string, string> = {
  out_of_stock: '上游缺货或卡密已发完',
  not_found: '上游查无此商品编号',
  price_inversion: '上游涨价导致利润低于防亏底线，系统已自动拦截',
  lookup_failed: '查询上游价格失败，为防亏本已自动拦截',
  requires_email: '该商品需要买家提供邮箱参数才能开通',
  insufficient_balance: '上游货源账户余额不足，请先充值',
  supplier_disabled: '该上游货源已被停用',
  auth_failed: '上游货源密钥认证失败',
}

export const EMPTY_FORM: RuleFormState = {
  sku_code: '',
  name: '',
  delivery_mode: 'text',
  delivery_method: 'auto',
  delivery_template: BEGINNER_TEMPLATES.text,
  title_keywords: '',
  low_stock_alert: '5',
  auto_relist: true,
  active: true,
  supplier_id: '',
  upstream_sku: '',
  margin_guard: true,
  min_profit_cny: '3',
  max_cost_cny: '',
  warranty_type: 'redeem_code',
  auto_downshelf_on_oos: true,
  oos_strategy: 'inherit',
  oos_hike_price_cny: '999',
  auto_reprice_cny: '',
  rate_gift_enabled: false,
  rate_gift_content: '',
  rate_gift_buyer_daily_once: true,
  webhook_url: '',
  webhook_method: 'POST',
  webhook_headers: '{}',
  webhook_body_template: '{"order_no":"{order_no}","sku":"{sku_code}"}',
  webhook_response_field: 'data.content',
  webhook_timeout_sec: '15',
}

export function generateAutoSkuCode(): string {
  const suffix = Date.now().toString(36).slice(-5).toUpperCase()
  return `RULE-${suffix}`
}

export function appendContentPlaceholder(tpl: string): string {
  const trimmed = tpl.trimEnd()
  return trimmed ? `${trimmed}\n\n{{content}}` : '{{content}}'
}

export function buildPrefillForm(prefill: RulePrefill): RuleFormState {
  const curr = (prefill.item.currency || prefill.supplier.delivery_profile?.currency || 'USD')
    .trim()
    .toUpperCase()
  const fx =
    curr === 'CNY'
      ? 1
      : prefill.supplier.delivery_profile?.fx && prefill.supplier.delivery_profile.fx > 0
        ? prefill.supplier.delivery_profile.fx
        : 7.25
  const costCny =
    prefill.item.price_cny !== null && prefill.item.price_cny !== undefined
      ? prefill.item.price_cny
      : prefill.item.price !== null && prefill.item.price !== undefined
        ? Math.round(prefill.item.price * fx * 100) / 100
        : 10
  const delLower = (prefill.item.delivery_type || '').toLowerCase()
  const detectedWarranty =
    delLower.includes('key') ||
    delLower.includes('code') ||
    delLower.includes('cdk') ||
    delLower.includes('redeem') ||
    delLower.includes('voucher') ||
    delLower.includes('link')
      ? 'redeem_code'
      : 'first_login'
  const baseTemplate = prefill.item.delivery_instructions
    ? `感谢您的支持，您的发货内容如下：\n\n{{content}}\n\n使用说明：${prefill.item.delivery_instructions.slice(0, 300)}\n\n温馨提示：虚拟商品发货后不支持退款，有问题可随时留言。`
    : BEGINNER_TEMPLATES.supplier

  return {
    ...EMPTY_FORM,
    sku_code: `SUP-${prefill.item.sku.replace(/[^a-zA-Z0-9_-]/g, '').slice(0, 24)}`,
    name: prefill.item.name.slice(0, 60),
    delivery_mode: 'supplier',
    delivery_method: detectedWarranty === 'redeem_code' ? 'card' : 'auto',
    delivery_template: baseTemplate,
    supplier_id: String(prefill.supplier.id),
    upstream_sku: prefill.item.sku,
    margin_guard: true,
    min_profit_cny: '5',
    max_cost_cny: String(Math.ceil(costCny * 1.2 * 100) / 100),
    warranty_type: detectedWarranty,
    auto_downshelf_on_oos: true,
  }
}

export function buildEditForm(p: DeliveryProduct): RuleFormState {
  return {
    sku_code: p.sku_code || '',
    name: p.name || '',
    delivery_mode: p.delivery_mode || 'stock',
    delivery_method: p.delivery_method || 'auto',
    delivery_template: p.delivery_template || '',
    title_keywords: (p.title_keywords || []).join(', '),
    low_stock_alert: String(p.low_stock_threshold ?? p.low_stock_alert ?? 5),
    auto_relist: Boolean(p.auto_relist),
    active: Boolean(p.active),
    supplier_id: p.supplier_id ? String(p.supplier_id) : '',
    upstream_sku: p.upstream_sku || '',
    margin_guard: p.margin_guard ?? true,
    min_profit_cny: String(p.min_profit_cny ?? 0),
    max_cost_cny:
      p.max_cost_cny !== null && p.max_cost_cny !== undefined ? String(p.max_cost_cny) : '',
    warranty_type: p.warranty_type || 'first_login',
    auto_downshelf_on_oos: p.auto_downshelf_on_oos ?? true,
    oos_strategy: p.oos_strategy || 'inherit',
    oos_hike_price_cny:
      p.oos_hike_price_cny !== undefined && p.oos_hike_price_cny > 0
        ? String(p.oos_hike_price_cny)
        : '999',
    auto_reprice_cny:
      p.auto_reprice_cny !== undefined && p.auto_reprice_cny > 0
        ? String(p.auto_reprice_cny)
        : '',
    rate_gift_enabled: Boolean(p.rate_gift_enabled),
    rate_gift_content: p.rate_gift_content || '',
    rate_gift_buyer_daily_once: p.rate_gift_buyer_daily_once ?? true,
    webhook_url: p.webhook_url || '',
    webhook_method: p.webhook_method || 'POST',
    webhook_headers:
      p.webhook_headers && Object.keys(p.webhook_headers).length > 0
        ? JSON.stringify(p.webhook_headers, null, 2)
        : '{}',
    webhook_body_template: p.webhook_body_template || '',
    webhook_response_field: p.webhook_response_field || '',
    webhook_timeout_sec: String(p.webhook_timeout_sec ?? 15),
  }
}
