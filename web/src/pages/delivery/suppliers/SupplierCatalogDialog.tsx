import * as React from 'react'
import { useQuery } from '@tanstack/react-query'
import {
  AlertCircle,
  BookOpen,
  ChevronLeft,
  ChevronRight,
  Info,
  Plus,
  RefreshCw,
  Search,
} from 'lucide-react'
import { useActionLock } from '@/hooks/useActionLock'
import { api, apiClient, buildQuery } from '@/lib/api'
import { cn, errorMessage, formatCurrency, formatDateTime } from '@/lib/utils'
import type { SupplierRecord } from '@/types/index'
import { StatusBadge } from '@/components/common/StatusBadge'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import {
  CATALOG_PAGE_SIZE,
  isAutoDeliverable,
  resolveCostCny,
  translateDeliveryType,
  type CatalogItem,
  type CatalogResponse,
} from './supplierHelpers'
import { CatalogItemDetailPanel } from './CatalogItemDetailPanel'

export interface SupplierCatalogDialogProps {
  mode: 'closed' | 'single' | 'all'
  supplier: SupplierRecord | null
  suppliers: SupplierRecord[]
  onClose: () => void
  onQuickCreateRule?: (supplier: SupplierRecord, item: CatalogItem) => void
}

export function SupplierCatalogDialog({
  mode: catalogMode,
  supplier: catalogSupplier,
  suppliers,
  onClose,
  onQuickCreateRule,
}: SupplierCatalogDialogProps) {
  const { isLocked, runLocked } = useActionLock()
  const catalogOpen = catalogMode !== 'closed'

  const [catalogSearch, setCatalogSearch] = React.useState('')
  const [catalogFilter, setCatalogFilter] = React.useState<
    'all' | 'in_stock' | 'auto_only' | 'out_of_stock' | 'unmapped'
  >('all')
  const [catalogSort, setCatalogSort] = React.useState<
    'default' | 'price_asc' | 'price_desc' | 'stock_desc'
  >('default')
  const [catalogSupplierFilter, setCatalogSupplierFilter] = React.useState<string>('all')
  const [catalogPage, setCatalogPage] = React.useState(0)
  const [catalogRefreshNonce, setCatalogRefreshNonce] = React.useState(0)
  const [selectedCatalogItem, setSelectedCatalogItem] = React.useState<CatalogItem | null>(null)

  React.useEffect(() => {
    if (catalogOpen) {
      setCatalogSearch('')
      setCatalogFilter('all')
      setCatalogSort('default')
      setCatalogSupplierFilter('all')
      setCatalogRefreshNonce(0)
      setSelectedCatalogItem(null)
    }
  }, [catalogOpen, catalogMode, catalogSupplier?.id])

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
    enabled: catalogOpen,
  })

  const mappedSkuMap = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const p of productsQuery.data ?? []) {
      const uSku = (p.upstream_sku || '').trim()
      if (!uSku) continue
      if (p.supplier_id) {
        map.set(`${p.supplier_id}::${uSku}`, p.sku_code || p.name)
      }
      if (!map.has(`::${uSku}`)) {
        map.set(`::${uSku}`, p.sku_code || p.name)
      }
    }
    return map
  }, [productsQuery.data])

  const catalogQuery = useQuery({
    queryKey: ['supplier-catalog', catalogMode, catalogSupplier?.id ?? 'all', catalogRefreshNonce],
    enabled: catalogOpen,
    queryFn: async () => {
      const qs = buildQuery({
        refresh: catalogRefreshNonce > 0 ? 'true' : undefined,
      })
      if (catalogMode === 'all') {
        return api<CatalogResponse>(`/suppliers/catalog${qs}`)
      }
      if (!catalogSupplier) return { ok: true, items: [] } as CatalogResponse
      return api<CatalogResponse>(`/suppliers/${catalogSupplier.id}/catalog${qs}`)
    },
  })

  const rawCatalogItems = React.useMemo(() => {
    return catalogQuery.data?.items ?? catalogQuery.data?.products ?? []
  }, [catalogQuery.data])

  const supplierById = React.useMemo(() => {
    const map = new Map<number, SupplierRecord>()
    for (const s of suppliers) map.set(s.id, s)
    return map
  }, [suppliers])

  const selectedSupplier = React.useMemo(() => {
    if (!selectedCatalogItem) return null
    return (
      catalogSupplier ??
      (selectedCatalogItem.supplier_id
        ? supplierById.get(selectedCatalogItem.supplier_id)
        : undefined) ??
      null
    )
  }, [selectedCatalogItem, catalogSupplier, supplierById])

  const catalogStats = React.useMemo(() => {
    let inStock = 0
    let autoDeliverable = 0
    let outOfStock = 0
    let unmapped = 0
    for (const item of rawCatalogItems) {
      const oos = item.in_stock === false || item.stock === 0
      if (oos) outOfStock++
      else inStock++
      const supId = item.supplier_id ?? catalogSupplier?.id
      const sup = supId ? supplierById.get(supId) : (catalogSupplier ?? undefined)
      if (!oos && isAutoDeliverable(item, item.delivery_profile ?? sup?.delivery_profile)) {
        autoDeliverable++
      }
      const isMapped = Boolean(
        (supId ? mappedSkuMap.get(`${supId}::${item.sku}`) : undefined) ??
          mappedSkuMap.get(`::${item.sku}`)
      )
      if (!isMapped) unmapped++
    }
    return { total: rawCatalogItems.length, inStock, autoDeliverable, outOfStock, unmapped }
  }, [rawCatalogItems, catalogSupplier, supplierById, mappedSkuMap])

  const catalogSuppliersInList = React.useMemo(() => {
    const seen = new Map<number, string>()
    for (const item of rawCatalogItems) {
      if (item.supplier_id && !seen.has(item.supplier_id)) {
        seen.set(item.supplier_id, item.supplier_name || `货源 #${item.supplier_id}`)
      }
    }
    return Array.from(seen.entries())
  }, [rawCatalogItems])

  const filteredCatalog = React.useMemo(() => {
    const q = catalogSearch.trim().toLowerCase()
    const list = rawCatalogItems.filter((item) => {
      if (catalogMode === 'all' && catalogSupplierFilter !== 'all') {
        if (String(item.supplier_id ?? '') !== catalogSupplierFilter) return false
      }
      const oos = item.in_stock === false || item.stock === 0
      const supId = item.supplier_id ?? catalogSupplier?.id
      const sup = supId ? supplierById.get(supId) : (catalogSupplier ?? undefined)
      if (catalogFilter === 'in_stock' && oos) return false
      if (catalogFilter === 'auto_only') {
        if (oos || !isAutoDeliverable(item, item.delivery_profile ?? sup?.delivery_profile)) {
          return false
        }
      }
      if (catalogFilter === 'out_of_stock' && !oos) return false
      if (catalogFilter === 'unmapped') {
        const isMapped = Boolean(
          (supId ? mappedSkuMap.get(`${supId}::${item.sku}`) : undefined) ??
            mappedSkuMap.get(`::${item.sku}`)
        )
        if (isMapped) return false
      }
      if (!q) return true
      return (
        item.name.toLowerCase().includes(q) ||
        item.sku.toLowerCase().includes(q) ||
        (item.delivery_type || '').toLowerCase().includes(q) ||
        (item.description || '').toLowerCase().includes(q) ||
        (item.category || '').toLowerCase().includes(q) ||
        (item.supplier_name || '').toLowerCase().includes(q)
      )
    })
    if (catalogSort === 'default') return list
    const sorted = [...list]
    sorted.sort((a, b) => {
      const supA = (a.supplier_id ? supplierById.get(a.supplier_id) : catalogSupplier) ?? undefined
      const supB = (b.supplier_id ? supplierById.get(b.supplier_id) : catalogSupplier) ?? undefined
      if (catalogSort === 'price_asc' || catalogSort === 'price_desc') {
        const pa =
          resolveCostCny(a, a.delivery_profile ?? supA?.delivery_profile) ??
          Number.POSITIVE_INFINITY
        const pb =
          resolveCostCny(b, b.delivery_profile ?? supB?.delivery_profile) ??
          Number.POSITIVE_INFINITY
        return catalogSort === 'price_asc' ? pa - pb : pb - pa
      }
      const sa = a.in_stock === false ? -1 : (a.stock ?? 0)
      const sb = b.in_stock === false ? -1 : (b.stock ?? 0)
      return sb - sa
    })
    return sorted
  }, [
    rawCatalogItems,
    catalogSearch,
    catalogFilter,
    catalogSort,
    catalogMode,
    catalogSupplierFilter,
    catalogSupplier,
    supplierById,
    mappedSkuMap,
  ])

  React.useEffect(() => {
    setCatalogPage(0)
  }, [
    catalogSearch,
    catalogFilter,
    catalogSort,
    catalogMode,
    catalogSupplierFilter,
    catalogSupplier?.id,
  ])

  const catalogTotalPages = Math.max(1, Math.ceil(filteredCatalog.length / CATALOG_PAGE_SIZE))
  const safeCatalogPage = Math.min(catalogPage, catalogTotalPages - 1)
  const pagedCatalog = React.useMemo(
    () =>
      filteredCatalog.slice(
        safeCatalogPage * CATALOG_PAGE_SIZE,
        (safeCatalogPage + 1) * CATALOG_PAGE_SIZE
      ),
    [filteredCatalog, safeCatalogPage]
  )

  const handleQuickRule = (sup: SupplierRecord, item: CatalogItem) => {
    if (!onQuickCreateRule) return
    const key = `sup:quickrule:${sup.id}:${item.sku}`
    if (isLocked(key)) return
    void runLocked(key, async () => {
      onQuickCreateRule(sup, item)
      onClose()
    })
  }

  const selectedMappedLocalSku = selectedCatalogItem
    ? ((selectedSupplier
        ? mappedSkuMap.get(`${selectedSupplier.id}::${selectedCatalogItem.sku}`)
        : undefined) ?? mappedSkuMap.get(`::${selectedCatalogItem.sku}`))
    : undefined

  return (
    <Dialog open={catalogOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-6xl w-[calc(100%-2rem)] h-[88vh] max-h-[88vh] flex flex-col overflow-hidden p-0 gap-0">
        {/* Fixed Header */}
        <DialogHeader className="shrink-0 border-b px-6 pt-5 pb-3.5 pr-12">
          <DialogTitle className="flex items-center gap-2">
            <BookOpen className="size-4 text-primary shrink-0" />
            <span className="truncate">
              {catalogMode === 'all'
                ? '实时上游商品目录 — 全部已启用货源'
                : `实时上游商品目录 — ${catalogSupplier?.name}`}
            </span>
          </DialogTitle>
          <DialogDescription>
            点击任意商品行可查看完整详情、发货方式与自动履约链路；点击「建发货规则」可直接预填 SKU 并开启毛利保护。
          </DialogDescription>
        </DialogHeader>

        {/* Fixed Filter Toolbar */}
        <div className="shrink-0 space-y-2 border-b bg-muted/20 px-6 py-3">
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative flex-1 min-w-[200px]">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                aria-label="搜索上游商品名称或 SKU"
                placeholder="按商品名称、SKU、分类或发货方式关键字搜索…"
                spellCheck={false}
                autoComplete="off"
                value={catalogSearch}
                onChange={(e) => setCatalogSearch(e.target.value)}
                className="bg-background pl-8"
              />
            </div>
            {catalogMode === 'all' && catalogSuppliersInList.length > 1 && (
              <div className="w-[180px] shrink-0">
                <Select value={catalogSupplierFilter} onValueChange={setCatalogSupplierFilter}>
                  <SelectTrigger className="h-9 bg-background">
                    <SelectValue placeholder="全部货源" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部货源</SelectItem>
                    {catalogSuppliersInList.map(([id, label]) => (
                      <SelectItem key={id} value={String(id)}>
                        {label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            )}
            <div className="w-[150px] shrink-0">
              <Select
                value={catalogSort}
                onValueChange={(v) => setCatalogSort(v as typeof catalogSort)}
              >
                <SelectTrigger className="h-9 bg-background text-xs">
                  <SelectValue placeholder="排序方式" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">默认排序</SelectItem>
                  <SelectItem value="price_asc">成本从低到高</SelectItem>
                  <SelectItem value="price_desc">成本从高到低</SelectItem>
                  <SelectItem value="stock_desc">库存从高到低</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="bg-background"
              disabled={catalogQuery.isFetching}
              onClick={() => setCatalogRefreshNonce((n) => n + 1)}
            >
              <RefreshCw
                className={`size-3.5 ${catalogQuery.isFetching ? 'animate-spin' : ''}`}
              />
              强制刷新上游
            </Button>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
            <div className="flex flex-wrap items-center gap-1.5">
              {(
                [
                  { key: 'all', label: `全部 (${catalogStats.total})` },
                  { key: 'in_stock', label: `有货 (${catalogStats.inStock})` },
                  { key: 'auto_only', label: `可自动秒发 (${catalogStats.autoDeliverable})` },
                  { key: 'out_of_stock', label: `缺货 (${catalogStats.outOfStock})` },
                  { key: 'unmapped', label: `未建规则 (${catalogStats.unmapped})` },
                ] as const
              ).map((tab) => (
                <Button
                  key={tab.key}
                  type="button"
                  size="sm"
                  variant={catalogFilter === tab.key ? 'default' : 'outline'}
                  className="h-7 px-2.5 text-xs"
                  onClick={() => setCatalogFilter(tab.key)}
                >
                  {tab.label}
                </Button>
              ))}
            </div>
            <span className="hidden sm:inline text-[11px] text-muted-foreground">
              提示：点击商品行可查看「如何发货」与上游完整参数
            </span>
          </div>

          {catalogQuery.data?.errors && catalogQuery.data.errors.length > 0 && (
            <Alert variant="destructive" className="py-2">
              <AlertCircle className="size-4" />
              <AlertDescription className="text-xs break-all">
                部分货源拉取异常：{catalogQuery.data.errors.join('；')}
              </AlertDescription>
            </Alert>
          )}
        </div>

        {/* Scrollable Split Main Area */}
        <div className="flex flex-1 min-h-0 overflow-hidden">
          {/* Left: Independently Scrollable Catalog List */}
          <div
            className={cn(
              'flex-1 min-w-0 min-h-0 overflow-y-auto overflow-x-auto',
              selectedCatalogItem && 'hidden lg:block'
            )}
          >
            {catalogQuery.isLoading ? (
              <div className="space-y-2.5 p-5">
                <Skeleton className="h-12 w-full" />
                <Skeleton className="h-12 w-full" />
                <Skeleton className="h-12 w-full" />
                <Skeleton className="h-12 w-full" />
                <Skeleton className="h-12 w-full" />
              </div>
            ) : catalogQuery.isError || catalogQuery.data?.ok === false ? (
              <div className="p-6">
                <Alert variant="destructive">
                  <AlertCircle className="size-4" />
                  <AlertDescription>
                    {catalogQuery.data?.error ||
                      errorMessage(catalogQuery.error, '拉取上游目录失败，请检查 API Key 与网络')}
                  </AlertDescription>
                </Alert>
              </div>
            ) : filteredCatalog.length === 0 ? (
              <div className="p-10 text-center text-sm text-muted-foreground">
                未找到匹配的上游商品
              </div>
            ) : (
              <table className="w-full caption-bottom text-sm">
                <thead className="sticky top-0 z-10 bg-background/95 backdrop-blur-xs shadow-2xs [&_tr]:border-b">
                  <tr className="border-b">
                    <th className="text-muted-foreground h-10 px-4 text-left align-middle text-xs font-medium whitespace-nowrap">
                      商品名称 / SKU / 发货方式
                    </th>
                    <th className="text-muted-foreground h-10 px-3 text-right align-middle text-xs font-medium whitespace-nowrap">
                      上游成本
                    </th>
                    <th className="text-muted-foreground h-10 px-3 text-center align-middle text-xs font-medium whitespace-nowrap">
                      库存状态
                    </th>
                    <th className="text-muted-foreground h-10 px-4 text-right align-middle text-xs font-medium whitespace-nowrap">
                      操作
                    </th>
                  </tr>
                </thead>
                <tbody className="[&_tr:last-child]:border-0">
                  {pagedCatalog.map((item) => {
                    const outOfStock = item.in_stock === false || item.stock === 0
                    const resolvedSupplier =
                      catalogSupplier ??
                      (item.supplier_id ? supplierById.get(item.supplier_id) : undefined) ??
                      null
                    const mappedLocalSku =
                      (resolvedSupplier
                        ? mappedSkuMap.get(`${resolvedSupplier.id}::${item.sku}`)
                        : undefined) ?? mappedSkuMap.get(`::${item.sku}`)
                    const rowKey = `${item.supplier_id ?? resolvedSupplier?.id ?? 's'}-${item.sku}`
                    const isSelected =
                      selectedCatalogItem?.sku === item.sku &&
                      (selectedCatalogItem?.supplier_id ?? catalogSupplier?.id) ===
                        (item.supplier_id ?? resolvedSupplier?.id)
                    const delInfo = translateDeliveryType(item.delivery_type)

                    return (
                      <tr
                        key={rowKey}
                        onClick={() => setSelectedCatalogItem(item)}
                        className={cn(
                          'border-b transition-colors cursor-pointer',
                          isSelected
                            ? 'bg-primary/10 hover:bg-primary/12'
                            : 'hover:bg-muted/50'
                        )}
                      >
                        <td className="px-4 py-2.5 align-middle max-w-[400px]">
                          <div className="flex items-start gap-2.5 min-w-0">
                            {item.image_url && (
                              <img
                                src={item.image_url}
                                alt=""
                                loading="lazy"
                                className="mt-0.5 size-8 shrink-0 rounded-md border bg-muted object-cover"
                                onError={(e) => {
                                  e.currentTarget.style.display = 'none'
                                }}
                              />
                            )}
                            <div className="min-w-0 flex-1">
                              <div className="truncate font-medium leading-snug" title={item.name}>
                                {item.name}
                              </div>
                              <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                <code
                                  className="max-w-[180px] truncate rounded bg-muted px-1 py-0.5 font-mono text-[11px]"
                                  title={item.sku}
                                >
                                  {item.sku}
                                </code>
                                {catalogMode === 'all' && item.supplier_name && (
                                  <StatusBadge
                                    tone="neutral"
                                    label={item.supplier_name}
                                    className="text-[10px]"
                                  />
                                )}
                                {item.requires_email ? (
                                  <StatusBadge
                                    tone="warning"
                                    label="需买家邮箱"
                                    className="text-[10px]"
                                  />
                                ) : delInfo ? (
                                  <StatusBadge
                                    tone="neutral"
                                    label={delInfo.label}
                                    className="text-[10px]"
                                  />
                                ) : null}
                                {mappedLocalSku && (
                                  <StatusBadge
                                    tone="success"
                                    dot
                                    label={`已建规则 · ${mappedLocalSku}`}
                                    className="text-[10px]"
                                  />
                                )}
                              </div>
                            </div>
                          </div>
                        </td>
                        <td className="px-3 py-2.5 align-middle text-right tabular-nums whitespace-nowrap">
                          <div className="font-medium">
                            {item.price_cny !== null && item.price_cny !== undefined
                              ? formatCurrency(item.price_cny, 'CNY')
                              : item.price !== null && item.price !== undefined
                                ? formatCurrency(item.price, item.currency || 'USD')
                                : '—'}
                          </div>
                          {item.price !== null &&
                            item.price !== undefined &&
                            item.currency &&
                            item.currency !== 'CNY' && (
                              <div className="text-[11px] text-muted-foreground">
                                {formatCurrency(item.price, item.currency)}
                              </div>
                            )}
                        </td>
                        <td className="px-3 py-2.5 align-middle text-center whitespace-nowrap">
                          {outOfStock ? (
                            <StatusBadge tone="danger" label="缺货" dot className="text-[11px]" />
                          ) : item.stock !== null && item.stock !== undefined ? (
                            <StatusBadge
                              tone="success"
                              label={`库存 ${item.stock}`}
                              dot
                              className="text-[11px]"
                            />
                          ) : (
                            <StatusBadge tone="success" label="有货" dot className="text-[11px]" />
                          )}
                        </td>
                        <td
                          className="px-4 py-2.5 align-middle text-right whitespace-nowrap"
                          onClick={(e) => e.stopPropagation()}
                        >
                          <div className="flex items-center justify-end gap-1">
                            <Button
                              type="button"
                              size="sm"
                              variant={isSelected ? 'secondary' : 'ghost'}
                              className="h-7 px-2 text-xs"
                              onClick={() => setSelectedCatalogItem(item)}
                            >
                              <Info className="size-3.5" />
                              详情
                            </Button>
                            {onQuickCreateRule && resolvedSupplier && (
                              <Button
                                type="button"
                                size="sm"
                                variant={mappedLocalSku ? 'ghost' : 'outline'}
                                className="h-7 px-2 text-xs"
                                disabled={isLocked(
                                  `sup:quickrule:${resolvedSupplier.id}:${item.sku}`
                                )}
                                onClick={() => handleQuickRule(resolvedSupplier, item)}
                              >
                                <Plus className="size-3.5" />
                                {mappedLocalSku ? '再建' : '建规则'}
                              </Button>
                            )}
                          </div>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            )}
          </div>

          {/* Right: Independently Scrollable Product Detail & Delivery Explanation Panel */}
          {selectedCatalogItem && (
            <CatalogItemDetailPanel
              item={selectedCatalogItem}
              supplier={selectedSupplier}
              mappedLocalSku={selectedMappedLocalSku}
              catalogOpen={catalogOpen}
              isLocked={isLocked}
              onClose={() => setSelectedCatalogItem(null)}
              onQuickCreateRule={onQuickCreateRule ? handleQuickRule : undefined}
            />
          )}
        </div>

        {/* Fixed Bottom Footer with 50-row Client Pagination */}
        <DialogFooter className="shrink-0 flex flex-wrap flex-row items-center justify-between gap-2 sm:justify-between border-t bg-background px-6 py-3">
          <span className="text-xs text-muted-foreground tabular-nums">
            {filteredCatalog.length > 0
              ? `显示第 ${safeCatalogPage * CATALOG_PAGE_SIZE + 1}-${Math.min(
                  (safeCatalogPage + 1) * CATALOG_PAGE_SIZE,
                  filteredCatalog.length
                )} 条，共 ${filteredCatalog.length} / ${rawCatalogItems.length} 条上游商品`
              : `共 0 / ${rawCatalogItems.length} 条上游商品`}
            {catalogQuery.data?.fetched_at
              ? ` · 更新于 ${formatDateTime(catalogQuery.data.fetched_at)}`
              : ''}
          </span>
          <div className="flex flex-wrap items-center gap-2">
            {filteredCatalog.length > CATALOG_PAGE_SIZE && (
              <div className="flex items-center gap-1.5">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="min-h-8 px-2.5 text-xs"
                  disabled={safeCatalogPage <= 0}
                  onClick={() => setCatalogPage((p) => Math.max(0, p - 1))}
                >
                  <ChevronLeft className="size-3.5" />
                  上一页
                </Button>
                <span className="px-1.5 text-xs font-medium text-muted-foreground tabular-nums">
                  {safeCatalogPage + 1} / {catalogTotalPages}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="min-h-8 px-2.5 text-xs"
                  disabled={safeCatalogPage >= catalogTotalPages - 1}
                  onClick={() => setCatalogPage((p) => Math.min(catalogTotalPages - 1, p + 1))}
                >
                  下一页
                  <ChevronRight className="size-3.5" />
                </Button>
              </div>
            )}
            <Button type="button" variant="outline" size="sm" onClick={onClose}>
              关闭
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
