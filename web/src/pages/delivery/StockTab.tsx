import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  CalendarClock,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  CopyCheck,
  Database,
  Download,
  Eraser,
  FileUp,
  Loader2,
  MoreHorizontal,
  Plus,
  RefreshCw,
  Tag,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatusBadge } from '@/components/common/StatusBadge'
import {
  StockPasteAnalyzer,
  type StockPasteStats,
} from '@/components/common/StockPasteAnalyzer'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { getStockStatusToneMeta } from '@/lib/status-tokens'
import {
  cn,
  errorMessage,
  formatDateTime,
  parseApiDate,
} from '@/lib/utils'
import type {
  DeliveryProduct,
  InventoryImportResponse,
  InventoryItemRecord,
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
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

export interface StockTabProps {
  initialProductId?: number | null
}

type StockStatusTab = 'all' | 'available' | 'locked' | 'consumed' | 'expired'

const STOCK_PAGE_SIZE = 50

function resolveItemStatus(
  row: InventoryItemRecord,
  nowMs: number
): 'available' | 'locked' | 'consumed' | 'expired' {
  if (row.consumed || row.status === 'consumed' || Boolean(row.consumed_at)) {
    return 'consumed'
  }
  if (row.status === 'locked') {
    return 'locked'
  }
  if (row.expired || row.status === 'expired') {
    return 'expired'
  }
  if (row.expires_at) {
    const exp = parseApiDate(row.expires_at)
    if (exp && exp.getTime() <= nowMs) {
      return 'expired'
    }
  }
  return 'available'
}

export function StockTab({ initialProductId }: StockTabProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const fileInputRef = React.useRef<HTMLInputElement | null>(null)

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
  })
  const products = productsQuery.data ?? []

  const [selectedProductId, setSelectedProductId] = React.useState<string>(
    initialProductId ? String(initialProductId) : 'all'
  )
  const [statusFilter, setStatusFilter] = React.useState<StockStatusTab>('all')
  const [pageIndex, setPageIndex] = React.useState(0)

  React.useEffect(() => {
    setPageIndex(0)
  }, [selectedProductId, statusFilter])

  React.useEffect(() => {
    if (initialProductId) {
      setSelectedProductId(String(initialProductId))
    }
  }, [initialProductId])

  const inventoryQuery = useQuery({
    queryKey: ['inventory', selectedProductId, statusFilter],
    queryFn: () =>
      apiClient.listInventory({
        product_id: selectedProductId !== 'all' ? Number(selectedProductId) : undefined,
        status: statusFilter !== 'all' ? statusFilter : undefined,
        consumed: statusFilter === 'consumed' ? true : undefined,
      }),
  })

  // Batch import dialog state
  const [importOpen, setImportOpen] = React.useState(false)
  const [importProductId, setImportProductId] = React.useState<string>('')
  const [importText, setImportText] = React.useState('')
  const [importBatchTag, setImportBatchTag] = React.useState('')
  const [importExpiresAt, setImportExpiresAt] = React.useState('')
  const [showImportExtra, setShowImportExtra] = React.useState(false)
  const [pasteStats, setPasteStats] = React.useState<StockPasteStats | null>(null)
  const [importSummary, setImportSummary] =
    React.useState<InventoryImportResponse | null>(null)

  // Confirm dialogs
  const [deleteTarget, setDeleteTarget] =
    React.useState<InventoryItemRecord | null>(null)
  const [dedupConfirmOpen, setDedupConfirmOpen] = React.useState(false)
  const [purgeConfirmOpen, setPurgeConfirmOpen] = React.useState(false)
  const [exportingFormat, setExportingFormat] = React.useState<
    'txt' | 'csv' | null
  >(null)

  const productMap = React.useMemo(() => {
    const map = new Map<number, string>()
    for (const p of products) map.set(p.id, `${p.name} (${p.sku_code})`)
    return map
  }, [products])

  const stockModeProducts = React.useMemo(
    () =>
      products.filter(
        (p) =>
          (p.delivery_mode === 'stock' || p.delivery_mode === 'supplier') &&
          p.active !== false
      ),
    [products]
  )

  const lowStockRules = React.useMemo<DeliveryProduct[]>(() => {
    return stockModeProducts.filter((p) => {
      if (p.delivery_mode !== 'stock') return false
      const threshold = p.low_stock_threshold ?? p.low_stock_alert ?? 5
      return p.stock_available <= Math.max(1, threshold)
    })
  }, [stockModeProducts])

  const zeroStockRules = React.useMemo<DeliveryProduct[]>(
    () => lowStockRules.filter((p) => p.stock_available <= 0),
    [lowStockRules]
  )

  const openImport = (targetProductId?: number) => {
    const stockProd = products.find(
      (p) => p.delivery_mode === 'stock' || p.delivery_mode === 'supplier'
    )
    const defaultId = targetProductId
      ? String(targetProductId)
      : selectedProductId !== 'all'
        ? selectedProductId
        : stockProd
          ? String(stockProd.id)
          : products[0]
            ? String(products[0].id)
            : ''
    setImportProductId(defaultId)
    setImportText('')
    setImportBatchTag('')
    setImportExpiresAt('')
    setShowImportExtra(false)
    setPasteStats(null)
    setImportSummary(null)
    setImportOpen(true)
  }

  const selectedImportProduct = React.useMemo(
    () => products.find((p) => String(p.id) === importProductId) ?? null,
    [products, importProductId]
  )

  const isNonStockTarget = Boolean(
    selectedImportProduct &&
      selectedImportProduct.delivery_mode !== 'stock' &&
      selectedImportProduct.delivery_mode !== 'supplier'
  )

  const dedupedLines = React.useMemo(() => {
    const seen = new Set<string>()
    const out: string[] = []
    for (const raw of importText.split(/\r?\n/)) {
      const trimmed = raw.trim()
      if (!trimmed || seen.has(trimmed)) continue
      seen.add(trimmed)
      out.push(trimmed)
    }
    return out
  }, [importText])

  const netValidCount = React.useMemo(() => {
    if (isNonStockTarget) return 0
    if (
      pasteStats &&
      !pasteStats.isBlockedByRuleMode &&
      pasteStats.dedupedLines.length === dedupedLines.length &&
      pasteStats.netDatabaseImportable !== null
    ) {
      return pasteStats.netDatabaseImportable
    }
    return dedupedLines.length
  }, [isNonStockTarget, pasteStats, dedupedLines.length])

  const handleFileUpload = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    if (!file) return
    try {
      const text = await file.text()
      setImportText((prev) =>
        prev.trim() ? `${prev.trim()}\n${text.trim()}` : text.trim()
      )
      toast.success(`已读取文件「${file.name}」`)
    } catch {
      toast.error('读取文件失败')
    } finally {
      e.target.value = ''
    }
  }

  const invalidateAllStock = () => {
    void qc.invalidateQueries({ queryKey: ['inventory'] })
    void qc.invalidateQueries({ queryKey: ['products'] })
    void qc.invalidateQueries({ queryKey: ['dashboard'] })
  }

  const importMutation = useMutation({
    mutationFn: async () => {
      if (
        !selectedImportProduct ||
        (selectedImportProduct.delivery_mode !== 'stock' &&
          selectedImportProduct.delivery_mode !== 'supplier')
      ) {
        throw new Error('所选发货规则不支持卡密库存，请选择卡密或货源代发规则')
      }
      let expiresIso: string | undefined
      if (importExpiresAt.trim()) {
        const parsed = new Date(importExpiresAt)
        if (Number.isNaN(parsed.getTime())) {
          throw new Error('过期时间格式无效')
        }
        expiresIso = parsed.toISOString()
      }
      return apiClient.importProductStock(Number(importProductId), {
        lines: dedupedLines,
        expires_at: expiresIso,
        batch_tag: importBatchTag.trim() || undefined,
        skip_duplicates: true,
      })
    },
    onSuccess: (res) => {
      setImportSummary(res)
      setImportText('')
      setPasteStats(null)
      toast.success(
        `成功导入 ${res.added} 个卡密${
          res.skipped_duplicates > 0 ? `（跳过重复 ${res.skipped_duplicates} 个）` : ''
        }`
      )
      invalidateAllStock()
    },
    onError: (err) => toast.error(errorMessage(err, '导入卡密失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteInventoryItem(id),
    onSuccess: () => {
      toast.success('已删除该条未核销卡密')
      setDeleteTarget(null)
      invalidateAllStock()
    },
    onError: (err) => toast.error(errorMessage(err, '删除卡密失败')),
  })

  const targetProductIds = React.useMemo(() => {
    if (selectedProductId !== 'all') {
      return [Number(selectedProductId)]
    }
    return products.map((p) => p.id)
  }, [selectedProductId, products])

  const dedupMutation = useMutation({
    mutationFn: async () => {
      let removedTotal = 0
      for (const pid of targetProductIds) {
        const res = await apiClient.dedupProductStock(pid)
        removedTotal += res.removed
      }
      return removedTotal
    },
    onSuccess: (removedTotal) => {
      setDedupConfirmOpen(false)
      invalidateAllStock()
      toast.success(
        removedTotal > 0
          ? `去重完成：清理了 ${removedTotal} 个重复卡密`
          : '库存无重复卡密'
      )
    },
    onError: (err) => toast.error(errorMessage(err, '一键去重失败')),
  })

  const purgeExpiredMutation = useMutation({
    mutationFn: async () => {
      let deletedTotal = 0
      for (const pid of targetProductIds) {
        const res = await apiClient.purgeProductStock(pid, { scope: 'expired' })
        deletedTotal += res.deleted
      }
      return deletedTotal
    },
    onSuccess: (deletedTotal) => {
      setPurgeConfirmOpen(false)
      invalidateAllStock()
      toast.success(
        deletedTotal > 0
          ? `已清除 ${deletedTotal} 个过期卡密`
          : '当前没有已过期卡密'
      )
    },
    onError: (err) => toast.error(errorMessage(err, '清理过期卡密失败')),
  })

  const handleExport = async (format: 'txt' | 'csv') => {
    if (exportingFormat !== null || isLocked(`stock:export:${format}`)) return
    let pid: number | null = null
    if (selectedProductId !== 'all') {
      pid = Number(selectedProductId)
    } else if (products.length === 1) {
      pid = products[0].id
    } else {
      toast.info('请先在左侧选择要导出的具体发货规则')
      return
    }
    const targetPid = pid
    await runLocked(`stock:export:${format}`, async () => {
      setExportingFormat(format)
      try {
        const { filename } = await apiClient.exportProductStock(targetPid, {
          status: statusFilter,
          format,
        })
        toast.success(`已导出卡密文件：${filename}`)
      } catch (err) {
        toast.error(errorMessage(err, '导出卡密失败'))
      } finally {
        setExportingFormat(null)
      }
    })
  }

  const rawItems = inventoryQuery.data?.items ?? []
  const rawCounts = inventoryQuery.data?.counts ?? {}
  const nowMs = Date.now()

  const items = React.useMemo(() => {
    const ts = Date.now()
    if (statusFilter === 'all') return rawItems
    return rawItems.filter((r) => resolveItemStatus(r, ts) === statusFilter)
  }, [rawItems, statusFilter])

  const totalPages = Math.max(1, Math.ceil(items.length / STOCK_PAGE_SIZE))
  const safePageIndex = Math.min(pageIndex, totalPages - 1)
  const pagedItems = React.useMemo(
    () =>
      items.slice(
        safePageIndex * STOCK_PAGE_SIZE,
        (safePageIndex + 1) * STOCK_PAGE_SIZE
      ),
    [items, safePageIndex]
  )

  const statusCounts = React.useMemo(() => {
    const ts = Date.now()
    let localAvail = 0
    let localLocked = 0
    let localConsumed = 0
    let localExpired = 0
    for (const r of rawItems) {
      const st = resolveItemStatus(r, ts)
      if (st === 'consumed') localConsumed++
      else if (st === 'locked') localLocked++
      else if (st === 'expired') localExpired++
      else localAvail++
    }
    const available = rawCounts.available ?? localAvail
    const locked = rawCounts.locked ?? localLocked
    const consumed = rawCounts.consumed ?? rawCounts.used ?? localConsumed
    const expired = rawCounts.expired ?? localExpired
    const all =
      rawCounts.all ?? rawCounts.total ?? available + locked + consumed + expired
    return { all, available, locked, consumed, expired }
  }, [rawItems, rawCounts])

  const selectedProductLabel =
    selectedProductId !== 'all'
      ? productMap.get(Number(selectedProductId)) || `规则 #${selectedProductId}`
      : '全部发货规则'

  return (
    <div className="space-y-4">
      {/* Slim 1-Line Alert ONLY when zero/low stock exists */}
      {zeroStockRules.length > 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-rose-200/90 bg-rose-50/75 px-3.5 py-2 text-xs text-rose-950 shadow-2xs dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-100">
          <div className="flex items-center gap-2 min-w-0">
            <AlertTriangle className="size-3.5 shrink-0 text-rose-600 dark:text-rose-300" />
            <span className="truncate">
              <strong>卡密已耗尽：</strong>
              {zeroStockRules.map((r) => `「${r.name}」`).join('、')} 可用库存为 0
            </span>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-7 shrink-0 border-rose-300/90 bg-white px-2.5 text-xs font-medium text-rose-800 shadow-2xs hover:bg-rose-100/60 hover:text-rose-950 dark:border-rose-400/35 dark:bg-rose-950/40 dark:text-rose-100 dark:hover:bg-rose-500/20"
            onClick={() => openImport(zeroStockRules[0].id)}
          >
            补充卡密
          </Button>
        </div>
      ) : lowStockRules.length > 0 ? (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-200/90 bg-amber-50/80 px-3.5 py-2 text-xs text-amber-950 shadow-2xs dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-100">
          <div className="flex items-center gap-2 min-w-0">
            <AlertTriangle className="size-3.5 shrink-0 text-amber-700 dark:text-amber-300" />
            <span className="truncate">
              <strong>低库存预警：</strong>
              {lowStockRules
                .map((r) => `「${r.name}」剩 ${r.stock_available} 个`)
                .join('、')}
            </span>
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-7 shrink-0 border-amber-300/90 bg-white px-2.5 text-xs font-medium text-amber-950 shadow-2xs hover:bg-amber-100/60 hover:text-amber-950 dark:border-amber-400/35 dark:bg-amber-950/40 dark:text-amber-100 dark:hover:bg-amber-500/20"
            onClick={() => openImport(lowStockRules[0].id)}
          >
            补充卡密
          </Button>
        </div>
      ) : null}

      {/* Compact 1-Line Toolbar: Product Selector + Status Filter Pills + Right Batch Import */}
      <div className="flex flex-col gap-2.5 xl:flex-row xl:items-center xl:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <div className="w-full min-w-0 sm:w-56">
            <Select value={selectedProductId} onValueChange={setSelectedProductId}>
              <SelectTrigger aria-label="按发货规则筛选卡密" className="h-9 text-xs">
                <SelectValue placeholder="按发货规则筛选" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部发货规则</SelectItem>
                {products.map((p) => (
                  <SelectItem key={p.id} value={String(p.id)}>
                    {p.name}（可用 {p.stock_available}）
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div
            role="tablist"
            aria-label="卡密状态筛选"
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs"
          >
            {(
              [
                { key: 'all', label: '全部', count: statusCounts.all },
                { key: 'available', label: '可用', count: statusCounts.available },
                { key: 'locked', label: '锁定中', count: statusCounts.locked },
                { key: 'consumed', label: '已核销', count: statusCounts.consumed },
                { key: 'expired', label: '已过期', count: statusCounts.expired },
              ] as const
            ).map((tab) => {
              const active = statusFilter === tab.key
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setStatusFilter(tab.key)}
                  className={cn(
                    'inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 font-medium transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    active
                      ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  <span>{tab.label}</span>
                  <span
                    className={cn(
                      'font-mono text-[11px] tabular-nums',
                      tab.key === 'expired' && tab.count > 0
                        ? 'text-destructive'
                        : tab.key === 'locked' && tab.count > 0
                          ? 'text-amber-700 dark:text-amber-300'
                          : ''
                    )}
                  >
                    {tab.count}
                  </span>
                </button>
              )
            })}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            onClick={() => void inventoryQuery.refetch()}
            disabled={inventoryQuery.isFetching}
          >
            <RefreshCw
              className={cn('size-3.5', inventoryQuery.isFetching && 'animate-spin')}
            />
            刷新
          </Button>

          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 px-2.5 text-xs"
                disabled={products.length === 0}
              >
                <MoreHorizontal className="size-3.5" />
                维护与导出
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem
                disabled={dedupMutation.isPending || isLocked('stock:dedup')}
                onClick={() => setDedupConfirmOpen(true)}
              >
                <CopyCheck className="size-4" />
                一键清理重复卡密
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={purgeExpiredMutation.isPending || isLocked('stock:purge')}
                onClick={() => setPurgeConfirmOpen(true)}
              >
                <Eraser className="size-4" />
                清理已过期卡密 ({statusCounts.expired})
              </DropdownMenuItem>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                disabled={
                  exportingFormat !== null ||
                  isLocked('stock:export:txt') ||
                  isLocked('stock:export:csv')
                }
                onClick={() => void handleExport('txt')}
              >
                <Download className="size-4" />
                导出 TXT 备份
              </DropdownMenuItem>
              <DropdownMenuItem
                disabled={
                  exportingFormat !== null ||
                  isLocked('stock:export:txt') ||
                  isLocked('stock:export:csv')
                }
                onClick={() => void handleExport('csv')}
              >
                <Download className="size-4" />
                导出 CSV 表格
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>

          <Button
            type="button"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            onClick={() => openImport()}
            disabled={products.length === 0}
          >
            <Plus className="size-3.5" />
            批量导入卡密
          </Button>
        </div>
      </div>

      {inventoryQuery.isLoading ? (
        <Skeleton className="h-64 w-full rounded-lg" />
      ) : items.length === 0 ? (
        <EmptyState
          icon={Database}
          title={
            products.length === 0
              ? '请先在「发货规则」创建卡密规则'
              : statusFilter === 'locked'
                ? '当前没有锁定中的卡密'
                : statusFilter === 'expired'
                  ? '没有已过期的卡密'
                  : statusFilter === 'consumed'
                    ? '暂无已核销的卡密记录'
                    : '暂无卡密库存'
          }
          description={
            products.length === 0
              ? '创建一条「一单一码卡密」模式的发货规则后，即可在此批量导入激活码或账号凭证。'
              : '支持每行一条直接粘贴导入，系统自动过滤空行、重复项并与库内库存比对冲突。'
          }
          action={
            <Button
              type="button"
              size="sm"
              onClick={() => openImport()}
              disabled={products.length === 0}
            >
              <Plus className="size-3.5" />
              批量导入卡密
            </Button>
          }
        />
      ) : (
        <>
          {/* Mobile Stock Cards */}
          <div className="space-y-2.5 md:hidden">
            {pagedItems.map((row) => {
              const st = resolveItemStatus(row, nowMs)
              const stMeta = getStockStatusToneMeta(st)
              const tsValue =
                st === 'consumed'
                  ? row.consumed_at
                  : st === 'locked' && row.locked_at
                    ? row.locked_at
                    : row.created_at
              const tsPrefix =
                st === 'consumed'
                  ? '核销于 '
                  : st === 'locked' && row.locked_at
                    ? '锁定于 '
                    : '导入于 '
              return (
                <Card key={row.id}>
                  <CardContent className="p-3.5 space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="truncate text-xs font-medium">
                        {productMap.get(row.product_id) || `规则 #${row.product_id}`}
                      </span>
                      <StatusBadge
                        tone={stMeta.tone}
                        label={stMeta.shortLabel || stMeta.label}
                        dot={stMeta.dot}
                        className="text-[11px]"
                      />
                    </div>
                    <div className="flex items-center justify-between gap-2 rounded-md bg-muted/40 px-2.5 py-2">
                      <CopyableText
                        value={row.content || row.content_masked || ''}
                        display={row.content_masked || row.content || '••••••'}
                        label={`卡密 #${row.id}`}
                        size="xs"
                        className="max-w-full"
                        textClassName="break-all whitespace-normal"
                      />
                    </div>
                    {(row.order_no || row.locked_order_no) && (
                      <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                        <span>关联订单：</span>
                        <CopyableText
                          value={(row.order_no || row.locked_order_no) ?? ''}
                          label="关联订单号"
                          size="xs"
                          truncateMaxWidth="max-w-[200px]"
                        />
                      </div>
                    )}
                    <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                      <RelativeTimeTicker value={tsValue} prefix={tsPrefix} />
                      {st !== 'consumed' && st !== 'locked' && (
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-7 px-2.5 text-xs text-destructive hover:text-destructive"
                          disabled={isLocked(`stock:del:${row.id}`)}
                          onClick={() => setDeleteTarget(row)}
                        >
                          <Trash2 className="size-3" />
                          删除
                        </Button>
                      )}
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
                  <TableHead className="w-16">ID</TableHead>
                  <TableHead>关联规则</TableHead>
                  <TableHead>卡密内容（掩码脱敏）</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>有效期</TableHead>
                  <TableHead>关联订单</TableHead>
                  <TableHead>时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {pagedItems.map((row) => {
                  const st = resolveItemStatus(row, nowMs)
                  const stMeta = getStockStatusToneMeta(st)
                  const tsValue =
                    st === 'consumed'
                      ? row.consumed_at
                      : st === 'locked' && row.locked_at
                        ? row.locked_at
                        : row.created_at
                  const tsPrefix =
                    st === 'consumed'
                      ? '核销 '
                      : st === 'locked' && row.locked_at
                        ? '锁定 '
                        : '导入 '
                  return (
                    <TableRow key={row.id}>
                      <TableCell className="max-w-[140px] truncate font-mono text-xs text-muted-foreground tabular-nums">
                        #{row.id}
                      </TableCell>
                      <TableCell className="max-w-[190px] truncate text-sm">
                        {productMap.get(row.product_id) || `规则 #${row.product_id}`}
                      </TableCell>
                      <TableCell className="max-w-[260px]">
                        <div>
                          <CopyableText
                            value={row.content || row.content_masked || ''}
                            display={row.content_masked || row.content || '••••••'}
                            label={`卡密 #${row.id}`}
                            size="xs"
                            truncateMaxWidth="max-w-[220px]"
                          />
                        </div>
                        {row.batch_tag && (
                          <div className="mt-0.5 inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                            <Tag className="size-2.5" />
                            {row.batch_tag}
                          </div>
                        )}
                      </TableCell>
                      <TableCell>
                        <StatusBadge
                          tone={stMeta.tone}
                          label={stMeta.shortLabel}
                          dot={stMeta.dot}
                          title={stMeta.description}
                          className="text-[11px]"
                        />
                      </TableCell>
                      <TableCell className="text-xs whitespace-nowrap">
                        {row.expires_at ? (
                          <span
                            className={cn(
                              'font-mono tabular-nums',
                              st === 'expired'
                                ? 'font-medium text-destructive'
                                : 'text-muted-foreground'
                            )}
                          >
                            {formatDateTime(row.expires_at)}
                          </span>
                        ) : (
                          <span className="text-muted-foreground">长期有效</span>
                        )}
                      </TableCell>
                      <TableCell className="max-w-[180px] text-xs text-muted-foreground">
                        {row.order_no || row.locked_order_no ? (
                          <CopyableText
                            value={(row.order_no || row.locked_order_no) ?? ''}
                            label="关联订单号"
                            size="xs"
                            truncateMaxWidth="max-w-[150px]"
                          />
                        ) : row.order_id ? (
                          <span className="font-mono">#{row.order_id}</span>
                        ) : row.locked_order_id ? (
                          <span className="font-mono">#{row.locked_order_id}</span>
                        ) : row.consumed_order_id ? (
                          <span className="font-mono">#{row.consumed_order_id}</span>
                        ) : (
                          '—'
                        )}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                        <RelativeTimeTicker value={tsValue} prefix={tsPrefix} />
                      </TableCell>
                      <TableCell className="text-right">
                        {st !== 'consumed' && st !== 'locked' ? (
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            className="text-destructive hover:text-destructive"
                            disabled={isLocked(`stock:del:${row.id}`)}
                            onClick={() => setDeleteTarget(row)}
                            title="删除未核销卡密"
                            aria-label={`删除卡密 #${row.id}`}
                          >
                            <Trash2 className="size-3.5" />
                          </Button>
                        ) : (
                          <span className="text-xs text-muted-foreground">—</span>
                        )}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>

          {/* 50-Row Client Pagination */}
          {items.length > STOCK_PAGE_SIZE && (
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <div className="tabular-nums">
                显示第 {safePageIndex * STOCK_PAGE_SIZE + 1} -{' '}
                {Math.min((safePageIndex + 1) * STOCK_PAGE_SIZE, items.length)} 条，共{' '}
                {items.length} 条卡密
              </div>
              <div className="flex items-center gap-1.5">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-8 px-2.5 text-xs"
                  disabled={safePageIndex <= 0}
                  onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
                >
                  <ChevronLeft className="size-3.5" />
                  上一页
                </Button>
                <span className="px-1.5 font-medium tabular-nums">
                  {safePageIndex + 1} / {totalPages}
                </span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-8 px-2.5 text-xs"
                  disabled={safePageIndex >= totalPages - 1}
                  onClick={() => setPageIndex((p) => Math.min(totalPages - 1, p + 1))}
                >
                  下一页
                  <ChevronRight className="size-3.5" />
                </Button>
              </div>
            </div>
          )}
        </>
      )}

      {/* Batch Import Dialog */}
      <Dialog open={importOpen} onOpenChange={setImportOpen}>
        <DialogContent className="sm:max-w-2xl max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">批量导入卡密</DialogTitle>
            <DialogDescription className="text-xs">
              每行一条卡密或账号凭证，实时识别空行、粘贴内重复与现有库存冲突。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1 min-w-0">
            <div className="space-y-1.5">
              <Label htmlFor="import-product" className="text-xs font-medium">
                目标发货规则 *
              </Label>
              <Select value={importProductId} onValueChange={setImportProductId}>
                <SelectTrigger id="import-product" className="h-9 text-xs">
                  <SelectValue placeholder="选择要存入卡密的发货规则" />
                </SelectTrigger>
                <SelectContent>
                  {products.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                      {p.delivery_mode === 'stock'
                        ? `（当前可用 ${p.stock_available} 个）`
                        : p.delivery_mode === 'supplier'
                          ? `（货源代发 · 卡密优先，当前 ${p.stock_available} 个）`
                          : '（不支持卡密）'}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <StockPasteAnalyzer
              productId={importProductId ? Number(importProductId) : null}
              deliveryMode={selectedImportProduct?.delivery_mode ?? null}
              productName={selectedImportProduct?.name}
              value={importText}
              onChange={setImportText}
              batchTag={importBatchTag}
              expiresAt={importExpiresAt}
              onStatsChange={setPasteStats}
              rows={7}
              textareaId="import-lines"
              headerExtra={
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Label htmlFor="import-lines" className="text-xs font-medium">
                    卡密内容（每行一条）*
                  </Label>
                  <div className="flex items-center gap-2">
                    <input
                      ref={fileInputRef}
                      type="file"
                      accept=".txt,.csv"
                      className="hidden"
                      aria-label="选择本地卡密文本文件"
                      onChange={(e) => void handleFileUpload(e)}
                    />
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      onClick={() => fileInputRef.current?.click()}
                    >
                      <FileUp className="size-3.5" />
                      或从 TXT 文件读取
                    </Button>
                  </div>
                </div>
              }
            />

            {/* Optional batch tag & expiry */}
            <div className="rounded-lg border bg-muted/15">
              <button
                type="button"
                aria-expanded={showImportExtra}
                onClick={() => setShowImportExtra((prev) => !prev)}
                className="flex h-9 w-full items-center justify-between px-3 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
              >
                <span>选填：批次标签与卡密有效期</span>
                {showImportExtra ? (
                  <ChevronDown className="size-3.5" />
                ) : (
                  <ChevronRight className="size-3.5" />
                )}
              </button>
              {showImportExtra && (
                <div className="grid gap-3 border-t p-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="import-batch-tag" className="flex items-center gap-1 text-xs">
                      <Tag className="size-3.5 text-muted-foreground" />
                      批次备注
                    </Label>
                    <Input
                      id="import-batch-tag"
                      spellCheck={false}
                      autoComplete="off"
                      value={importBatchTag}
                      onChange={(e) => setImportBatchTag(e.target.value)}
                      placeholder="如：12月第一批"
                      className="h-8 bg-background text-xs"
                    />
                  </div>

                  <div className="min-w-0 space-y-1.5">
                    <div className="flex items-center justify-between">
                      <Label htmlFor="import-expires-at" className="flex items-center gap-1 text-xs">
                        <CalendarClock className="size-3.5 text-muted-foreground" />
                        到期时间
                      </Label>
                      {importExpiresAt && (
                        <button
                          type="button"
                          onClick={() => setImportExpiresAt('')}
                          className="text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                        >
                          清除
                        </button>
                      )}
                    </div>
                    <Input
                      id="import-expires-at"
                      type="datetime-local"
                      value={importExpiresAt}
                      onChange={(e) => setImportExpiresAt(e.target.value)}
                      className="h-8 bg-background text-xs font-mono"
                    />
                  </div>
                </div>
              )}
            </div>

            {importSummary && (
              <Alert className="border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                <CheckCircle2 className="size-4 text-emerald-600" />
                <AlertTitle>导入成功</AlertTitle>
                <AlertDescription className="text-xs">
                  新增入库 <strong>{importSummary.added}</strong> 个卡密
                  {importSummary.skipped_duplicates > 0 && (
                    <>
                      ，跳过重复 <strong>{importSummary.skipped_duplicates}</strong> 个
                    </>
                  )}
                  {' · '}当前可用库存共 <strong>{importSummary.available}</strong> 个。
                </AlertDescription>
              </Alert>
            )}
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={
                importMutation.isPending || isLocked(`stock:import:${importProductId}`)
              }
              onClick={() => setImportOpen(false)}
            >
              关闭
            </Button>
            <ActionLockButton
              lockKey={`stock:import:${importProductId || 'none'}`}
              externalLoading={importMutation.isPending}
              loadingText="正在导入…"
              size="sm"
              className="min-h-9 px-4"
              disabled={
                !importProductId ||
                isNonStockTarget ||
                dedupedLines.length === 0 ||
                netValidCount === 0
              }
              onAction={() =>
                runLocked(`stock:import:${importProductId}`, () =>
                  importMutation.mutateAsync()
                )
              }
            >
              {isNonStockTarget
                ? '当前规则不支持导入卡密'
                : netValidCount > 0
                  ? `确认导入 (${netValidCount} 条)`
                  : dedupedLines.length > 0
                    ? '确认导入 (0 条净新增)'
                    : '确认导入'}
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Single Item Confirm */}
      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title="删除该条未核销卡密？"
        description={`确定删除卡密 #${deleteTarget?.id}（${deleteTarget?.content_masked || '••••'}）吗？历史已发订单记录不受影响。`}
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`stock:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const id = deleteTarget.id
            void runLocked(`stock:del:${id}`, () => deleteMutation.mutateAsync(id))
          }
        }}
      />

      {/* One-Click Dedup Confirm */}
      <ConfirmDialog
        open={dedupConfirmOpen}
        onOpenChange={setDedupConfirmOpen}
        title="一键清理重复卡密？"
        description={`扫描「${selectedProductLabel}」下未核销的可用卡密，保留最早入库的一条并移除其余重复副本。`}
        confirmLabel="执行去重"
        loading={dedupMutation.isPending || isLocked('stock:dedup')}
        onConfirm={() => {
          void runLocked('stock:dedup', () => dedupMutation.mutateAsync())
        }}
      />

      {/* Purge Expired Confirm */}
      <ConfirmDialog
        open={purgeConfirmOpen}
        onOpenChange={setPurgeConfirmOpen}
        title="确认清理已过期卡密？"
        description={`将清除「${selectedProductLabel}」下所有已过期且未核销的卡密（共 ${statusCounts.expired} 个）。`}
        confirmLabel="确认清理"
        variant="destructive"
        loading={purgeExpiredMutation.isPending || isLocked('stock:purge')}
        onConfirm={() => {
          void runLocked('stock:purge', () => purgeExpiredMutation.mutateAsync())
        }}
      />
    </div>
  )
}
