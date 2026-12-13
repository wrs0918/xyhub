import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { BookOpen, Plus, RefreshCw, Search, Waypoints } from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatCurrency } from '@/lib/utils'
import type { SupplierRecord, SyncOrdersCostResponse } from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import {
  DEFAULT_ADAPTERS,
  resolveTestBalance,
  type AdapterPreset,
  type CatalogItem,
  type SupplierTestResult,
} from './suppliers/supplierHelpers'
import { SupplierCard } from './suppliers/SupplierCard'
import { SupplierFormDialog } from './suppliers/SupplierFormDialog'
import { SupplierCatalogDialog } from './suppliers/SupplierCatalogDialog'

export type { CatalogItem }

export interface SuppliersTabProps {
  onQuickCreateRule?: (supplier: SupplierRecord, item: CatalogItem) => void
}

export function SuppliersTab({ onQuickCreateRule }: SuppliersTabProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const suppliersQuery = useQuery({
    queryKey: ['suppliers'],
    queryFn: apiClient.listSuppliers,
  })

  const adaptersQuery = useQuery({
    queryKey: ['supplier-adapters'],
    queryFn: async () => {
      try {
        const raw = await apiClient.listSupplierAdapters()
        if (Array.isArray(raw) && raw.length > 0) {
          return raw as unknown as AdapterPreset[]
        }
      } catch {
        // fall back to built-in presets
      }
      return DEFAULT_ADAPTERS
    },
  })

  const adapters = adaptersQuery.data ?? DEFAULT_ADAPTERS
  const suppliers = suppliersQuery.data ?? []

  // Toolbar search & status filter
  const [supplierSearch, setSupplierSearch] = React.useState('')
  const [supplierStatusFilter, setSupplierStatusFilter] = React.useState<
    'all' | 'enabled' | 'disabled'
  >('all')

  const supplierCounts = React.useMemo(() => {
    let enabledCount = 0
    let disabledCount = 0
    for (const s of suppliers) {
      if (s.enabled) enabledCount++
      else disabledCount++
    }
    return { all: suppliers.length, enabled: enabledCount, disabled: disabledCount }
  }, [suppliers])

  const filteredSuppliers = React.useMemo(() => {
    const q = supplierSearch.trim().toLowerCase()
    return suppliers.filter((s) => {
      if (supplierStatusFilter === 'enabled' && !s.enabled) return false
      if (supplierStatusFilter === 'disabled' && s.enabled) return false
      if (q) {
        const hay =
          `${s.name} ${s.adapter} ${s.adapter_label ?? ''} ${s.base_url ?? ''}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [suppliers, supplierSearch, supplierStatusFilter])

  // Create/Edit Dialog trigger state
  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<SupplierRecord | null>(null)

  // Testing state
  const [testingId, setTestingId] = React.useState<number | null>(null)
  const [testResults, setTestResults] = React.useState<Record<number, SupplierTestResult>>({})

  // Delete state
  const [deleteTarget, setDeleteTarget] = React.useState<SupplierRecord | null>(null)

  // Catalog browser trigger state
  const [catalogMode, setCatalogMode] = React.useState<'closed' | 'single' | 'all'>('closed')
  const [catalogSupplier, setCatalogSupplier] = React.useState<SupplierRecord | null>(null)

  const hasCatalogSupplier = suppliers.some((s) => s.enabled && s.capabilities?.catalog)

  const openSingleCatalog = (sup: SupplierRecord) => {
    setCatalogSupplier(sup)
    setCatalogMode('single')
  }

  const openAllCatalog = () => {
    setCatalogSupplier(null)
    setCatalogMode('all')
  }

  const closeCatalog = () => {
    setCatalogMode('closed')
    setCatalogSupplier(null)
  }

  const openCreate = () => {
    setEditing(null)
    setModalOpen(true)
  }

  const openEdit = (sup: SupplierRecord) => {
    setEditing(sup)
    setModalOpen(true)
  }

  const deleteMutation = useMutation({
    mutationFn: async (sup: SupplierRecord) => {
      try {
        return await apiClient.deleteSupplier(sup.id, false)
      } catch (err) {
        if ((sup.product_count ?? 0) > 0) {
          return await apiClient.deleteSupplier(sup.id, true)
        }
        throw err
      }
    },
    onSuccess: () => {
      toast.success('货源已删除')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => {
      toast.error(errorMessage(err, '删除货源失败'))
    },
  })

  const handleTestBalance = async (sup: SupplierRecord) => {
    if (testingId === sup.id || isLocked(`sup:test:${sup.id}`)) return
    await runLocked(`sup:test:${sup.id}`, async () => {
      setTestingId(sup.id)
      try {
        const res = (await apiClient.testSupplier(sup.id)) as unknown as SupplierTestResult
        setTestResults((prev) => ({ ...prev, [sup.id]: res }))
        void qc.invalidateQueries({ queryKey: ['suppliers'] })
        if (res.ok === false) {
          toast.error(res.error || res.message || '货源连通性测试失败')
        } else {
          const bal = resolveTestBalance(res)
          const balStr = bal ? `余额 ${formatCurrency(bal.amount, bal.currency)}` : '连接正常'
          const latStr = res.latency_ms ? `（${res.latency_ms}ms）` : ''
          toast.success(`${sup.name}：${balStr}${latStr}`)
        }
      } catch (err) {
        toast.error(errorMessage(err, '测试货源连接失败'))
      } finally {
        setTestingId(null)
      }
    })
  }

  const handleReconcileSupplier = async (sup: SupplierRecord) => {
    if (isLocked(`sup:reconcile:${sup.id}`)) return
    await runLocked(`sup:reconcile:${sup.id}`, async () => {
      try {
        const res = (await apiClient.reconcileSupplierOrders(
          sup.id
        )) as unknown as SyncOrdersCostResponse
        void qc.invalidateQueries({ queryKey: ['suppliers'] })
        void qc.invalidateQueries({ queryKey: ['products'] })
        void qc.invalidateQueries({ queryKey: ['orders'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        toast.success(
          res.message ||
            `${sup.name}：已对账 ${res.orders_reconciled ?? 0} 笔订单成本，更新 ${res.products_updated ?? 0} 个商品进价`
        )
      } catch (err) {
        toast.error(errorMessage(err, '货源成本对账失败'))
      }
    })
  }

  const toggleEnabledMutation = useMutation({
    mutationFn: ({ id, next }: { id: number; next: boolean }) =>
      apiClient.patchSupplier(id, { enabled: next }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换状态失败')),
  })

  if (suppliersQuery.isLoading) {
    return (
      <div className="grid gap-4 md:grid-cols-2">
        <Skeleton className="h-52 rounded-xl" />
        <Skeleton className="h-52 rounded-xl" />
      </div>
    )
  }

  return (
    <div className="space-y-4">
      {/* Compact 1-Line Toolbar */}
      <div className="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-full sm:w-[220px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索上游货源"
              spellCheck={false}
              autoComplete="off"
              value={supplierSearch}
              onChange={(e) => setSupplierSearch(e.target.value)}
              placeholder="搜索货源名称或接口地址…"
              className="h-9 pl-8 text-xs"
            />
          </div>

          <div
            role="tablist"
            aria-label="货源状态筛选"
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs"
          >
            {(
              [
                { key: 'all', label: '全部', count: supplierCounts.all },
                { key: 'enabled', label: '已启用', count: supplierCounts.enabled },
                { key: 'disabled', label: '已停用', count: supplierCounts.disabled },
              ] as const
            ).map((tab) => {
              const active = supplierStatusFilter === tab.key
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setSupplierStatusFilter(tab.key)}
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

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          {hasCatalogSupplier && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-3 text-xs"
              onClick={openAllCatalog}
            >
              <BookOpen className="size-3.5" />
              浏览上游目录
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            onClick={() => void suppliersQuery.refetch()}
            disabled={suppliersQuery.isFetching}
          >
            <RefreshCw className={cn('size-3.5', suppliersQuery.isFetching && 'animate-spin')} />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            onClick={openCreate}
          >
            <Plus className="size-3.5" />
            新增货源
          </Button>
        </div>
      </div>

      {suppliers.length === 0 ? (
        <EmptyState
          icon={Waypoints}
          title="尚未配置上游货源"
          description="添加 HTTP 上游供货商后，发货规则即可启用自动代发、实时查价与成本倒挂熔断保护。"
          action={
            <Button type="button" size="sm" onClick={openCreate}>
              <Plus className="size-3.5" />
              新增货源
            </Button>
          }
        />
      ) : filteredSuppliers.length === 0 ? (
        <EmptyState
          icon={Waypoints}
          title="未找到匹配的货源"
          description="可尝试切换状态筛选或清空搜索关键词。"
          action={
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setSupplierSearch('')
                setSupplierStatusFilter('all')
              }}
            >
              查看全部货源
            </Button>
          }
        />
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {filteredSuppliers.map((sup) => (
            <SupplierCard
              key={sup.id}
              supplier={sup}
              testResult={testResults[sup.id]}
              isTesting={testingId === sup.id}
              isLocked={isLocked}
              onToggleEnabled={(s, next) =>
                void runLocked(`sup:toggle:${s.id}`, () =>
                  toggleEnabledMutation.mutateAsync({ id: s.id, next })
                )
              }
              onTestBalance={(s) => void handleTestBalance(s)}
              onReconcile={(s) => void handleReconcileSupplier(s)}
              onOpenCatalog={openSingleCatalog}
              onEdit={openEdit}
              onDelete={setDeleteTarget}
            />
          ))}
        </div>
      )}

      <SupplierFormDialog
        open={modalOpen}
        onOpenChange={setModalOpen}
        editing={editing}
        adapters={adapters}
      />

      <SupplierCatalogDialog
        mode={catalogMode}
        supplier={catalogSupplier}
        suppliers={suppliers}
        onClose={closeCatalog}
        onQuickCreateRule={onQuickCreateRule}
      />

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`删除货源「${deleteTarget?.name || ''}」？`}
        description={
          (deleteTarget?.product_count ?? 0) > 0
            ? `该货源当前关联了 ${deleteTarget?.product_count} 条发货规则。删除后这些规则将失去上游连接，确定继续吗？`
            : '删除后无法恢复，确定移除此上游货源吗？'
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`sup:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const target = deleteTarget
            void runLocked(`sup:del:${target.id}`, () => deleteMutation.mutateAsync(target))
          }
        }}
      />
    </div>
  )
}
