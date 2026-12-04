import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  CheckCircle2,
  FlaskConical,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  Truck,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatCurrency, formatPrice } from '@/lib/utils'
import type {
  DeliveryMode,
  DeliveryProduct,
  DeliveryProductInput,
  SupplierRecord,
} from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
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
  message?: string
  upstream_sku?: string
  upstream?: {
    checked?: boolean
    found?: boolean
    name?: string | null
    price?: number | null
    currency?: string | null
    cost_cny?: number | null
    stock?: number | null
    in_stock?: boolean | null
  } | null
  amount_cny?: number
  margin_cny?: number | null
  min_profit_cny?: number
  balance?: { amount: number; currency: string } | null
  blocked?: boolean
  blocked_reason?: string | null
  sample_content?: string | null
  warnings?: string[]
  error?: string | null
}

const MODE_LABELS: Record<DeliveryMode, { label: string; desc: string; badgeClass: string }> = {
  text: {
    label: '固定话术',
    desc: '每单自动发送固定文案、网盘链接或教程',
    badgeClass: 'bg-sky-500/12 text-sky-700 dark:text-sky-400 border-sky-500/30',
  },
  stock: {
    label: '本地卡密库',
    desc: '从已导入的卡密库存中 FIFO 先进先出取货',
    badgeClass: 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-400 border-emerald-500/30',
  },
  supplier: {
    label: '货源自动代发',
    desc: '自动调用上游供应商 API 采购，带倒挂熔断保护',
    badgeClass: 'bg-amber-500/15 text-amber-700 dark:text-amber-400 border-amber-500/30',
  },
  webhook: {
    label: '自定义 Webhook',
    desc: '请求你自己的 HTTP 接口拉取发货内容',
    badgeClass: 'bg-violet-500/12 text-violet-700 dark:text-violet-400 border-violet-500/30',
  },
}

const WARRANTY_OPTIONS = [
  { value: 'first_login', label: '账号类只保首登 (first_login)' },
  { value: 'redeem_code', label: '兑换码 / 卡密保激活 (redeem_code)' },
  { value: 'custom', label: '自定义质保条款 (custom)' },
]

const BLOCKED_REASON_MAP: Record<string, string> = {
  out_of_stock: '上游缺货',
  not_found: '上游查无此 SKU',
  price_inversion: '成本倒挂，利润低于阈值已被熔断拦截',
  lookup_failed: '查询上游失败，为避免亏损已拦截',
  requires_email: '该商品需要买家提供邮箱参数',
  insufficient_balance: '货源余额不足',
  supplier_disabled: '货源已停用',
  auth_failed: '货源密钥认证失败',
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
  delivery_mode: 'stock',
  delivery_template: '感谢购买！您的发货内容如下：\n{{content}}\n\n如有问题请随时联系客服。',
  title_keywords: '',
  low_stock_alert: '5',
  auto_relist: false,
  active: true,
  supplier_id: '',
  upstream_sku: '',
  margin_guard: true,
  min_profit_cny: '3',
  max_cost_cny: '',
  warranty_type: 'first_login',
  auto_downshelf_on_oos: true,
  webhook_url: '',
  webhook_method: 'POST',
  webhook_headers: '{}',
  webhook_body_template: '{"order_no":"{{order_no}}","sku":"{{sku_code}}"}',
  webhook_response_field: 'data.content',
  webhook_timeout_sec: '15',
}

export function RulesTab({ prefill, onPrefillConsumed, onOpenStock }: RulesTabProps) {
  const qc = useQueryClient()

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

  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<DeliveryProduct | null>(null)
  const [form, setForm] = React.useState<RuleFormState>(EMPTY_FORM)
  const [deleteTarget, setDeleteTarget] = React.useState<DeliveryProduct | null>(null)

  // Dry run preview dialog
  const [dryRunTarget, setDryRunTarget] = React.useState<DeliveryProduct | null>(null)
  const [dryRunAmount, setDryRunAmount] = React.useState('')
  const [dryRunResult, setDryRunResult] = React.useState<DryRunResult | null>(null)
  const [dryRunLoading, setDryRunLoading] = React.useState(false)

  // Handle prefill from SuppliersTab catalog
  React.useEffect(() => {
    if (!prefill) return
    const costCny = prefill.item.price_cny ?? (prefill.item.price ? prefill.item.price * 7.25 : 10)
    const suggestedPrice = Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10)
    setEditing(null)
    setForm({
      ...EMPTY_FORM,
      sku_code: `SUP-${prefill.item.sku.replace(/[^a-zA-Z0-9_-]/g, '').slice(0, 24)}`,
      name: prefill.item.name.slice(0, 60),
      default_price_cny: String(suggestedPrice),
      delivery_mode: 'supplier',
      supplier_id: String(prefill.supplier.id),
      upstream_sku: prefill.item.sku,
      margin_guard: true,
      min_profit_cny: '5',
      max_cost_cny: String(Math.ceil(costCny * 1.2 * 100) / 100),
      warranty_type: 'first_login',
      auto_downshelf_on_oos: true,
    })
    setModalOpen(true)
    onPrefillConsumed?.()
  }, [prefill, onPrefillConsumed])

  const openCreate = () => {
    setEditing(null)
    setForm({
      ...EMPTY_FORM,
      supplier_id: suppliers[0] ? String(suppliers[0].id) : '',
    })
    setModalOpen(true)
  }

  const openEdit = (p: DeliveryProduct) => {
    setEditing(p)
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

  const saveMutation = useMutation({
    mutationFn: async () => {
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
      const payload: DeliveryProductInput = {
        sku_code: form.sku_code.trim(),
        name: form.name.trim(),
        default_price_cny: Number(form.default_price_cny) || 0,
        min_price_cny: Math.max(0, Number(form.min_price_cny) || 0),
        delivery_mode: form.delivery_mode,
        delivery_template: form.delivery_template,
        title_keywords: keywords,
        low_stock_alert: lowStockThreshold,
        low_stock_threshold: lowStockThreshold,
        auto_relist: form.auto_relist,
        active: form.active,
        warranty_type: form.warranty_type,
        auto_downshelf_on_oos: form.auto_downshelf_on_oos,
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
      toast.success(editing ? '发货规则已更新' : '发货规则已创建')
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
    setDryRunLoading(true)
    setDryRunResult(null)
    try {
      const res = (await apiClient.testProductDelivery(
        product.id,
        customAmount
      )) as unknown as DryRunResult
      setDryRunResult(res)
    } catch (err) {
      setDryRunResult({ ok: false, error: errorMessage(err, '试运行失败') })
    } finally {
      setDryRunLoading(false)
    }
  }

  const openDryRun = (product: DeliveryProduct) => {
    setDryRunTarget(product)
    setDryRunAmount(String(product.default_price_cny || 0))
    setDryRunResult(null)
    void runDryRun(product, product.default_price_cny || undefined)
  }

  if (productsQuery.isLoading) {
    return <Skeleton className="h-64 w-full rounded-xl" />
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">自动发货规则 (SKU)</h2>
          <p className="text-xs text-muted-foreground">
            管理固定话术、本地卡密库、上游货源代发与 Webhook 发货策略，支持零花费试运行预览。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void productsQuery.refetch()}
            disabled={productsQuery.isFetching}
          >
            <RefreshCw className={`size-3.5 ${productsQuery.isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button type="button" size="sm" onClick={openCreate}>
            <Plus className="size-4" />
            新建发货规则
          </Button>
        </div>
      </div>

      {products.length === 0 ? (
        <EmptyState
          icon={Truck}
          title="还没有发货规则"
          description="创建发货规则并绑定到在售商品或兑换码渠道后，买家付款即可自动完成履约。"
          action={
            <Button type="button" onClick={openCreate}>
              <Plus className="size-4" />
              新建第一条规则
            </Button>
          }
        />
      ) : (
        <Card>
          <CardContent className="p-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>规则名称 / SKU</TableHead>
                  <TableHead>发货模式</TableHead>
                  <TableHead className="text-right">默认售价</TableHead>
                  <TableHead>风控 &amp; 质保</TableHead>
                  <TableHead className="text-center">可用库存</TableHead>
                  <TableHead className="text-center">启用</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {products.map((p) => {
                  const modeMeta = MODE_LABELS[p.delivery_mode] || MODE_LABELS.text
                  const stockThreshold = p.low_stock_threshold ?? p.low_stock_alert ?? 0
                  const lowStock =
                    p.delivery_mode === 'stock' && p.stock_available <= stockThreshold

                  return (
                    <TableRow key={p.id}>
                      <TableCell>
                        <div className="font-medium">{p.name}</div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                          <code className="rounded bg-muted px-1 py-0.5">{p.sku_code}</code>
                          {p.delivery_mode === 'supplier' && p.upstream_sku && (
                            <span>
                              → {p.supplier_name || `货源#${p.supplier_id}`} ({p.upstream_sku})
                            </span>
                          )}
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline" className={`text-[11px] ${modeMeta.badgeClass}`}>
                          {modeMeta.label}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-right font-medium tabular-nums">
                        {formatPrice(p.default_price_cny)}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap items-center gap-1">
                          {(p.min_price_cny ?? 0) > 0 && (
                            <Badge variant="outline" className="font-mono text-[11px]">
                              底价 {formatPrice(p.min_price_cny)}
                            </Badge>
                          )}
                          {p.margin_guard && (
                            <Badge variant="outline" className="text-[11px]">
                              <ShieldCheck className="mr-1 size-3 text-emerald-600" />
                              利润≥¥{p.min_profit_cny ?? 0}
                            </Badge>
                          )}
                          {p.auto_downshelf_on_oos && (
                            <Badge variant="outline" className="text-[11px]">
                              缺货自动下架
                            </Badge>
                          )}
                          <Badge variant="secondary" className="text-[10px]">
                            {p.warranty_type === 'redeem_code'
                              ? '保激活'
                              : p.warranty_type === 'custom'
                                ? '自定义质保'
                                : '只保首登'}
                          </Badge>
                        </div>
                      </TableCell>
                      <TableCell className="text-center tabular-nums">
                        {p.delivery_mode === 'stock' ? (
                          <button
                            type="button"
                            onClick={() => onOpenStock?.(p.id)}
                            className="cursor-pointer underline-offset-2 hover:underline"
                          >
                            <Badge variant={lowStock ? 'destructive' : 'outline'}>
                              {p.stock_available} 张
                            </Badge>
                          </button>
                        ) : p.delivery_mode === 'supplier' ? (
                          <span className="text-xs text-muted-foreground">
                            {p.upstream_stock !== null && p.upstream_stock !== undefined
                              ? `上游 ${p.upstream_stock}`
                              : '实时查库'}
                          </span>
                        ) : (
                          <span className="text-xs text-muted-foreground">不限</span>
                        )}
                      </TableCell>
                      <TableCell className="text-center">
                        <Switch
                          checked={Boolean(p.active)}
                          onCheckedChange={(active) =>
                            toggleActiveMutation.mutate({ id: p.id, active })
                          }
                          aria-label={`启用规则 ${p.name}`}
                        />
                      </TableCell>
                      <TableCell className="text-right whitespace-nowrap">
                        <div className="flex items-center justify-end gap-1">
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            onClick={() => openDryRun(p)}
                          >
                            <FlaskConical className="size-3.5" />
                            试运行
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            onClick={() => openEdit(p)}
                            title="编辑规则"
                          >
                            <Pencil className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            className="text-destructive hover:text-destructive"
                            onClick={() => setDeleteTarget(p)}
                            title="删除规则"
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
          </CardContent>
        </Card>
      )}

      {/* Multi-Spec SKU Mapping Rules */}
      <SpecMappingsSection products={products} />

      {/* Rule Create / Edit Modal */}
      <Dialog open={modalOpen} onOpenChange={setModalOpen}>
        <DialogContent className="sm:max-w-2xl max-h-[88vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>{editing ? `编辑发货规则：${editing.name}` : '新建发货规则'}</DialogTitle>
            <DialogDescription>
              配置自动发货模式、利润倒挂保护、缺货自动下架与售后质保条款。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="grid gap-4 sm:grid-cols-3">
              <div className="space-y-1.5">
                <Label htmlFor="rule-sku">SKU 编码 *</Label>
                <Input
                  id="rule-sku"
                  placeholder="例如：GPT-PLUS-1M"
                  value={form.sku_code}
                  onChange={(e) => setForm((f) => ({ ...f, sku_code: e.target.value }))}
                />
              </div>
              <div className="space-y-1.5 sm:col-span-2">
                <Label htmlFor="rule-name">规则名称 *</Label>
                <Input
                  id="rule-name"
                  placeholder="例如：ChatGPT Plus 月卡独享成品号"
                  value={form.name}
                  onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
                />
              </div>
            </div>

            <div className="grid gap-4 sm:grid-cols-4">
              <div className="space-y-1.5">
                <Label htmlFor="rule-mode">发货模式</Label>
                <Select
                  value={form.delivery_mode}
                  onValueChange={(v) => setForm((f) => ({ ...f, delivery_mode: v as DeliveryMode }))}
                >
                  <SelectTrigger id="rule-mode">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(Object.keys(MODE_LABELS) as DeliveryMode[]).map((k) => (
                      <SelectItem key={k} value={k}>
                        {MODE_LABELS[k].label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="rule-price">默认售价 (CNY)</Label>
                <Input
                  id="rule-price"
                  type="number"
                  step="0.01"
                  value={form.default_price_cny}
                  onChange={(e) => setForm((f) => ({ ...f, default_price_cny: e.target.value }))}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="rule-min-price">议价底线 ¥</Label>
                <Input
                  id="rule-min-price"
                  type="number"
                  min="0"
                  step="0.1"
                  placeholder="0 按全局折扣"
                  value={form.min_price_cny}
                  onChange={(e) => setForm((f) => ({ ...f, min_price_cny: e.target.value }))}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="rule-warranty">质保类型</Label>
                <Select
                  value={form.warranty_type}
                  onValueChange={(v) => setForm((f) => ({ ...f, warranty_type: v }))}
                >
                  <SelectTrigger id="rule-warranty">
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

            {form.delivery_mode === 'supplier' && (
              <div className="space-y-3 rounded-lg border bg-muted/30 p-3.5">
                <div className="text-xs font-semibold text-foreground">上游货源代发参数</div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="space-y-1.5">
                    <Label htmlFor="rule-supplier">选择货源</Label>
                    <Select
                      value={form.supplier_id}
                      onValueChange={(v) => setForm((f) => ({ ...f, supplier_id: v }))}
                    >
                      <SelectTrigger id="rule-supplier">
                        <SelectValue placeholder="请选择上游货源" />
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
                  <div className="space-y-1.5">
                    <Label htmlFor="rule-upstream-sku">上游 SKU ID *</Label>
                    <Input
                      id="rule-upstream-sku"
                      placeholder="例如：SKU-1042"
                      value={form.upstream_sku}
                      onChange={(e) => setForm((f) => ({ ...f, upstream_sku: e.target.value }))}
                    />
                  </div>
                </div>
              </div>
            )}

            {form.delivery_mode === 'webhook' && (
              <div className="space-y-3 rounded-lg border bg-muted/30 p-3.5">
                <div className="text-xs font-semibold text-foreground">自定义 Webhook 配置</div>
                <div className="grid gap-3 sm:grid-cols-4">
                  <div className="space-y-1.5 sm:col-span-3">
                    <Label htmlFor="wh-url">Webhook URL *</Label>
                    <Input
                      id="wh-url"
                      placeholder="https://your-service.com/api/fulfill"
                      value={form.webhook_url}
                      onChange={(e) => setForm((f) => ({ ...f, webhook_url: e.target.value }))}
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="wh-method">方法</Label>
                    <Select
                      value={form.webhook_method}
                      onValueChange={(v) => setForm((f) => ({ ...f, webhook_method: v }))}
                    >
                      <SelectTrigger id="wh-method">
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
                  <div className="space-y-1.5">
                    <Label htmlFor="wh-field">响应取值路径</Label>
                    <Input
                      id="wh-field"
                      placeholder="data.content"
                      value={form.webhook_response_field}
                      onChange={(e) =>
                        setForm((f) => ({ ...f, webhook_response_field: e.target.value }))
                      }
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="wh-timeout">超时秒数</Label>
                    <Input
                      id="wh-timeout"
                      type="number"
                      min="3"
                      max="60"
                      value={form.webhook_timeout_sec}
                      onChange={(e) =>
                        setForm((f) => ({ ...f, webhook_timeout_sec: e.target.value }))
                      }
                    />
                  </div>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="wh-headers">请求头 (JSON)</Label>
                  <Textarea
                    id="wh-headers"
                    rows={2}
                    className="font-mono text-xs"
                    value={form.webhook_headers}
                    onChange={(e) => setForm((f) => ({ ...f, webhook_headers: e.target.value }))}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="wh-body">请求体模板</Label>
                  <Textarea
                    id="wh-body"
                    rows={2}
                    className="font-mono text-xs"
                    value={form.webhook_body_template}
                    onChange={(e) =>
                      setForm((f) => ({ ...f, webhook_body_template: e.target.value }))
                    }
                  />
                </div>
              </div>
            )}

            {/* Margin Guard & OOS protection */}
            <div className="space-y-3 rounded-lg border p-3.5">
              <div className="flex items-center justify-between">
                <div>
                  <div className="text-sm font-medium">利润倒挂熔断保护 (Margin Guard)</div>
                  <div className="text-xs text-muted-foreground">
                    采购前实时校验上游成本，若利润低于阈值或成本超上限则自动拦截并告警
                  </div>
                </div>
                <Switch
                  checked={form.margin_guard}
                  onCheckedChange={(v) => setForm((f) => ({ ...f, margin_guard: v }))}
                />
              </div>

              {form.margin_guard && (
                <div className="grid gap-3 sm:grid-cols-2 pt-1">
                  <div className="space-y-1.5">
                    <Label htmlFor="rule-min-profit">最低净利润 (CNY)</Label>
                    <Input
                      id="rule-min-profit"
                      type="number"
                      step="0.5"
                      value={form.min_profit_cny}
                      onChange={(e) => setForm((f) => ({ ...f, min_profit_cny: e.target.value }))}
                    />
                  </div>
                  <div className="space-y-1.5">
                    <Label htmlFor="rule-max-cost">最高允许进价 (CNY，选填)</Label>
                    <Input
                      id="rule-max-cost"
                      type="number"
                      step="0.5"
                      placeholder="留空则按售价减最低利润计算"
                      value={form.max_cost_cny}
                      onChange={(e) => setForm((f) => ({ ...f, max_cost_cny: e.target.value }))}
                    />
                  </div>
                </div>
              )}

              <div className="flex items-center justify-between border-t pt-3">
                <div>
                  <div className="text-sm font-medium">上游缺货自动下架闲鱼商品</div>
                  <div className="text-xs text-muted-foreground">
                    上游巡检发现缺货或倒挂时自动下架对应在线宝贝，防止超卖退款
                  </div>
                </div>
                <Switch
                  checked={form.auto_downshelf_on_oos}
                  onCheckedChange={(v) => setForm((f) => ({ ...f, auto_downshelf_on_oos: v }))}
                />
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="rule-tpl">
                发货话术模板（支持 {`{{content}}`}、{`{{codes}}`}、{`{{code}}`}、{`{{order_no}}`}）
              </Label>
              <Textarea
                id="rule-tpl"
                rows={4}
                value={form.delivery_template}
                onChange={(e) => setForm((f) => ({ ...f, delivery_template: e.target.value }))}
              />
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="rule-kw">标题自动匹配关键词（逗号分隔，选填）</Label>
                <Input
                  id="rule-kw"
                  placeholder="例如：Plus 月卡, GPT 独享"
                  value={form.title_keywords}
                  onChange={(e) => setForm((f) => ({ ...f, title_keywords: e.target.value }))}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="rule-low-stock">低库存预警阈值（实时推送告警）</Label>
                <Input
                  id="rule-low-stock"
                  type="number"
                  min="0"
                  value={form.low_stock_alert}
                  onChange={(e) => setForm((f) => ({ ...f, low_stock_alert: e.target.value }))}
                />
              </div>
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="flex items-center justify-between rounded-lg border px-3 py-2">
                <span className="text-sm">售出后自动续售</span>
                <Switch
                  checked={form.auto_relist}
                  onCheckedChange={(v) => setForm((f) => ({ ...f, auto_relist: v }))}
                />
              </div>
              <div className="flex items-center justify-between rounded-lg border px-3 py-2">
                <span className="text-sm">启用此规则</span>
                <Switch
                  checked={form.active}
                  onCheckedChange={(v) => setForm((f) => ({ ...f, active: v }))}
                />
              </div>
            </div>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setModalOpen(false)}>
              取消
            </Button>
            <Button
              type="button"
              disabled={!form.sku_code.trim() || !form.name.trim() || saveMutation.isPending}
              onClick={() => saveMutation.mutate()}
            >
              {saveMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              {editing ? '保存规则' : '创建规则'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Zero-Spend Dry Run Preview Dialog */}
      <Dialog open={Boolean(dryRunTarget)} onOpenChange={(o) => !o && setDryRunTarget(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <FlaskConical className="size-4 text-primary" />
              零花费发货试运行 (Dry-Run)
            </DialogTitle>
            <DialogDescription>
              {dryRunTarget?.name}（{dryRunTarget?.sku_code}）— 不会扣减卡密、不会向上游下单扣款。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4">
            <div className="flex items-end gap-2">
              <div className="flex-1 space-y-1">
                <Label htmlFor="dryrun-amount">模拟订单实付金额 (CNY)</Label>
                <Input
                  id="dryrun-amount"
                  type="number"
                  step="0.01"
                  value={dryRunAmount}
                  onChange={(e) => setDryRunAmount(e.target.value)}
                />
              </div>
              <Button
                type="button"
                disabled={dryRunLoading || !dryRunTarget}
                onClick={() => {
                  if (dryRunTarget) {
                    void runDryRun(
                      dryRunTarget,
                      dryRunAmount.trim() ? Number(dryRunAmount) : undefined
                    )
                  }
                }}
              >
                {dryRunLoading ? (
                  <Loader2 className="size-4 animate-spin" />
                ) : (
                  <FlaskConical className="size-4" />
                )}
                重新试算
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
                    <AlertTitle>已被风控拦截（未扣费）</AlertTitle>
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
                    <AlertTitle>试运行异常</AlertTitle>
                    <AlertDescription className="text-xs">
                      {dryRunResult.error || dryRunResult.message || '请检查配置'}
                    </AlertDescription>
                  </Alert>
                ) : (
                  <Alert className="border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                    <CheckCircle2 className="size-4 text-emerald-600" />
                    <AlertTitle>试运行通过（花费 ¥0）</AlertTitle>
                    <AlertDescription className="text-xs">
                      {dryRunResult.message || '所有校验已通过，可安全开启自动发货。'}
                    </AlertDescription>
                  </Alert>
                )}

                {(dryRunResult.upstream || dryRunResult.margin_cny !== undefined) && (
                  <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-xs">
                    <div>
                      <div className="text-muted-foreground">上游成本</div>
                      <div className="mt-1 font-semibold tabular-nums">
                        {dryRunResult.upstream?.cost_cny !== null &&
                        dryRunResult.upstream?.cost_cny !== undefined
                          ? formatPrice(dryRunResult.upstream.cost_cny)
                          : '—'}
                      </div>
                    </div>
                    <div>
                      <div className="text-muted-foreground">预计毛利</div>
                      <div
                        className={`mt-1 font-semibold tabular-nums ${
                          (dryRunResult.margin_cny ?? 0) < 0
                            ? 'text-destructive'
                            : 'text-emerald-600 dark:text-emerald-400'
                        }`}
                      >
                        {dryRunResult.margin_cny !== null && dryRunResult.margin_cny !== undefined
                          ? formatPrice(dryRunResult.margin_cny)
                          : '—'}
                      </div>
                    </div>
                    <div>
                      <div className="text-muted-foreground">货源余额</div>
                      <div className="mt-1 font-semibold tabular-nums">
                        {dryRunResult.balance
                          ? formatCurrency(dryRunResult.balance.amount, dryRunResult.balance.currency)
                          : '—'}
                      </div>
                    </div>
                  </div>
                )}

                {dryRunResult.sample_content && (
                  <div className="space-y-1">
                    <div className="text-xs font-medium text-muted-foreground">买家将收到的消息预览</div>
                    <pre className="max-h-40 overflow-auto rounded-lg border bg-muted/40 p-3 text-xs whitespace-pre-wrap break-words">
                      {dryRunResult.sample_content}
                    </pre>
                  </div>
                )}
              </div>
            ) : null}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setDryRunTarget(null)}>
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`删除发货规则「${deleteTarget?.name || ''}」？`}
        description="删除后已绑定的商品将无法按此规则自动发货，确定继续吗？"
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deleteTarget) deleteMutation.mutate(deleteTarget.id)
        }}
      />
    </div>
  )
}
