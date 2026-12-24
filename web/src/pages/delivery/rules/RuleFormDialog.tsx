import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Loader2,
  RefreshCw,
  Webhook,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { TemplateVariableEditor } from '@/components/common/TemplateVariableEditor'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { hasContentPlaceholder, lintTemplate } from '@/lib/template-vars'
import { cn, errorMessage, formatPrice } from '@/lib/utils'
import type {
  DeliveryMode,
  DeliveryProduct,
  DeliveryProductInput,
  SupplierRecord,
} from '@/types/index'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import {
  appendContentPlaceholder,
  BEGINNER_TEMPLATES,
  DEFAULT_TEMPLATE_SET,
  DELIVERY_METHOD_OPTIONS,
  generateAutoSkuCode,
  MODE_LABELS,
  PRIMARY_MODES,
  PRODUCT_OOS_STRATEGY_OPTIONS,
  WARRANTY_OPTIONS,
  type RuleFormState,
} from './ruleHelpers'
import { ProductBindingsSection } from './ProductBindingsSection'

export interface RuleFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing: DeliveryProduct | null
  initialForm: RuleFormState
  initialShowWebhook: boolean
  suppliers: SupplierRecord[]
  onOpenStock?: (productId: number) => void
}

export function RuleFormDialog({
  open,
  onOpenChange,
  editing,
  initialForm,
  initialShowWebhook,
  suppliers,
  onOpenStock,
}: RuleFormDialogProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const templateTextareaRef = React.useRef<HTMLTextAreaElement | null>(null)

  const [form, setForm] = React.useState<RuleFormState>(initialForm)
  const [showAdvancedInModal, setShowAdvancedInModal] = React.useState(false)
  const [showWebhookChoice, setShowWebhookChoice] = React.useState(initialShowWebhook)
  const [missingSlotConfirmOpen, setMissingSlotConfirmOpen] = React.useState(false)
  const [debouncedSku, setDebouncedSku] = React.useState(initialForm.upstream_sku)

  React.useEffect(() => {
    if (open) {
      setForm(initialForm)
      setDebouncedSku(initialForm.upstream_sku)
      setShowAdvancedInModal(false)
      setShowWebhookChoice(initialShowWebhook)
      setMissingSlotConfirmOpen(false)
    }
  }, [open, initialForm, initialShowWebhook])

  React.useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedSku(form.upstream_sku)
    }, 600)
    return () => window.clearTimeout(timer)
  }, [form.upstream_sku])

  const supplierSkuReady =
    open &&
    form.delivery_mode === 'supplier' &&
    Boolean(form.supplier_id) &&
    debouncedSku.trim().length > 0

  const supplierProductQuery = useQuery({
    queryKey: ['supplier-product', form.supplier_id, debouncedSku.trim()],
    queryFn: () =>
      apiClient.getSupplierProduct(Number(form.supplier_id), debouncedSku.trim()),
    enabled: supplierSkuReady,
    staleTime: 60_000,
    retry: false,
  })

  const skuUnchangedFromEditing = Boolean(
    editing &&
      form.delivery_mode === 'supplier' &&
      String(editing.supplier_id ?? '') === form.supplier_id &&
      (editing.upstream_sku ?? '').trim() === form.upstream_sku.trim()
  )

  const liveUpstreamCost =
    form.delivery_mode === 'supplier' && supplierProductQuery.data
      ? supplierProductQuery.data.price_cny ?? supplierProductQuery.data.cost_cny ?? null
      : null

  const effectiveCost: number | null =
    form.delivery_mode === 'supplier'
      ? liveUpstreamCost !== null && Number.isFinite(liveUpstreamCost) && liveUpstreamCost > 0
        ? liveUpstreamCost
        : skuUnchangedFromEditing &&
            editing?.upstream_cost_cny !== null &&
            editing?.upstream_cost_cny !== undefined &&
            editing.upstream_cost_cny > 0
          ? editing.upstream_cost_cny
          : null
      : null

  const numericMinProfit = Math.max(0, Number(form.min_profit_cny) || 0)
  const profitFloor = computeProfitFloor(effectiveCost, numericMinProfit)
  const maxCostPlaceholder = '留空则按 买家实付 − 最低净利 自动核算'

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

      const lowStockThreshold = Math.max(0, Math.floor(Number(form.low_stock_alert) || 0))
      const resolvedSkuCode = form.sku_code.trim() || generateAutoSkuCode()
      const resolvedTemplate =
        overrideTemplate !== undefined ? overrideTemplate : form.delivery_template

      const payload: DeliveryProductInput = {
        sku_code: resolvedSkuCode,
        name: form.name.trim(),
        delivery_mode: form.delivery_mode,
        delivery_method: form.delivery_method || 'auto',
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
        auto_reprice_cny: form.auto_reprice_cny.trim()
          ? Math.max(0, Number(form.auto_reprice_cny) || 0)
          : 0,
        rate_gift_enabled: form.rate_gift_enabled,
        rate_gift_content: form.rate_gift_content,
        rate_gift_buyer_daily_once: form.rate_gift_buyer_daily_once,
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
      onOpenChange(false)
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存发货规则失败')),
  })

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

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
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
                <Label className="text-xs font-medium text-foreground">发货模式 *</Label>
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
                            selected ? 'text-primary dark:text-blue-300' : 'text-foreground'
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

            {/* Full-Width Rule Name */}
            <div className="min-w-0 space-y-1.5">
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
              {editing && (editing.listing_online_count ?? 0) > 0 && (
                <p className="rounded-lg border bg-muted/20 px-3 py-2 text-xs text-muted-foreground tabular-nums">
                  已关联 {editing.listing_online_count} 件闲鱼在售宝贝
                  {editing.listing_min_price_cny
                    ? `（当前闲鱼标价 ${
                        editing.listing_max_price_cny &&
                        Math.abs(editing.listing_max_price_cny - editing.listing_min_price_cny) >
                          1e-6
                          ? `${formatPrice(editing.listing_min_price_cny)}–${formatPrice(editing.listing_max_price_cny)}`
                          : formatPrice(editing.listing_min_price_cny)
                      }）`
                    : ''}
                  · 售价统一在「商品管理」修改
                </p>
              )}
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
                      onOpenChange(false)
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
                <div className="text-xs font-medium text-foreground">上游供货商与商品编号</div>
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
                    {form.supplier_id && form.upstream_sku.trim() && (
                      <div className="flex items-center justify-between gap-2 rounded-md border bg-background/80 px-2.5 py-1.5 text-[11px]">
                        <div className="min-w-0 flex-1 truncate tabular-nums">
                          {supplierProductQuery.isFetching ? (
                            <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                              <Loader2 className="size-3 animate-spin" />
                              查询进价…
                            </span>
                          ) : supplierProductQuery.isError ? (
                            <span className="text-destructive">
                              查不到这个编号：{errorMessage(supplierProductQuery.error, '查询失败')}
                            </span>
                          ) : supplierProductQuery.data ? (
                            <span className="text-foreground">
                              进价{' '}
                              <strong className="font-semibold">
                                {formatPrice(
                                  supplierProductQuery.data.price_cny ??
                                    supplierProductQuery.data.cost_cny
                                )}
                              </strong>{' '}
                              · 库存{' '}
                              {supplierProductQuery.data.stock !== null &&
                              supplierProductQuery.data.stock !== undefined
                                ? supplierProductQuery.data.stock
                                : supplierProductQuery.data.in_stock
                                  ? '有货'
                                  : '缺货'}
                              {supplierProductQuery.data.name
                                ? ` · ${supplierProductQuery.data.name}`
                                : ''}
                            </span>
                          ) : skuUnchangedFromEditing &&
                            editing?.upstream_cost_cny !== null &&
                            editing?.upstream_cost_cny !== undefined ? (
                            <span className="text-muted-foreground">
                              进价 {formatPrice(editing.upstream_cost_cny)}（上次巡检）
                            </span>
                          ) : (
                            <span className="text-muted-foreground">输入编号后自动查询进价</span>
                          )}
                        </div>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon"
                          aria-label="重新查询进价"
                          className="size-6 shrink-0"
                          disabled={supplierProductQuery.isFetching}
                          onClick={() => void supplierProductQuery.refetch()}
                        >
                          <RefreshCw
                            className={cn(
                              'size-3 text-muted-foreground',
                              supplierProductQuery.isFetching && 'animate-spin'
                            )}
                          />
                        </Button>
                      </div>
                    )}
                  </div>
                </div>

                {/* Supplier Mode Min Profit & Real-time Profit Floor Card */}
                <div className="grid gap-3 border-t pt-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="rule-min-profit" className="text-xs">
                      单笔最低净利 (¥)
                    </Label>
                    <Input
                      id="rule-min-profit"
                      type="number"
                      step="0.5"
                      className="h-9 bg-background text-xs tabular-nums"
                      value={form.min_profit_cny}
                      onChange={(e) => setForm((f) => ({ ...f, min_profit_cny: e.target.value }))}
                    />
                    <p className="text-[11px] text-muted-foreground">
                      AI 议价保底和防亏本熔断共用
                    </p>
                  </div>
                  <div className="min-w-0 space-y-1 rounded-md border bg-background px-3 py-2">
                    <div className="text-xs font-medium text-foreground">防亏保底价 / AI 议价底线</div>
                    <p className="text-[11px] leading-relaxed text-muted-foreground tabular-nums">
                      {effectiveCost !== null && profitFloor !== null
                        ? `防亏保底价 ${formatPrice(profitFloor)}（进价 ${formatPrice(effectiveCost)} + 最低净利 ¥${numericMinProfit}，低于此价自动拦截采购 / AI 议价最低价）`
                        : '请输入上游商品编号查询进价，获取进价后将实时计算防亏保底价'}
                    </p>
                  </div>
                </div>

                <div className="grid gap-3 border-t pt-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="rule-delivery-method-sup" className="text-xs">
                      交付方式（多货源比价对齐）
                    </Label>
                    <Select
                      value={form.delivery_method || 'auto'}
                      onValueChange={(v) => setForm((f) => ({ ...f, delivery_method: v }))}
                    >
                      <SelectTrigger id="rule-delivery-method-sup" className="h-9 bg-background text-xs">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {DELIVERY_METHOD_OPTIONS.map((opt) => (
                          <SelectItem key={opt.value} value={opt.value}>
                            {opt.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="rule-warranty-sup" className="text-xs">
                      质保等级（多货源比价对齐）
                    </Label>
                    <Select
                      value={form.warranty_type}
                      onValueChange={(v) => setForm((f) => ({ ...f, warranty_type: v }))}
                    >
                      <SelectTrigger id="rule-warranty-sup" className="h-9 bg-background text-xs">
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
              </div>
            )}

            {editing && form.delivery_mode === 'supplier' && (
              <ProductBindingsSection
                productId={editing.id}
                productWarrantyType={form.warranty_type}
                productDeliveryMethod={form.delivery_method}
                suppliers={suppliers}
              />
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
              onChange={(nextValue) => setForm((f) => ({ ...f, delivery_template: nextValue }))}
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
                <span>风控与进阶设置（防亏本底线、缺货保护策略、规则编号）</span>
                {showAdvancedInModal ? (
                  <ChevronDown className="size-3.5 shrink-0" />
                ) : (
                  <ChevronRight className="size-3.5 shrink-0" />
                )}
              </button>

              {showAdvancedInModal && (
                <div className="space-y-4 border-t p-3.5">
                  <div className="grid gap-3 sm:grid-cols-2">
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
                    {form.delivery_mode !== 'supplier' && (
                      <div className="grid gap-3 sm:grid-cols-2">
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-min-profit" className="text-xs">
                            单笔最低净利 (¥)
                          </Label>
                          <Input
                            id="rule-min-profit"
                            type="number"
                            step="0.5"
                            className="h-8 text-xs tabular-nums"
                            value={form.min_profit_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, min_profit_cny: e.target.value }))
                            }
                          />
                          <p className="text-[11px] text-muted-foreground">
                            AI 议价保底和防亏本熔断共用
                          </p>
                        </div>
                        <div className="min-w-0 space-y-1 rounded-md border bg-muted/25 px-2.5 py-2">
                          <div className="text-xs font-medium text-foreground">AI 议价最低价</div>
                          <p className="text-[11px] leading-relaxed text-muted-foreground tabular-nums">
                            该发货模式没有进价，AI 不议价，一律按在售标价。
                          </p>
                        </div>
                      </div>
                    )}

                    <div
                      className={cn(
                        'space-y-2',
                        form.delivery_mode !== 'supplier' && 'border-t pt-3'
                      )}
                    >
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
                        <div className="min-w-0 space-y-1 pt-1 sm:max-w-xs">
                          <Label htmlFor="rule-max-cost" className="text-xs">
                            最高允许进价 (¥，选填)
                          </Label>
                          <Input
                            id="rule-max-cost"
                            type="number"
                            step="0.5"
                            className="h-8 text-xs"
                            placeholder={maxCostPlaceholder}
                            value={form.max_cost_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, max_cost_cny: e.target.value }))
                            }
                          />
                        </div>
                      )}
                    </div>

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

                    <div className="space-y-2 border-t border-border/60 pt-3">
                      <div className="text-xs font-medium text-foreground">
                        拍下未付款改价与评价赠品
                      </div>
                      <div className="grid gap-3 sm:grid-cols-2">
                        <div className="min-w-0 space-y-1">
                          <Label htmlFor="rule-auto-reprice" className="text-xs">
                            未付款自动改价 (¥，留空不改)
                          </Label>
                          <Input
                            id="rule-auto-reprice"
                            type="number"
                            min="0"
                            step="0.01"
                            className="h-8 text-xs"
                            placeholder="例如 19.9（不低于保底线）"
                            value={form.auto_reprice_cny}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, auto_reprice_cny: e.target.value }))
                            }
                          />
                        </div>
                        <div className="flex items-end pb-1">
                          <label className="flex items-center gap-2 text-xs text-foreground cursor-pointer">
                            <Switch
                              checked={form.rate_gift_enabled}
                              onCheckedChange={(checked) =>
                                setForm((f) => ({ ...f, rate_gift_enabled: checked }))
                              }
                            />
                            <span>买家评价后自动发赠品</span>
                          </label>
                        </div>
                      </div>
                      {form.rate_gift_enabled && (
                        <div className="space-y-2">
                          <Textarea
                            aria-label="评价后自动赠品内容"
                            rows={2}
                            className="text-xs"
                            placeholder="感谢好评！这是送您的额外福利：..."
                            value={form.rate_gift_content}
                            onChange={(e) =>
                              setForm((f) => ({ ...f, rate_gift_content: e.target.value }))
                            }
                          />
                          <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer">
                            <Switch
                              checked={form.rate_gift_buyer_daily_once}
                              onCheckedChange={(checked) =>
                                setForm((f) => ({ ...f, rate_gift_buyer_daily_once: checked }))
                              }
                            />
                            <span>同一买家每天最多领取 1 次（防刷）</span>
                          </label>
                        </div>
                      )}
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
              onClick={() => onOpenChange(false)}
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
    </>
  )
}
