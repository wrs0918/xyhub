import * as React from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowRight, Info, Plus, RefreshCw, Search, Truck } from 'lucide-react'
import { toast } from 'sonner'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type { DeliveryMode, DeliveryProduct } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { SpecMappingsSection } from './SpecMappingsSection'
import {
  BEGINNER_TEMPLATES,
  buildEditForm,
  buildPrefillForm,
  EMPTY_FORM,
  generateAutoSkuCode,
  type ModeFilterKey,
  type RuleFormState,
  type RulePrefill,
} from './rules/ruleHelpers'
import { RulesListView } from './rules/RulesListView'
import { RuleFormDialog } from './rules/RuleFormDialog'
import { RuleDryRunDialog } from './rules/RuleDryRunDialog'

export type { RulePrefill }

const PRICING_GUIDE_DISMISSED_KEY = 'xyhub_delivery_pricing_guide_dismissed'

function readPricingGuideDismissed(): boolean {
  try {
    return window.localStorage.getItem(PRICING_GUIDE_DISMISSED_KEY) === '1'
  } catch {
    return false
  }
}

export interface RulesTabProps {
  prefill?: RulePrefill | null
  onPrefillConsumed?: () => void
  onOpenStock?: (productId: number) => void
}

export function RulesTab({ prefill, onPrefillConsumed, onOpenStock }: RulesTabProps) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { isLocked, runLocked } = useActionLock()

  const [showArchived, setShowArchived] = React.useState(false)

  const productsQuery = useQuery({
    queryKey: ['products', { include_archived: showArchived }],
    queryFn: () =>
      showArchived
        ? apiClient.listProductsIncludingArchived()
        : apiClient.listProducts(),
  })

  const suppliersQuery = useQuery({
    queryKey: ['suppliers'],
    queryFn: apiClient.listSuppliers,
  })

  const watchdogStatusQuery = useQuery({
    queryKey: ['watchdog-status'],
    queryFn: apiClient.getWatchdogStatus,
  })

  const products = productsQuery.data ?? []
  const suppliers = suppliersQuery.data ?? []

  // Toolbar search & mode filter
  const [searchText, setSearchText] = React.useState('')
  const [modeFilter, setModeFilter] = React.useState<ModeFilterKey>('all')
  const [pricingGuideDismissed, setPricingGuideDismissed] = React.useState<boolean>(
    readPricingGuideDismissed
  )

  const handleDismissPricingGuide = () => {
    setPricingGuideDismissed(true)
    try {
      window.localStorage.setItem(PRICING_GUIDE_DISMISSED_KEY, '1')
    } catch {
      // ignore storage errors
    }
  }

  // Create / Edit modal state
  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<DeliveryProduct | null>(null)
  const [modalInitialForm, setModalInitialForm] = React.useState<RuleFormState>(EMPTY_FORM)
  const [modalInitialWebhook, setModalInitialWebhook] = React.useState(false)

  // Delete & Dry run target state
  const [deleteTarget, setDeleteTarget] = React.useState<DeliveryProduct | null>(null)
  const [dryRunTarget, setDryRunTarget] = React.useState<DeliveryProduct | null>(null)

  // Handle prefill from SuppliersTab catalog
  React.useEffect(() => {
    if (!prefill) return
    setEditing(null)
    setModalInitialWebhook(false)
    setModalInitialForm(buildPrefillForm(prefill))
    setModalOpen(true)
    onPrefillConsumed?.()
  }, [prefill, onPrefillConsumed])

  const openCreate = (initialMode: DeliveryMode = 'text') => {
    setEditing(null)
    setModalInitialWebhook(initialMode === 'webhook')
    setModalInitialForm({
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
    setModalInitialWebhook(p.delivery_mode === 'webhook')
    setModalInitialForm(buildEditForm(p))
    setModalOpen(true)
  }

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

  const handleToggleRuleActive = (id: number, active: boolean) => {
    if (isLocked(`rule:toggle:${id}`)) return
    void runLocked(`rule:toggle:${id}`, () => toggleActiveMutation.mutateAsync({ id, active }))
  }

  const syncUpstreamMutation = useMutation({
    mutationFn: () => apiClient.runWatchdog(),
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ['products'] })
      void qc.invalidateQueries({ queryKey: ['watchdog-status'] })
      toast.success(
        `已同步上游：检查 ${res.checked_count} 个，缺货 ${res.oos_count} 个，成本异常 ${res.inversion_count} 个`
      )
    },
    onError: (err) => toast.error(errorMessage(err, '同步上游状态失败')),
  })

  const handleSyncUpstream = () => {
    if (isLocked('rules:sync-upstream')) return
    void runLocked('rules:sync-upstream', () => syncUpstreamMutation.mutateAsync())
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
        const hay =
          `${p.name} ${p.sku_code} ${p.supplier_name ?? ''} ${p.upstream_sku ?? ''}`.toLowerCase()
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
      {!pricingGuideDismissed && (
        <div
          role="region"
          aria-label="自动发货与商品管理分工说明"
          className="flex flex-col gap-2 rounded-lg border border-primary/25 bg-primary/[0.04] px-3.5 py-2.5 text-xs sm:flex-row sm:items-center sm:justify-between"
        >
          <div className="flex items-start gap-2 leading-relaxed text-foreground">
            <Info className="mt-0.5 size-4 shrink-0 text-primary" aria-hidden="true" />
            <span>
              ① 自动发货：配置「拍下发什么、上游进价与单笔最低净利」 ➔ ②
              商品管理：绑定闲鱼宝贝并统一管理「闲鱼售价与改价」
            </span>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 shrink-0 self-end px-3 text-xs sm:self-center"
            onClick={handleDismissPricingGuide}
          >
            知道了
          </Button>
        </div>
      )}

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
                  <span className="font-mono text-[11px] tabular-nums">{tab.count}</span>
                </button>
              )
            })}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant={showArchived ? 'secondary' : 'outline'}
            size="sm"
            className="h-8 px-2.5 text-xs"
            onClick={() => setShowArchived((prev) => !prev)}
          >
            {showArchived ? '隐藏已归档' : '显示已归档'}
          </Button>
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
            onClick={handleSyncUpstream}
            disabled={isLocked('rules:sync-upstream') || syncUpstreamMutation.isPending}
          >
            <RefreshCw
              className={cn(
                'size-3.5',
                (isLocked('rules:sync-upstream') || syncUpstreamMutation.isPending) && 'animate-spin'
              )}
            />
            立即同步上游
          </Button>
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

      <div className="space-y-1 text-xs text-muted-foreground">
        <div>
          发货规则管「拍下后发什么、进价多少、最低赚多少」；闲鱼标价统一在「商品管理」修改。
        </div>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span>
            系统每 {Math.max(1, Math.round((watchdogStatusQuery.data?.interval_sec ?? 300) / 60))} 分钟自动同步上游库存与成本
          </span>
        {watchdogStatusQuery.data?.last_run_at && (
          <>
            <span aria-hidden="true">·</span>
            <span>
              最近同步：
              <RelativeTimeTicker value={watchdogStatusQuery.data.last_run_at} />
            </span>
          </>
        )}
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
        <RulesListView
          products={filteredProducts}
          isLocked={isLocked}
          onToggleActive={handleToggleRuleActive}
          onOpenDryRun={setDryRunTarget}
          onOpenEdit={openEdit}
          onDelete={setDeleteTarget}
          onOpenStock={onOpenStock}
        />
      )}

      {/* Multi-Spec SKU Mapping Rules */}
      <SpecMappingsSection products={products} />

      <RuleFormDialog
        open={modalOpen}
        onOpenChange={setModalOpen}
        editing={editing}
        initialForm={modalInitialForm}
        initialShowWebhook={modalInitialWebhook}
        suppliers={suppliers}
        onOpenStock={onOpenStock}
      />

      <RuleDryRunDialog target={dryRunTarget} onClose={() => setDryRunTarget(null)} />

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
