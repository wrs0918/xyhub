import * as React from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowRight,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Database,
  FlaskConical,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  Trash2,
  Truck,
  Webhook,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { StatusBadge } from '@/components/common/StatusBadge'
import { TemplateVariableEditor } from '@/components/common/TemplateVariableEditor'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { getStockStatusToneMeta } from '@/lib/status-tokens'
import { hasContentPlaceholder, lintTemplate } from '@/lib/template-vars'
import { cn, errorMessage, formatCurrency, formatPrice } from '@/lib/utils'
import type {
  DeliveryMode,
  DeliveryProduct,
  DeliveryProductInput,
  SupplierRecord,
} from '@/types/index'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import type { CatalogItem } from './SuppliersTab'
import { SpecMappingsSection } from './SpecMappingsSection'

export interface RulePrefill {
  supplier: SupplierRecord
  item: CatalogItem
}

export interface RulesTabProps {
  prefill?: RulePrefill | null
  onPrefillConsumed?: () => void
  onOpenStock?: (productId: number) => void
}

interface DryRunResult {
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
}

const MODE_LABELS: Record<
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

const PRIMARY_MODES: DeliveryMode[] = ['text', 'stock', 'supplier']

const BEGINNER_TEMPLATES: Record<DeliveryMode, string> = {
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

const DEFAULT_TEMPLATE_SET = new Set<string>([
  '感谢购买！您的发货内容如下：\n{{content}}\n\n如有问题请随时联系客服。',
  ...Object.values(BEGINNER_TEMPLATES),
])

const WARRANTY_OPTIONS = [
  { value: 'first_login', label: '账号类仅保首次登录' },
  { value: 'redeem_code', label: '激活码 / 兑换码保成功激活' },
  { value: 'custom', label: '按发货话术约定质保' },
]

const PRODUCT_OOS_STRATEGY_OPTIONS = [
  { value: 'inherit', label: '跟随全局缺货保护设置（推荐）' },
  { value: 'price_hike', label: '自动改为高价 ¥999 防误拍' },
  { value: 'downshelf', label: '缺货自动下架商品' },
  { value: 'alert_only', label: '仅发送通知提醒，不改商品' },
]

const BLOCKED_REASON_MAP: Record<string, string> = {
  out_of_stock: '上游缺货或卡密已发完',
  not_found: '上游查无此商品编号',
  price_inversion: '上游涨价导致利润低于防亏底线，系统已自动拦截',
  lookup_failed: '查询上游价格失败，为防亏本已自动拦截',
  requires_email: '该商品需要买家提供邮箱参数才能开通',
  insufficient_balance: '上游货源账户余额不足，请先充值',
  supplier_disabled: '该上游货源已被停用',
  auth_failed: '上游货源密钥认证失败',
}

interface RuleFormState {
  sku_code: string
  name: string
  default_price_cny: string
  min_price_cny: string
  delivery_mode: DeliveryMode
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
  webhook_url: string
  webhook_method: string
  webhook_headers: string
  webhook_body_template: string
  webhook_response_field: string
  webhook_timeout_sec: string
}

const EMPTY_FORM: RuleFormState = {
  sku_code: '',
  name: '',
  default_price_cny: '19.9',
  min_price_cny: '0',
  delivery_mode: 'text',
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
  webhook_url: '',
  webhook_method: 'POST',
  webhook_headers: '{}',
  webhook_body_template: '{"order_no":"{order_no}","sku":"{sku_code}"}',
  webhook_response_field: 'data.content',
  webhook_timeout_sec: '15',
}

function generateAutoSkuCode(): string {
  const suffix = Date.now().toString(36).slice(-5).toUpperCase()
  return `RULE-${suffix}`
}

function appendContentPlaceholder(tpl: string): string {
  const trimmed = tpl.trimEnd()
  return trimmed ? `${trimmed}\n\n{{content}}` : '{{content}}'
}

type ModeFilterKey = 'all' | DeliveryMode

export function RulesTab({ prefill, onPrefillConsumed, onOpenStock }: RulesTabProps) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { isLocked, runLocked } = useActionLock()
  const templateTextareaRef = React.useRef<HTMLTextAreaElement | null>(null)

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
  })

  const suppliersQuery = useQuery({
    queryKey: ['suppliers'],
    queryFn: apiClient.listSuppliers,
  })

  const products = productsQuery.data ?? []
  const suppliers = suppliersQuery.data ?? []

  // Toolbar search & mode filter
  const [searchText, setSearchText] = React.useState('')
  const [modeFilter, setModeFilter] = React.useState<ModeFilterKey>('all')

  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<DeliveryProduct | null>(null)
  const [form, setForm] = React.useState<RuleFormState>(EMPTY_FORM)
  const [showAdvancedInModal, setShowAdvancedInModal] = React.useState(false)
  const [showWebhookChoice, setShowWebhookChoice] = React.useState(false)
  const [deleteTarget, setDeleteTarget] = React.useState<DeliveryProduct | null>(null)
  const [missingSlotConfirmOpen, setMissingSlotConfirmOpen] = React.useState(false)

  // Dry run preview dialog
  const [dryRunTarget, setDryRunTarget] = React.useState<DeliveryProduct | null>(null)
  const [dryRunAmount, setDryRunAmount] = React.useState('')
  const [dryRunResult, setDryRunResult] = React.useState<DryRunResult | null>(null)
  const [dryRunLoading, setDryRunLoading] = React.useState(false)

  // Handle prefill from SuppliersTab catalog
  React.useEffect(() => {
    if (!prefill) return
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
    const suggestedPrice = Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10)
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
    setEditing(null)
    setShowAdvancedInModal(false)
    setShowWebhookChoice(false)
    setForm({
      ...EMPTY_FORM,
      sku_code: `SUP-${prefill.item.sku.replace(/[^a-zA-Z0-9_-]/g, '').slice(0, 24)}`,
      name: prefill.item.name.slice(0, 60),
      default_price_cny: String(suggestedPrice),
      delivery_mode: 'supplier',
      delivery_template: baseTemplate,
      supplier_id: String(prefill.supplier.id),
      upstream_sku: prefill.item.sku,
      margin_guard: true,
      min_profit_cny: '5',
      max_cost_cny: String(Math.ceil(costCny * 1.2 * 100) / 100),
      warranty_type: detectedWarranty,
      auto_downshelf_on_oos: true,
    })
    setModalOpen(true)
    onPrefillConsumed?.()
  }, [prefill, onPrefillConsumed])

  const openCreate = (initialMode: DeliveryMode = 'text') => {
    setEditing(null)
    setShowAdvancedInModal(false)
    setShowWebhookChoice(initialMode === 'webhook')
    setForm({
      ...EMPTY_FORM,
      sku_code: generateAutoSkuCode(),
      delivery_mode: initialMode,
      delivery_template: BEGINNER_TEMPLATES[initialMode],
      supplier_id: suppliers[0] ? String(suppliers[0].id) : '',
    })
    setModalOpen(true)
  }

  const openEdit = (p: DeliveryProduct) => {
    setEditing(p)
    setShowAdvancedInModal(false)
    setShowWebhookChoice(p.delivery_mode === 'webhook')
    setForm({
      sku_code: p.sku_code || '',
      name: p.name || '',
      default_price_cny: String(p.default_price_cny ?? 0),
      min_price_cny: String(p.min_price_cny ?? 0),
      delivery_mode: p.delivery_mode || 'stock',
      delivery_template: p.delivery_template || '',
      title_keywords: (p.title_keywords || []).join(', '),
      low_stock_alert: String(p.low_stock_threshold ?? p.low_stock_alert ?? 5),
      auto_relist: Boolean(p.auto_relist),
      active: Boolean(p.active),
      supplier_id: p.supplier_id ? String(p.supplier_id) : '',
      upstream_sku: p.upstream_sku || '',
      margin_guard: p.margin_guard ?? true,
      min_profit_cny: String(p.min_profit_cny ?? 0),
      max_cost_cny: p.max_cost_cny !== null && p.max_cost_cny !== undefined ? String(p.max_cost_cny) : '',
      warranty_type: p.warranty_type || 'first_login',
      auto_downshelf_on_oos: p.auto_downshelf_on_oos ?? true,
      oos_strategy: p.oos_strategy || 'inherit',
      oos_hike_price_cny:
        p.oos_hike_price_cny !== undefined && p.oos_hike_price_cny > 0
          ? String(p.oos_hike_price_cny)
          : '999',
      webhook_url: p.webhook_url || '',
      webhook_method: p.webhook_method || 'POST',
      webhook_headers:
        p.webhook_headers && Object.keys(p.webhook_headers).length > 0
          ? JSON.stringify(p.webhook_headers, null, 2)
          : '{}',
      webhook_body_template: p.webhook_body_template || '',
      webhook_response_field: p.webhook_response_field || '',
      webhook_timeout_sec: String(p.webhook_timeout_sec ?? 15),
    })
    setModalOpen(true)
  }

  const handleModeCardSelect = (nextMode: DeliveryMode) => {
    setForm((prev) => {
      const shouldSwapTemplate =
        !editing &&
        (!prev.delivery_template.trim() || DEFAULT_TEMPLATE_SET.has(prev.delivery_template))
      return {
        ...prev,
        delivery_mode: nextMode,
        delivery_template: shouldSwapTemplate
          ? BEGINNER_TEMPLATES[nextMode]
          : prev.delivery_template,
      }
    })
  }

  const applyBeginnerTemplate = () => {
    setForm((prev) => ({
      ...prev,
      delivery_template: BEGINNER_TEMPLATES[prev.delivery_mode] || BEGINNER_TEMPLATES.text,
    }))
    toast.success('已套用标准发货话术模板')
  }

  const saveMutation = useMutation({
    mutationFn: async (overrideTemplate?: string) => {
      let parsedHeaders: Record<string, string> = {}
      if (form.delivery_mode === 'webhook' && form.webhook_headers.trim()) {
        const parsed = JSON.parse(form.webhook_headers)
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          throw new Error('Webhook 请求头必须是 JSON 对象')
        }
        parsedHeaders = parsed as Record<string, string>
      }

      const keywords = form.title_keywords
        .split(/[,，\n]+/)
        .map((s) => s.trim())
        .filter(Boolean)

      const lowStockThreshold = Math.max(
        0,
        Math.floor(Number(form.low_stock_alert) || 0)
      )
      const resolvedSkuCode = form.sku_code.trim() || generateAutoSkuCode()
      const resolvedTemplate =
        overrideTemplate !== undefined ? overrideTemplate : form.delivery_template

      const payload: DeliveryProductInput = {
        sku_code: resolvedSkuCode,
        name: form.name.trim(),
        default_price_cny: Number(form.default_price_cny) || 0,
        min_price_cny: Math.max(0, Number(form.min_price_cny) || 0),
        delivery_mode: form.delivery_mode,
        delivery_template: resolvedTemplate,
        title_keywords: keywords,
        low_stock_alert: lowStockThreshold,
        low_stock_threshold: lowStockThreshold,
        auto_relist: form.auto_relist,
        active: form.active,
        warranty_type: form.warranty_type,
        auto_downshelf_on_oos: form.auto_downshelf_on_oos,
        oos_strategy: form.oos_strategy === 'inherit' ? '' : form.oos_strategy,
        ...(form.oos_hike_price_cny.trim()
          ? { oos_hike_price_cny: Math.max(1, Number(form.oos_hike_price_cny) || 999) }
          : {}),
        margin_guard: form.margin_guard,
        min_profit_cny: Number(form.min_profit_cny) || 0,
        max_cost_cny: form.max_cost_cny.trim() ? Number(form.max_cost_cny) : null,
      }

      if (form.delivery_mode === 'supplier') {
        payload.supplier_id = form.supplier_id ? Number(form.supplier_id) : null
        payload.upstream_sku = form.upstream_sku.trim()
      }

      if (form.delivery_mode === 'webhook') {
        payload.webhook_url = form.webhook_url.trim()
        payload.webhook_method = form.webhook_method || 'POST'
        payload.webhook_headers = parsedHeaders
        payload.webhook_body_template = form.webhook_body_template
        payload.webhook_response_field = form.webhook_response_field.trim()
        payload.webhook_timeout_sec = Math.max(3, Number(form.webhook_timeout_sec) || 15)
      }

      if (editing) {
        return apiClient.patchProduct(editing.id, payload)
      }
      return apiClient.createProduct(payload)
    },
    onSuccess: () => {
      toast.success(
        editing
          ? '发货规则已保存，可点击「测试发货」验证输出内容'
          : '发货规则已创建，可前往「商品管理」绑定到在售商品'
      )
      setModalOpen(false)
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存发货规则失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteProduct(id),
    onSuccess: () => {
      toast.success('发货规则已删除')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '删除发货规则失败')),
  })

  const toggleActiveMutation = useMutation({
    mutationFn: ({ id, active }: { id: number; active: boolean }) =>
      apiClient.patchProduct(id, { active }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['products'] }),
    onError: (err) => toast.error(errorMessage(err, '切换规则状态失败')),
  })

  const runDryRun = async (product: DeliveryProduct, customAmount?: number) => {
    if (isLocked(`rule:test:${product.id}`)) return
    await runLocked(`rule:test:${product.id}`, async () => {
      setDryRunLoading(true)
      setDryRunResult(null)
      try {
        const res = (await apiClient.testProductDelivery(
          product.id,
          customAmount
        )) as unknown as DryRunResult
        setDryRunResult(res)
      } catch (err) {
        setDryRunResult({ ok: false, error: errorMessage(err, '测试失败') })
      } finally {
        setDryRunLoading(false)
      }
    })
  }

  const openDryRun = (product: DeliveryProduct) => {
    if (isLocked(`rule:test:${product.id}`)) return
    setDryRunTarget(product)
    setDryRunAmount(String(product.default_price_cny || 0))
    setDryRunResult(null)
    void runDryRun(product, product.default_price_cny || undefined)
  }

  const handleToggleRuleActive = (id: number, active: boolean) => {
    if (isLocked(`rule:toggle:${id}`)) return
    void runLocked(`rule:toggle:${id}`, () =>
      toggleActiveMutation.mutateAsync({ id, active })
    )
  }

  const needsContentPlaceholder =
    form.delivery_mode !== 'text' && !hasContentPlaceholder(form.delivery_template)

  const handleAppendContentPlaceholder = () => {
    setForm((f) => ({
      ...f,
      delivery_template: appendContentPlaceholder(f.delivery_template),
    }))
    toast.success('已在发货话术末尾补上 {{content}} 卡密占位符')
    window.requestAnimationFrame(() => {
      templateTextareaRef.current?.focus()
    })
  }

  const handleSaveRuleClick = () => {
    if (saveMutation.isPending || isLocked('rule:save')) return
    if (!form.name.trim()) {
      toast.error('请填写发货规则名称')
      return
    }
    const check = lintTemplate(form.delivery_template, 'delivery', form.delivery_mode)
    const blockingSyntax = check.issues.filter(
      (issue) => issue.kind === 'unclosed_brace' || issue.kind === 'unknown_var'
    )
    if (blockingSyntax.length > 0) {
      toast.error(blockingSyntax[0].message)
      templateTextareaRef.current?.focus()
      return
    }
    if (form.delivery_mode !== 'text' && !hasContentPlaceholder(form.delivery_template)) {
      setMissingSlotConfirmOpen(true)
      return
    }
    void runLocked('rule:save', () => saveMutation.mutateAsync(undefined))
  }

  const handleAutoFixMissingSlotAndSave = async () => {
    const fixedTemplate = appendContentPlaceholder(form.delivery_template)
    setForm((f) => ({ ...f, delivery_template: fixedTemplate }))
    setMissingSlotConfirmOpen(false)
    await runLocked('rule:save', () => saveMutation.mutateAsync(fixedTemplate))
  }

  const modeCounts = React.useMemo(() => {
    const counts = { all: products.length, text: 0, stock: 0, supplier: 0, webhook: 0 }
    for (const p of products) {
      if (p.delivery_mode === 'text') counts.text++
      else if (p.delivery_mode === 'stock') counts.stock++
      else if (p.delivery_mode === 'supplier') counts.supplier++
      else if (p.delivery_mode === 'webhook') counts.webhook++
    }
    return counts
  }, [products])

  const filteredProducts = React.useMemo(() => {
    const q = searchText.trim().toLowerCase()
    return products.filter((p) => {
      if (modeFilter !== 'all' && p.delivery_mode !== modeFilter) return false
      if (q) {
        const hay = `${p.name} ${p.sku_code} ${p.supplier_name ?? ''} ${p.upstream_sku ?? ''}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [products, modeFilter, searchText])

  const filterTabs = React.useMemo(() => {
    const base: Array<{ key: ModeFilterKey; label: string; count: number }> = [
      { key: 'all', label: '全部', count: modeCounts.all },
      { key: 'text', label: '固定内容', count: modeCounts.text },
      { key: 'stock', label: '卡密库存', count: modeCounts.stock },
      { key: 'supplier', label: '货源代发', count: modeCounts.supplier },
    ]
    if (modeCounts.webhook > 0 || modeFilter === 'webhook') {
      base.push({ key: 'webhook', label: 'Webhook', count: modeCounts.webhook })
    }
    return base
  }, [modeCounts, modeFilter])

  if (productsQuery.isLoading) {
    return <Skeleton className="h-64 w-full rounded-lg" />
  }

  return (
    <div className="space-y-4">
      {/* Clean Single-Row Toolbar: Search + Mode Filter + Right Actions */}
      <div className="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-full sm:w-[220px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索发货规则"
              spellCheck={false}
              autoComplete="off"
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder="搜索规则名称或编号…"
              className="h-9 pl-8 text-xs"
            />
          </div>

          <div
            role="tablist"
            aria-label="按发货模式筛选"
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs"
          >
            {filterTabs.map((tab) => {
              const active = modeFilter === tab.key
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setModeFilter(tab.key)}
                  className={cn(
                    'inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 font-medium transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    active
                      ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  <span>{tab.label}</span>
                  <span className="font-mono text-[11px] tabular-nums">
                    {tab.count}
                  </span>
                </button>
              )
            })}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {products.length > 0 && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 px-2.5 text-xs text-muted-foreground hover:text-foreground"
              onClick={() => navigate('/items')}
            >
              绑定商品
              <ArrowRight className="size-3.5" />
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-3 text-xs"
            onClick={() => void productsQuery.refetch()}
            disabled={productsQuery.isFetching}
          >
            <RefreshCw className={cn('size-3.5', productsQuery.isFetching && 'animate-spin')} />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            onClick={() => openCreate('text')}
          >
            <Plus className="size-3.5" />
            新建规则
          </Button>
        </div>
      </div>

      {products.length === 0 ? (
        <EmptyState
          icon={Truck}
          title="暂无自动发货规则"
          description="选择商品交付类型创建第一条规则，保存后绑定到在售商品即可实现 24 小时自动秒发。"
          action={
            <div className="flex flex-wrap items-center justify-center gap-2">
              <Button type="button" size="sm" onClick={() => openCreate('text')}>
                固定内容（网盘/教程）
              </Button>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => openCreate('stock')}
              >
                一单一码卡密
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => openCreate('supplier')}
              >
                上游货源代发
              </Button>
            </div>
          }
        />
      ) : filteredProducts.length === 0 ? (
        <EmptyState
          icon={Truck}
          title="未找到匹配的发货规则"
          description="可尝试切换模式筛选或清空搜索关键词。"
          action={
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setSearchText('')
                setModeFilter('all')
              }}
            >
              查看全部规则
            </Button>
          }
        />
      ) : (
        <>
          {/* Mobile Rule Cards */}
          <div className="space-y-2.5 md:hidden">
            {filteredProducts.map((p) => {
              const modeMeta = MODE_LABELS[p.delivery_mode] || MODE_LABELS.text
              const stockThreshold = p.low_stock_threshold ?? p.low_stock_alert ?? 0
              const lowStock =
                p.delivery_mode === 'stock' && p.stock_available <= stockThreshold

              return (
                <Card key={p.id}>
                  <CardContent className="p-3.5 space-y-3">
                    <div className="flex items-start justify-between gap-2.5">
                      <div className="min-w-0 space-y-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <StatusBadge tone="neutral" label={modeMeta.shortLabel} />
                          <StatusBadge
                            tone={p.active ? 'success' : 'neutral'}
                            label={p.active ? '已启用' : '已暂停'}
                            dot={Boolean(p.active)}
                          />
                          <span className="text-sm font-semibold text-foreground tabular-nums">
                            {formatPrice(p.default_price_cny)}
                          </span>
                        </div>
                        <div className="font-medium text-sm leading-snug break-words">
                          {p.name}
                        </div>
                        <div>
                          <CopyableText
                            value={p.sku_code}
                            label="规则编号"
                            size="xs"
                            truncateMaxWidth="max-w-[200px]"
                          />
                        </div>
                      </div>
                      <Switch
                        checked={Boolean(p.active)}
                        disabled={isLocked(`rule:toggle:${p.id}`) || isLocked(`rule:del:${p.id}`)}
                        onCheckedChange={(active) => handleToggleRuleActive(p.id, active)}
                        aria-label={`启用规则 ${p.name}`}
                      />
                    </div>

                    {/* Stock or supplier status strip */}
                    <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/35 px-3 py-2 text-xs">
                      {p.delivery_mode === 'stock' ? (
                        <>
                          <span
                            className={cn(
                              lowStock ? 'font-medium text-destructive' : 'text-muted-foreground'
                            )}
                          >
                            {p.stock_available === 0
                              ? '卡密已空（0 个）'
                              : lowStock
                                ? `库存预警（剩 ${p.stock_available} 个）`
                                : `可用卡密：${p.stock_available} 个`}
                          </span>
                          <Button
                            type="button"
                            size="sm"
                            variant={lowStock ? 'default' : 'outline'}
                            className="h-7 px-2.5 text-xs"
                            onClick={() => onOpenStock?.(p.id)}
                          >
                            <Database className="size-3" />
                            管理库存
                          </Button>
                        </>
                      ) : p.delivery_mode === 'supplier' ? (
                        <div className="flex flex-wrap items-center gap-1 text-muted-foreground min-w-0">
                          <span className="truncate">
                            货源：{p.supplier_name || `货源#${p.supplier_id}`}
                          </span>
                          {p.upstream_sku ? (
                            <CopyableText
                              value={p.upstream_sku}
                              label="上游商品编号"
                              size="xs"
                              truncateMaxWidth="max-w-[140px]"
                            />
                          ) : (
                            <span>(未填编号)</span>
                          )}
                        </div>
                      ) : (
                        <span className="text-muted-foreground">
                          无限自动发送固定内容
                        </span>
                      )}
                    </div>

                    <div className="flex items-center gap-2 pt-0.5">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-9 flex-1 text-xs"
                        disabled={isLocked(`rule:test:${p.id}`)}
                        onClick={() => openDryRun(p)}
                      >
                        {isLocked(`rule:test:${p.id}`) && (
                          <Loader2 className="size-3.5 animate-spin" />
                        )}
                        测试发货
                      </Button>
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        className="h-9 flex-1 text-xs"
                        disabled={isLocked(`rule:del:${p.id}`)}
                        onClick={() => openEdit(p)}
                      >
                        <Pencil className="size-3.5" />
                        编辑
                      </Button>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-9 px-2.5 text-xs text-destructive hover:text-destructive"
                        aria-label={`删除规则 ${p.name}`}
                        disabled={isLocked(`rule:del:${p.id}`) || isLocked(`rule:toggle:${p.id}`)}
                        onClick={() => setDeleteTarget(p)}
                      >
                        <Trash2 className="size-3.5" />
                      </Button>
                    </div>
                  </CardContent>
                </Card>
              )
            })}
          </div>

          {/* Desktop Table */}
          <div className="hidden md:block overflow-hidden rounded-lg border bg-card">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>规则名称</TableHead>
                  <TableHead>发货模式</TableHead>
                  <TableHead className="text-right">参考售价</TableHead>
                  <TableHead>风控与保护</TableHead>
                  <TableHead className="text-center">库存状态</TableHead>
                  <TableHead className="text-center">状态</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filteredProducts.map((p) => {
                  const modeMeta = MODE_LABELS[p.delivery_mode] || MODE_LABELS.text
                  const stockThreshold = p.low_stock_threshold ?? p.low_stock_alert ?? 0

                  return (
                    <TableRow key={p.id}>
                      <TableCell className="max-w-[240px]">
                        <div className="truncate font-medium" title={p.name}>
                          {p.name}
                        </div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                          <CopyableText
                            value={p.sku_code}
                            label="规则编号"
                            size="xs"
                            truncateMaxWidth="max-w-[150px]"
                          />
                          {p.delivery_mode === 'supplier' && p.upstream_sku && (
                            <span className="inline-flex items-center gap-1 min-w-0">
                              <span
                                className="max-w-[110px] truncate"
                                title={p.supplier_name || `货源#${p.supplier_id}`}
                              >
                                → {p.supplier_name || `货源#${p.supplier_id}`}
                              </span>
                              <CopyableText
                                value={p.upstream_sku}
                                label="上游商品编号"
                                size="xs"
                                truncateMaxWidth="max-w-[110px]"
                              />
                            </span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell>
                        <StatusBadge tone="neutral" label={modeMeta.shortLabel} />
                      </TableCell>
                      <TableCell className="text-right font-medium tabular-nums">
                        {formatPrice(p.default_price_cny)}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap items-center gap-1">
                          {(p.min_price_cny ?? 0) > 0 && (
                            <StatusBadge
                              tone="neutral"
                              label={`底价 ${formatPrice(p.min_price_cny)}`}
                              className="font-mono text-[11px]"
                            />
                          )}
                          {p.margin_guard && p.delivery_mode === 'supplier' && (
                            <StatusBadge
                              tone="success"
                              dot
                              label={`保底净利 ¥${p.min_profit_cny ?? 0}`}
                              className="text-[11px]"
                            />
                          )}
                          {p.oos_strategy === 'price_hike' ? (
                            <StatusBadge
                              tone="warning"
                              label={`缺货改 ¥${p.oos_hike_price_cny || 999}`}
                              className="text-[11px]"
                            />
                          ) : p.oos_strategy === 'alert_only' ? (
                            <StatusBadge
                              tone="neutral"
                              label="缺货仅提醒"
                              className="text-[11px]"
                            />
                          ) : p.auto_downshelf_on_oos || p.oos_strategy === 'downshelf' ? (
                            <StatusBadge
                              tone="neutral"
                              label="缺货保护"
                              className="text-[11px]"
                            />
                          ) : null}
                        </div>
                      </TableCell>
                      <TableCell className="text-center tabular-nums">
                        {p.delivery_mode === 'stock' ? (() => {
                          const stockMeta = getStockStatusToneMeta({
                            available: p.stock_available,
                            threshold: stockThreshold,
                          })
                          return (
                            <button
                              type="button"
                              onClick={() => onOpenStock?.(p.id)}
                              title="点击管理该规则卡密库存"
                              className="cursor-pointer"
                            >
                              <StatusBadge
                                tone={stockMeta.tone}
                                dot={stockMeta.dot}
                                pulse={stockMeta.pulse}
                                label={
                                  p.stock_available <= 0
                                    ? '缺货 · 补卡'
                                    : `可用 ${p.stock_available}`
                                }
                              />
                            </button>
                          )
                        })() : p.delivery_mode === 'supplier' ? (
                          <StatusBadge
                            tone={
                              p.upstream_stock === 0
                                ? 'danger'
                                : p.upstream_stock !== null && p.upstream_stock !== undefined
                                  ? 'success'
                                  : 'neutral'
                            }
                            dot={p.upstream_stock !== null && p.upstream_stock !== undefined}
                            label={
                              p.upstream_stock !== null && p.upstream_stock !== undefined
                                ? `上游 ${p.upstream_stock}`
                                : '实时查价'
                            }
                          />
                        ) : (
                          <StatusBadge tone="success" label="无限发" dot />
                        )}
                      </TableCell>
                      <TableCell className="text-center">
                        <Switch
                          checked={Boolean(p.active)}
                          disabled={
                            isLocked(`rule:toggle:${p.id}`) || isLocked(`rule:del:${p.id}`)
                          }
                          onCheckedChange={(active) => handleToggleRuleActive(p.id, active)}
                          aria-label={`启用规则 ${p.name}`}
                        />
                      </TableCell>
                      <TableCell className="text-right whitespace-nowrap">
                        <div className="flex items-center justify-end gap-1">
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 px-2.5 text-xs"
                            title="不扣卡密库存、不扣货源余额，预演买家实际收到的消息"
                            disabled={isLocked(`rule:test:${p.id}`)}
                            onClick={() => openDryRun(p)}
                          >
                            {isLocked(`rule:test:${p.id}`) && (
                              <Loader2 className="size-3.5 animate-spin" />
                            )}
                            测试发货
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            disabled={isLocked(`rule:del:${p.id}`)}
                            onClick={() => openEdit(p)}
                            title="编辑规则"
                            aria-label={`编辑规则 ${p.name}`}
                          >
                            <Pencil className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            className="text-destructive hover:text-destructive"
                            disabled={
                              isLocked(`rule:del:${p.id}`) || isLocked(`rule:toggle:${p.id}`)
                            }
                            onClick={() => setDeleteTarget(p)}
                            title="删除规则"
                            aria-label={`删除规则 ${p.name}`}
                          >
                            <Trash2 className="size-3.5" />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        </>
      )}

      {/* Multi-Spec SKU Mapping Rules */}
      <SpecMappingsSection products={products} />

      {/* Rule Create / Edit Modal */}
      <Dialog open={modalOpen} onOpenChange={setModalOpen}>
        <DialogContent className="sm:max-w-3xl max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">
              {editing ? `编辑发货规则：${editing.name}` : '新建发货规则'}
            </DialogTitle>
            <DialogDescription className="text-xs">
              选择发货模式并配置交付话术，保存后绑定到在售商品即可实现付款自动秒发。
            </DialogDescription>
          </DialogHeader>

          <div className="min-w-0 space-y-4 py-1">
            {/* Compact 3-Column Horizontal Delivery Mode Grid */}
            <div className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Label className="text-xs font-medium text-foreground">
                  发货模式 *
                </Label>
                {!showWebhookChoice && form.delivery_mode !== 'webhook' ? (
                  <button
                    type="button"
                    onClick={() => setShowWebhookChoice(true)}
                    className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground cursor-pointer"
                  >
                    <Webhook className="size-3" />
                    自定义 Webhook
                  </button>
                ) : (
                  <button
                    type="button"
                    onClick={() => handleModeCardSelect('webhook')}
                    className={cn(
                      'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-xs transition-colors cursor-pointer',
                      form.delivery_mode === 'webhook'
                        ? 'border-primary bg-primary/[0.06] font-medium text-primary ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15 dark:text-blue-300'
                        : 'border-border text-muted-foreground hover:text-foreground'
                    )}
                  >
                    <Webhook className="size-3" />
                    自定义 Webhook
                  </button>
                )}
              </div>

              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-3">
                {PRIMARY_MODES.map((modeKey) => {
                  const meta = MODE_LABELS[modeKey]
                  const selected = form.delivery_mode === modeKey
                  return (
                    <button
                      key={modeKey}
                      type="button"
                      role="radio"
                      aria-checked={selected}
                      onClick={() => handleModeCardSelect(modeKey)}
                      className={cn(
                        'flex flex-col justify-between gap-1 rounded-lg border p-3 text-left transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                        selected
                          ? 'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15'
                          : 'border-border bg-card hover:border-primary/35 hover:bg-muted/35'
                      )}
                    >
                      <div className="flex items-center justify-between gap-2 w-full">
                        <span
                          className={cn(
                            'text-sm font-semibold',
                            selected
                              ? 'text-primary dark:text-blue-300'
                              : 'text-foreground'
                          )}
                        >
                          {meta.cardTitle}
                        </span>
                        <span
                          className={cn(
                            'flex size-4 shrink-0 items-center justify-center rounded-full border transition-colors',
                            selected
                              ? 'border-primary bg-primary text-primary-foreground'
                              : 'border-muted-foreground/35 bg-background'
                          )}
                        >
                          {selected && <Check className="size-2.5 stroke-[3]" />}
                        </span>
                      </div>
                      <span className="text-xs text-muted-foreground leading-snug">
                        {meta.desc}
                      </span>
                    </button>
                  )
                })}
              </div>

              {needsContentPlaceholder && (
                <div
                  role="alert"
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-500/45 bg-amber-500/12 px-3 py-2 text-xs text-amber-950 dark:text-amber-200"
                >
                  <div className="flex items-center gap-2 font-medium">
                    <AlertTriangle className="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
                    <span>
                      当前为卡密/代发模式，话术中尚未包含{' '}
                      <code className="rounded bg-amber-500/20 px-1 py-0.5 font-mono font-semibold">
                        {`{{content}}`}
                      </code>{' '}
                      占位符。
                    </span>
                  </div>
                  <Button
                    type="button"
                    size="sm"
                    variant="secondary"
                    className="h-7 px-2.5 text-xs shrink-0"
                    onClick={handleAppendContentPlaceholder}
                  >
                    补上 {`{{content}}`}
                  </Button>
                </div>
              )}
            </div>

            {/* Clean 2-Col Row for Rule Name + Reference Price */}
            <div className="grid gap-3 sm:grid-cols-3">
              <div className="min-w-0 space-y-1.5 sm:col-span-2">
                <Label htmlFor="rule-name" className="text-xs font-medium">
                  规则名称 *
                </Label>
                <Input
                  id="rule-name"
                  className="h-9"
                  placeholder="例如：PS教程百度网盘 / 影视会员月卡激活码"
                  value={form.name}
                  onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
                />
              </div>
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="rule-price" className="text-xs font-medium">
                  参考售价 (¥)
                </Label>
                <Input
                  id="rule-price"
                  type="number"
                  step="0.01"
                  className="h-9 tabular-nums"
                  value={form.default_price_cny}
                  onChange={(e) => setForm((f) => ({ ...f, default_price_cny: e.target.value }))}
                />
              </div>
            </div>

            {/* Stock Mode Hint right below when selected */}
            {form.delivery_mode === 'stock' && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border bg-muted/25 px-3.5 py-2.5 text-xs">
                <span className="text-muted-foreground">
                  {editing
                    ? `当前可用卡密库存：${editing.stock_available} 个（每次发货按两阶段锁定核销）`
                    : '创建规则后前往「卡密库存」批量粘贴导入卡密，发货时自动锁定核销防重发。'}
                </span>
                {editing && onOpenStock && (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-7 px-2.5 text-xs"
                    onClick={() => {
                      setModalOpen(false)
                      onOpenStock(editing.id)
                    }}
                  >
                    管理卡密库存
                  </Button>
                )}
              </div>
            )}

            {/* Supplier Config right below when selected */}
            {form.delivery_mode === 'supplier' && (
              <div className="space-y-3 rounded-lg border bg-muted/20 p-3.5">
                <div className="text-xs font-medium text-foreground">
                  上游供货商与商品编号
                </div>
                {suppliers.length === 0 && (
                  <Alert className="border-amber-500/40 bg-background py-2">
                    <AlertTriangle className="size-4 text-amber-600" />
                    <AlertDescription className="text-xs">
                      尚未配置上游货源，请先在「自动货源」标签页添加供货商后再启用代发。
                    </AlertDescription>
                  </Alert>
                )}
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="rule-supplier" className="text-xs">
                      上游供货商
                    </Label>
                    <Select
                      value={form.supplier_id}
                      onValueChange={(v) => setForm((f) => ({ ...f, supplier_id: v }))}
                    >
                      <SelectTrigger id="rule-supplier" className="h-9 bg-background text-xs">
                        <SelectValue placeholder="请选择上游供货商" />
                      </SelectTrigger>
                      <SelectContent>
                        {suppliers.map((s) => (
                          <SelectItem key={s.id} value={String(s.id)}>
                            {s.name} ({s.adapter})
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="rule-upstream-sku" className="text-xs">
                      上游商品编号 (SKU ID) *
                    </Label>
                    <Input
                      id="rule-upstream-sku"
                      spellCheck={false}
                      autoComplete="off"
                      className="h-9 bg-background font-mono text-xs"
                      placeholder="例如：SKU-1042（可从货源目录一键带入）"
                      value={form.upstream_sku}
                      onChange={(e) => setForm((f) => ({ ...f, upstream_sku: e.target.value }))}
                    />
                  </div>
                </div>
              </div>
            )}

            {/* Webhook Extra Parameters when webhook mode chosen */}
            {form.delivery_mode === 'webhook' && (
              <div className="space-y-3 rounded-lg border bg-muted/20 p-3.5">
                <div className="text-xs font-medium text-foreground">Webhook 接口配置</div>
                <div className="grid gap-3 sm:grid-cols-4">
                  <div className="min-w-0 space-y-1.5 sm:col-span-3">
                    <Label htmlFor="wh-url" className="text-xs">
                      Webhook URL *
                    </Label>
                    <Input
                      id="wh-url"
                      spellCheck={false}
                      autoComplete="off"
                      className="h-9 bg-background font-mono text-xs"
                      placeholder="https://your-service.com/api/fulfill"
                      value={form.webhook_url}
                      onChange={(e) => setForm((f) => ({ ...f, webhook_url: e.target.value }))}
                    />
                  </div>
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="wh-method" className="text-xs">
                      请求方法
                    </Label>
                    <Select
                      value={form.webhook_method}
                      onValueChange={(v) => setForm((f) => ({ ...f, webhook_method: v }))}
                    >
                      <SelectTrigger id="wh-method" className="h-9 bg-background text-xs">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="POST">POST</SelectItem>
                        <SelectItem value="GET">GET</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="wh-field" className="text-xs">
                      响应取值路径
                    </Label>
                    <Input
                      id="wh-field"
                      spellCheck={false}
                      autoComplete="off"
                      className="h-9 bg-background font-mono text-xs"
                      placeholder="data.content"
                      value={form.webhook_response_field}
                      onChange={(e) =>
                        setForm((f) => ({ ...f, webhook_response_field: e.target.value }))
                      }
                    />
                  </div>
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="wh-timeout" className="text-xs">
                      超时秒数
                    </Label>
                    <Input
                      id="wh-timeout"
                      type="number"
                      min="3"
                      max="60"
                      className="h-9 bg-background text-xs"
                      value={form.webhook_timeout_sec}
                      onChange={(e) =>
                        setForm((f) => ({ ...f, webhook_timeout_sec: e.target.value }))
                      }
                    />
                  </div>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="wh-headers" className="text-xs">
                    请求头 (JSON)
                  </Label>
                  <Textarea
                    id="wh-headers"
                    rows={2}
                    spellCheck={false}
                    autoComplete="off"
                    className="bg-background font-mono text-xs"
                    value={form.webhook_headers}
                    onChange={(e) => setForm((f) => ({ ...f, webhook_headers: e.target.value }))}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="wh-body" className="text-xs">
                    请求体模板
                  </Label>
                  <Textarea
                    id="wh-body"
                    rows={2}
                    spellCheck={false}
                    autoComplete="off"
                    className="bg-background font-mono text-xs"
                    value={form.webhook_body_template}
                    onChange={(e) =>
                      setForm((f) => ({ ...f, webhook_body_template: e.target.value }))
                    }
                  />
                </div>
              </div>
            )}

            {/* Delivery Copy + Variable Chips + Live Buyer IM Preview */}
            <TemplateVariableEditor
              scene="delivery"
              id="rule-tpl"
              deliveryMode={form.delivery_mode}
              value={form.delivery_template}
              onChange={(nextValue) =>
                setForm((f) => ({ ...f, delivery_template: nextValue }))
              }
              label="自动发货话术 *"
              description={
                form.delivery_mode === 'text'
                  ? '固定内容模式：买家付款后将直接收到下方文本，支持在光标处插入订单动态变量。'
                  : '点击变量标签在光标处插入 {{content}} 卡密占位符与订单变量，右侧实时预览单件/多件消息气泡。'
              }
              rows={6}
              productName={form.name || undefined}
              textareaRef={templateTextareaRef}
              headerExtra={
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 px-2.5 text-xs"
                  onClick={applyBeginnerTemplate}
                >
                  套用标准话术
                </Button>
              }
            />

            {/* Collapsible Guard & Advanced Options */}
            <div className="rounded-lg border bg-muted/15">
              <button
                type="button"
                aria-expanded={showAdvancedInModal}
                onClick={() => setShowAdvancedInModal((prev) => !prev)}
                className="flex h-10 w-full items-center justify-between gap-2 px-3.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
              >
                <span>
                  风控与进阶设置（防亏本底线、缺货保护策略、规则编号）
                </span>
                {showAdvancedInModal ? (
                  <ChevronDown className="size-3.5 shrink-0" />
                ) : (
                  <ChevronRight className="size-3.5 shrink-0" />
                )}
              </button>

              {showAdvancedInModal && (
                <div className="space-y-4 border-t p-3.5">
                  <div className="grid gap-3 sm:grid-cols-3">
                    <div className="min-w-0 space-y-1.5">
                      <Label htmlFor="rule-sku" className="text-xs">
                        规则编号 (SKU)
                      </Label>
                      <Input
                        id="rule-sku"
                        spellCheck={false}
                        autoComplete="off"
                        className="h-9 bg-background font-mono text-xs"
                        placeholder="留空自动生成"
                        value={form.sku_code}
                        onChange={(e) => setForm((f) => ({ ...f, sku_code: e.target.value }))}
                      />
                    </div>
                    <div className="min-w-0 space-y-1.5">
                      <Label htmlFor="rule-min-price" className="text-xs">
                        AI 客服最低底价 (¥)
                      </Label>
                      <Input
                        id="rule-min-price"
                        type="number"
                        min="0"
                        step="0.1"
                        className="h-9 bg-background text-xs"
                        placeholder="0 表示不限制"
                        value={form.min_price_cny}
                        onChange={(e) => setForm((f) => ({ ...f, min_price_cny: e.target.value }))}
                      />
                    </div>
                    <div className="min-w-0 space-y-1.5">
                      <Label htmlFor="rule-warranty" className="text-xs">
                        维权质保类型
                      </Label>
                      <Select
                        value={form.warranty_type}
                        onValueChange={(v) => setForm((f) => ({ ...f, warranty_type: v }))}
                      >
                        <SelectTrigger id="rule-warranty" className="h-9 bg-background text-xs">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {WARRANTY_OPTIONS.map((w) => (
                            <SelectItem key={w.value} value={w.value}>
                              {w.label}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  </div>

                  {/* Margin Guard & OOS protection */}
                  <div className="space-y-3 rounded-lg border bg-background p-3">
                    <div className="flex items-center justify-between gap-2">
                      <div>
                        <div className="text-xs font-medium">防亏本自动熔断</div>
                        <div className="text-[11px] text-muted-foreground">
                          上游涨价导致单笔利润低于底线时自动拦截采购下单
                        </div>
                      </div>
                      <Switch
                        checked={form.margin_guard}
                        aria-label="开启防亏本自动拦截保护"
                        onCheckedChange={(v) => setForm((f) => ({ ...f, margin_guard: v }))}
                      />
                    </div>

                    {form.margin_guard && (
                      <div className="grid gap-3 sm:grid-cols-2 pt-1">
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-min-profit" className="text-xs">
                            单笔最低净利 (¥)
                          </Label>
                          <Input
                            id="rule-min-profit"
                            type="number"
                            step="0.5"
                            className="h-8 text-xs"
                            value={form.min_profit_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, min_profit_cny: e.target.value }))
                            }
                          />
                        </div>
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-max-cost" className="text-xs">
                            最高允许进价 (¥，选填)
                          </Label>
                          <Input
                            id="rule-max-cost"
                            type="number"
                            step="0.5"
                            className="h-8 text-xs"
                            placeholder="留空按售价减净利计算"
                            value={form.max_cost_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, max_cost_cny: e.target.value }))
                            }
                          />
                        </div>
                      </div>
                    )}

                    <div className="space-y-3 border-t pt-3">
                      <div className="flex items-center justify-between gap-2">
                        <div>
                          <div className="text-xs font-medium">缺货自动保护在售商品</div>
                          <div className="text-[11px] text-muted-foreground">
                            库存耗尽或成本倒挂时自动改高价防误拍
                          </div>
                        </div>
                        <Switch
                          checked={form.auto_downshelf_on_oos}
                          aria-label="缺货自动保护在售商品"
                          onCheckedChange={(v) =>
                            setForm((f) => ({ ...f, auto_downshelf_on_oos: v }))
                          }
                        />
                      </div>

                      <div className="grid gap-3 sm:grid-cols-2">
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-oos-strategy" className="text-xs">
                            缺货保护动作
                          </Label>
                          <Select
                            value={form.oos_strategy}
                            onValueChange={(v) => setForm((f) => ({ ...f, oos_strategy: v }))}
                          >
                            <SelectTrigger id="rule-oos-strategy" className="h-8 text-xs">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              {PRODUCT_OOS_STRATEGY_OPTIONS.map((opt) => (
                                <SelectItem key={opt.value} value={opt.value}>
                                  {opt.label}
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        </div>
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-oos-hike-price" className="text-xs">
                            防误拍临时挂价 (¥)
                          </Label>
                          <Input
                            id="rule-oos-hike-price"
                            type="number"
                            min="1"
                            step="1"
                            className="h-8 text-xs"
                            placeholder="999"
                            value={form.oos_hike_price_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, oos_hike_price_cny: e.target.value }))
                            }
                          />
                        </div>
                      </div>
                    </div>
                  </div>

                  <div className="grid gap-3 sm:grid-cols-2">
                    <div className="min-w-0 space-y-1">
                      <Label htmlFor="rule-kw" className="text-xs">
                        标题自动匹配关键词（逗号分隔，选填）
                      </Label>
                      <Input
                        id="rule-kw"
                        className="h-8 bg-background text-xs"
                        placeholder="如：PS教程, 网盘合集"
                        value={form.title_keywords}
                        onChange={(e) => setForm((f) => ({ ...f, title_keywords: e.target.value }))}
                      />
                    </div>
                    <div className="min-w-0 space-y-1">
                      <Label htmlFor="rule-low-stock" className="text-xs">
                        低库存通知阈值
                      </Label>
                      <Input
                        id="rule-low-stock"
                        type="number"
                        min="0"
                        className="h-8 bg-background text-xs"
                        value={form.low_stock_alert}
                        onChange={(e) =>
                          setForm((f) => ({ ...f, low_stock_alert: e.target.value }))
                        }
                      />
                    </div>
                  </div>

                  <div className="grid gap-3 sm:grid-cols-2">
                    <label className="flex items-center justify-between rounded-lg border bg-background px-3 py-2 cursor-pointer">
                      <span className="text-xs font-medium">售出后自动重新上架</span>
                      <Switch
                        checked={form.auto_relist}
                        aria-label="售出后自动重新上架"
                        onCheckedChange={(v) => setForm((f) => ({ ...f, auto_relist: v }))}
                      />
                    </label>
                    <label className="flex items-center justify-between rounded-lg border bg-background px-3 py-2 cursor-pointer">
                      <span className="text-xs font-medium">保存后立即启用该规则</span>
                      <Switch
                        checked={form.active}
                        aria-label="保存后立即启用该规则"
                        onCheckedChange={(v) => setForm((f) => ({ ...f, active: v }))}
                      />
                    </label>
                  </div>
                </div>
              )}
            </div>
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={saveMutation.isPending || isLocked('rule:save')}
              onClick={() => setModalOpen(false)}
            >
              取消
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9 px-4"
              disabled={!form.name.trim() || saveMutation.isPending || isLocked('rule:save')}
              onClick={handleSaveRuleClick}
            >
              {(saveMutation.isPending || isLocked('rule:save')) && (
                <Loader2 className="size-3.5 animate-spin" />
              )}
              {editing ? '保存修改' : '创建规则'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Missing {{content}} Slot Save Interception Prompt */}
      <Dialog open={missingSlotConfirmOpen} onOpenChange={setMissingSlotConfirmOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base">
              <AlertTriangle className="size-4 text-amber-500 shrink-0" />
              缺少 {`{{content}}`} 卡密占位符
            </DialogTitle>
            <DialogDescription className="pt-1 text-xs leading-relaxed text-foreground/90">
              当前为卡密或代发模式，发货话术中未包含{' '}
              <code className="rounded bg-muted px-1.5 py-0.5 font-mono font-semibold text-foreground">
                {`{{content}}`}
              </code>{' '}
              占位符，直接保存会导致买家收不到卡密内容。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter className="gap-2 sm:flex-row">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={saveMutation.isPending || isLocked('rule:save')}
              onClick={() => {
                setMissingSlotConfirmOpen(false)
                window.requestAnimationFrame(() => {
                  templateTextareaRef.current?.focus()
                })
              }}
            >
              返回自行编辑
            </Button>
            <ActionLockButton
              lockKey="rule:save"
              externalLoading={saveMutation.isPending}
              loadingText="正在补上并保存…"
              size="sm"
              className="min-h-9"
              onAction={() => handleAutoFixMissingSlotAndSave()}
            >
              自动补上 {`{{content}}`} 并保存
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Zero-Spend Dry Run Preview Dialog */}
      <Dialog open={Boolean(dryRunTarget)} onOpenChange={(o) => !o && setDryRunTarget(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base font-semibold">
              <FlaskConical className="size-4 text-muted-foreground" />
              测试发货（不扣库存、不扣货源余额）
            </DialogTitle>
            <DialogDescription className="text-xs">
              模拟买家拍下「{dryRunTarget?.name}」，预览实际下发的聊天消息与毛利校验结果。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4">
            <div className="flex items-end gap-2">
              <div className="flex-1 space-y-1">
                <Label htmlFor="dryrun-amount" className="text-xs">
                  模拟订单付款金额 (¥)
                </Label>
                <Input
                  id="dryrun-amount"
                  type="number"
                  step="0.01"
                  className="h-9 tabular-nums"
                  value={dryRunAmount}
                  onChange={(e) => setDryRunAmount(e.target.value)}
                />
              </div>
              <Button
                type="button"
                size="sm"
                className="h-9"
                disabled={
                  dryRunLoading ||
                  !dryRunTarget ||
                  isLocked(`rule:test:${dryRunTarget.id}`)
                }
                onClick={() => {
                  if (dryRunTarget) {
                    void runDryRun(
                      dryRunTarget,
                      dryRunAmount.trim() ? Number(dryRunAmount) : undefined
                    )
                  }
                }}
              >
                {dryRunLoading ||
                (dryRunTarget ? isLocked(`rule:test:${dryRunTarget.id}`) : false) ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <FlaskConical className="size-3.5" />
                )}
                重新测试
              </Button>
            </div>

            {dryRunLoading ? (
              <div className="space-y-2 py-4">
                <Skeleton className="h-16 w-full" />
                <Skeleton className="h-24 w-full" />
              </div>
            ) : dryRunResult ? (
              <div className="space-y-3">
                {dryRunResult.blocked ? (
                  <Alert variant="destructive">
                    <ShieldAlert className="size-4" />
                    <AlertTitle>已触发风控保护拦截（未扣费）</AlertTitle>
                    <AlertDescription className="text-xs">
                      {BLOCKED_REASON_MAP[dryRunResult.blocked_reason || ''] ||
                        dryRunResult.blocked_reason ||
                        dryRunResult.error ||
                        dryRunResult.message ||
                        '触发保护策略'}
                    </AlertDescription>
                  </Alert>
                ) : dryRunResult.ok === false ? (
                  <Alert variant="destructive">
                    <AlertTriangle className="size-4" />
                    <AlertTitle>测试未通过</AlertTitle>
                    <AlertDescription className="text-xs">
                      {dryRunResult.error || dryRunResult.message || '请检查卡密库存或货源配置'}
                    </AlertDescription>
                  </Alert>
                ) : (
                  <Alert className="border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                    <CheckCircle2 className="size-4 text-emerald-600" />
                    <AlertTitle>测试通过（花费 ¥0）</AlertTitle>
                    <AlertDescription className="text-xs">
                      {dryRunResult.message || '发货内容校验正常，绑定商品后买家付款即可自动收到下方消息。'}
                    </AlertDescription>
                  </Alert>
                )}

                {dryRunResult.available !== undefined && (
                  <div className="grid grid-cols-2 gap-2 rounded-lg border bg-muted/25 p-3 text-xs">
                    <div>
                      <div className="text-muted-foreground">当前可用卡密</div>
                      <div className="mt-1 font-semibold text-emerald-700 dark:text-emerald-400 tabular-nums">
                        {dryRunResult.available} 个（测试未扣减）
                      </div>
                    </div>
                    <div>
                      <div className="text-muted-foreground">已过期自动排除</div>
                      <div className="mt-1 font-semibold tabular-nums">
                        {dryRunResult.expired ?? 0} 个
                      </div>
                    </div>
                  </div>
                )}

                {(dryRunResult.upstream ||
                  dryRunResult.cost_cny !== undefined ||
                  dryRunResult.margin_cny !== undefined) && (() => {
                  const resolvedCostCny =
                    dryRunResult.cost_cny ??
                    dryRunResult.upstream?.price_cny ??
                    dryRunResult.upstream?.cost_cny ??
                    null
                  return (
                    <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/25 p-3 text-xs">
                      <div>
                        <div className="text-muted-foreground">进货成本</div>
                        <div className="mt-1 font-semibold tabular-nums">
                          {resolvedCostCny !== null ? formatPrice(resolvedCostCny) : '—'}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">预计单笔毛利</div>
                        <div
                          className={cn(
                            'mt-1 font-semibold tabular-nums',
                            (dryRunResult.margin_cny ?? 0) < 0
                              ? 'text-destructive'
                              : 'text-emerald-700 dark:text-emerald-400'
                          )}
                        >
                          {dryRunResult.margin_cny !== null && dryRunResult.margin_cny !== undefined
                            ? formatPrice(dryRunResult.margin_cny)
                            : '—'}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">货源账户余额</div>
                        <div className="mt-1 font-semibold tabular-nums">
                          {dryRunResult.balance && dryRunResult.balance.amount !== undefined
                            ? formatCurrency(
                                dryRunResult.balance.amount,
                                dryRunResult.balance.currency || 'USD'
                              )
                            : '—'}
                        </div>
                      </div>
                    </div>
                  )
                })()}

                {dryRunResult.warnings && dryRunResult.warnings.length > 0 && (
                  <Alert className="border-amber-500/40 bg-amber-500/10 py-2 text-amber-800 dark:text-amber-300">
                    <AlertTriangle className="size-4 text-amber-600" />
                    <AlertDescription className="text-xs">
                      {dryRunResult.warnings.join('；')}
                    </AlertDescription>
                  </Alert>
                )}

                {(dryRunResult.sample_content || dryRunResult.preview) && (
                  <div className="space-y-1">
                    <div className="text-xs font-medium text-muted-foreground">
                      买家私信交付预览
                    </div>
                    <pre className="max-h-44 overflow-auto rounded-lg border bg-muted/35 p-3 text-xs leading-relaxed whitespace-pre-wrap break-words">
                      {dryRunResult.sample_content || dryRunResult.preview}
                    </pre>
                  </div>
                )}
              </div>
            ) : null}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" size="sm" onClick={() => setDryRunTarget(null)}>
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`删除发货规则「${deleteTarget?.name || ''}」？`}
        description="删除后已绑定该规则的商品将暂停自动发货，确定继续删除吗？"
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`rule:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const id = deleteTarget.id
            void runLocked(`rule:del:${id}`, () => deleteMutation.mutateAsync(id))
          }
        }}
      />
    </div>
  )
}
