import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CalendarClock,
  CheckCircle2,
  ClockAlert,
  CopyCheck,
  Database,
  Download,
  Eraser,
  FileUp,
  Loader2,
  Plus,
  RefreshCw,
  Tag,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatDateTime,
  parseApiDate,
} from '@/lib/utils'
import type {
  InventoryImportResponse,
  InventoryItemRecord,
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
import { Textarea } from '@/components/ui/textarea'

export interface StockTabProps {
  initialProductId?: number | null
}

type StockStatusTab = 'all' | 'available' | 'consumed' | 'expired'

function resolveItemStatus(
  row: InventoryItemRecord,
  nowMs: number
): 'available' | 'consumed' | 'expired' {
  if (row.consumed || row.status === 'consumed' || Boolean(row.consumed_at)) {
    return 'consumed'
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
  const [nowMs, setNowMs] = React.useState(() => Date.now())

  React.useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 30_000)
    return () => window.clearInterval(timer)
  }, [])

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

  const openImport = () => {
    const stockProd = products.find((p) => p.delivery_mode === 'stock')
    const defaultId =
      selectedProductId !== 'all'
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
    setImportSummary(null)
    setImportOpen(true)
  }

  const parsedLines = React.useMemo(
    () =>
      importText
        .split(/\r?\n/)
        .map((line) => line.trim())
        .filter(Boolean),
    [importText]
  )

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
      let expiresIso: string | undefined
      if (importExpiresAt.trim()) {
        const parsed = new Date(importExpiresAt)
        if (Number.isNaN(parsed.getTime())) {
          throw new Error('过期时间格式无效')
        }
        expiresIso = parsed.toISOString()
      }
      return apiClient.importProductStock(Number(importProductId), {
        lines: parsedLines,
        expires_at: expiresIso,
        batch_tag: importBatchTag.trim() || undefined,
        skip_duplicates: true,
      })
    },
    onSuccess: (res) => {
      setImportSummary(res)
      setImportText('')
      toast.success(
        `新增 ${res.added} 条，自动跳过重复 ${res.skipped_duplicates} 条`
      )
      invalidateAllStock()
    },
    onError: (err) => toast.error(errorMessage(err, '导入卡密失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteInventoryItem(id),
    onSuccess: () => {
      toast.success('已删除该条未使用卡密')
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
          ? `去重完成：共清理 ${removedTotal} 条重复卡密`
          : '库存中未发现重复卡密'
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
          ? `清理完成：已清除 ${deletedTotal} 条过期卡密`
          : '当前没有需要清理的过期卡密'
      )
    },
    onError: (err) => toast.error(errorMessage(err, '清理过期卡密失败')),
  })

  const handleExport = async (format: 'txt' | 'csv') => {
    let pid: number | null = null
    if (selectedProductId !== 'all') {
      pid = Number(selectedProductId)
    } else if (products.length === 1) {
      pid = products[0].id
    } else {
      toast.info('请先在上方下拉框选择要导出的具体发货商品规则')
      return
    }
    setExportingFormat(format)
    try {
      const { filename } = await apiClient.exportProductStock(pid, {
        status: statusFilter,
        format,
      })
      toast.success(`已导出卡密文件：${filename}`)
    } catch (err) {
      toast.error(errorMessage(err, '导出卡密失败'))
    } finally {
      setExportingFormat(null)
    }
  }

  const rawItems = inventoryQuery.data?.items ?? []
  const rawCounts = inventoryQuery.data?.counts ?? {}

  const items = React.useMemo(() => {
    if (statusFilter === 'all') return rawItems
    return rawItems.filter((r) => resolveItemStatus(r, nowMs) === statusFilter)
  }, [rawItems, statusFilter, nowMs])

  const statusCounts = React.useMemo(() => {
    let localAvail = 0
    let localConsumed = 0
    let localExpired = 0
    for (const r of rawItems) {
      const st = resolveItemStatus(r, nowMs)
      if (st === 'consumed') localConsumed++
      else if (st === 'expired') localExpired++
      else localAvail++
    }
    const available = rawCounts.available ?? localAvail
    const consumed = rawCounts.consumed ?? rawCounts.used ?? localConsumed
    const expired = rawCounts.expired ?? localExpired
    const all = rawCounts.all ?? rawCounts.total ?? available + consumed + expired
    return { all, available, consumed, expired }
  }, [rawItems, rawCounts, nowMs])

  const selectedProductLabel =
    selectedProductId !== 'all'
      ? productMap.get(Number(selectedProductId)) || `规则 #${selectedProductId}`
      : '全部发货规则'

  return (
    <div className="space-y-4">
      {/* Header & Primary Actions */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">本地卡密库存与批次管理</h2>
          <p className="text-xs text-muted-foreground">
            支持按行/文件批量入库、批次标签与有效期管控、SHA-256 自动去重、一键导出及过期清理。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void inventoryQuery.refetch()}
            disabled={inventoryQuery.isFetching}
          >
            <RefreshCw
              className={`size-3.5 ${inventoryQuery.isFetching ? 'animate-spin' : ''}`}
            />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            onClick={openImport}
            disabled={products.length === 0}
          >
            <Plus className="size-4" />
            批量导入卡密
          </Button>
        </div>
      </div>

      {/* Filter Pills + Batch Ops Toolbar */}
      <div className="flex flex-col gap-3 rounded-xl border bg-card p-3.5 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-2.5">
          <div className="w-60">
            <Select value={selectedProductId} onValueChange={setSelectedProductId}>
              <SelectTrigger className="h-9 text-xs">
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

          {/* Status Filter Pills */}
          <div className="inline-flex flex-wrap items-center gap-1 rounded-lg bg-muted/60 p-1 text-xs">
            {(
              [
                { key: 'all', label: '全部', count: statusCounts.all },
                { key: 'available', label: '可用', count: statusCounts.available },
                { key: 'consumed', label: '已发出', count: statusCounts.consumed },
                { key: 'expired', label: '已过期', count: statusCounts.expired },
              ] as const
            ).map((tab) => {
              const active = statusFilter === tab.key
              return (
                <button
                  key={tab.key}
                  type="button"
                  onClick={() => setStatusFilter(tab.key)}
                  className={cn(
                    'inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-medium transition-colors cursor-pointer',
                    active
                      ? 'bg-background text-foreground shadow-xs'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  <span>{tab.label}</span>
                  <span
                    className={cn(
                      'rounded-full px-1.5 py-0.2 font-mono text-[10px] tabular-nums',
                      tab.key === 'expired' && tab.count > 0
                        ? 'bg-destructive/15 text-destructive'
                        : active
                          ? 'bg-muted text-foreground'
                          : 'bg-background/60 text-muted-foreground'
                    )}
                  >
                    {tab.count}
                  </span>
                </button>
              )
            })}
          </div>
        </div>

        {/* Batch Action Toolbar: Export TXT/CSV, Dedup, Purge Expired */}
        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 text-xs"
            disabled={products.length === 0 || exportingFormat !== null}
            onClick={() => void handleExport('txt')}
          >
            {exportingFormat === 'txt' ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Download className="size-3.5" />
            )}
            导出 TXT
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 text-xs"
            disabled={products.length === 0 || exportingFormat !== null}
            onClick={() => void handleExport('csv')}
          >
            {exportingFormat === 'csv' ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Download className="size-3.5" />
            )}
            导出 CSV
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 text-xs"
            disabled={products.length === 0 || dedupMutation.isPending}
            onClick={() => setDedupConfirmOpen(true)}
          >
            <CopyCheck className="size-3.5" />
            一键去重
          </Button>
          <Button
            type="button"
            variant={statusCounts.expired > 0 ? 'destructive' : 'outline'}
            size="sm"
            className="h-8 text-xs"
            disabled={products.length === 0 || purgeExpiredMutation.isPending}
            onClick={() => setPurgeConfirmOpen(true)}
          >
            <Eraser className="size-3.5" />
            清理过期卡密
            {statusCounts.expired > 0 && ` (${statusCounts.expired})`}
          </Button>
        </div>
      </div>

      {inventoryQuery.isLoading ? (
        <Skeleton className="h-64 w-full rounded-xl" />
      ) : items.length === 0 ? (
        <EmptyState
          icon={Database}
          title={
            statusFilter === 'expired'
              ? '暂无已过期卡密'
              : statusFilter === 'consumed'
                ? '暂无已发出记录'
                : '暂无卡密记录'
          }
          description="点击「批量导入卡密」粘贴账号密码、兑换码或激活链接（每行一条），支持设置批次备注与到期时间。"
          action={
            <Button
              type="button"
              onClick={openImport}
              disabled={products.length === 0}
            >
              <Plus className="size-4" />
              批量导入卡密
            </Button>
          }
        />
      ) : (
        <Card>
          <CardContent className="p-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-16">ID</TableHead>
                  <TableHead>所属规则</TableHead>
                  <TableHead>卡密内容（脱敏预览）</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>有效期</TableHead>
                  <TableHead>关联订单</TableHead>
                  <TableHead>入库 / 发出时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((row) => {
                  const st = resolveItemStatus(row, nowMs)
                  return (
                    <TableRow key={row.id}>
                      <TableCell className="font-mono text-xs text-muted-foreground">
                        #{row.id}
                      </TableCell>
                      <TableCell className="max-w-[190px] truncate text-sm">
                        {productMap.get(row.product_id) || `规则 #${row.product_id}`}
                      </TableCell>
                      <TableCell className="max-w-[260px]">
                        <div className="truncate font-mono text-xs">
                          {row.content_masked || row.content || '••••••'}
                        </div>
                        {row.batch_tag && (
                          <div className="mt-0.5 inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground">
                            <Tag className="size-2.5" />
                            {row.batch_tag}
                          </div>
                        )}
                      </TableCell>
                      <TableCell>
                        {st === 'consumed' ? (
                          <Badge variant="secondary" className="text-[11px]">
                            已发出
                          </Badge>
                        ) : st === 'expired' ? (
                          <Badge variant="destructive" className="gap-1 text-[11px]">
                            <ClockAlert className="size-3" />
                            已过期
                          </Badge>
                        ) : (
                          <Badge
                            variant="outline"
                            className="border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 text-[11px]"
                          >
                            可用
                          </Badge>
                        )}
                      </TableCell>
                      <TableCell className="text-xs whitespace-nowrap">
                        {row.expires_at ? (
                          <span
                            className={cn(
                              'font-mono',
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
                      <TableCell className="font-mono text-xs text-muted-foreground">
                        {row.order_no ||
                          (row.order_id
                            ? `#${row.order_id}`
                            : row.consumed_order_id
                              ? `#${row.consumed_order_id}`
                              : '—')}
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                        {st === 'consumed'
                          ? `发出于 ${formatDateTime(row.consumed_at)}`
                          : `入库于 ${formatDateTime(row.created_at)}`}
                      </TableCell>
                      <TableCell className="text-right">
                        {st !== 'consumed' ? (
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            className="text-destructive hover:text-destructive"
                            onClick={() => setDeleteTarget(row)}
                            title="删除未使用卡密"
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
          </CardContent>
        </Card>
      )}

      {/* Batch Import Dialog */}
      <Dialog open={importOpen} onOpenChange={setImportOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>批量导入卡密库存</DialogTitle>
            <DialogDescription>
              每行一条卡密/账号密码；后端自动进行 SHA-256 去重校验，可选配置批次备注与卡密到期时间。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="import-product">目标发货规则 *</Label>
              <Select value={importProductId} onValueChange={setImportProductId}>
                <SelectTrigger id="import-product">
                  <SelectValue placeholder="选择要入库的商品规则" />
                </SelectTrigger>
                <SelectContent>
                  {products.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name} ({p.sku_code})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="import-batch-tag" className="flex items-center gap-1">
                  <Tag className="size-3.5 text-muted-foreground" />
                  批次备注（选填）
                </Label>
                <Input
                  id="import-batch-tag"
                  value={importBatchTag}
                  onChange={(e) => setImportBatchTag(e.target.value)}
                  placeholder="如：12月首批独享月卡"
                  className="h-9 text-xs"
                />
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <Label htmlFor="import-expires-at" className="flex items-center gap-1">
                    <CalendarClock className="size-3.5 text-muted-foreground" />
                    过期时间（选填）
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
                  className="h-9 text-xs font-mono"
                />
              </div>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <Label htmlFor="import-lines">卡密内容（每行一条）</Label>
                <div className="flex items-center gap-2">
                  <input
                    ref={fileInputRef}
                    type="file"
                    accept=".txt,.csv"
                    className="hidden"
                    onChange={(e) => void handleFileUpload(e)}
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => fileInputRef.current?.click()}
                  >
                    <FileUp className="size-3.5" />
                    从文件导入
                  </Button>
                </div>
              </div>
              <Textarea
                id="import-lines"
                rows={7}
                className="font-mono text-xs"
                placeholder={`user1@example.com----Pass1234\nuser2@example.com----Pass5678\nXY-CODE-ABCD-1234`}
                value={importText}
                onChange={(e) => setImportText(e.target.value)}
              />
              <div className="text-xs text-muted-foreground">
                已识别{' '}
                <strong className="text-foreground tabular-nums">
                  {parsedLines.length}
                </strong>{' '}
                行待导入内容（过期卡密不会参与自动发货）
              </div>
            </div>

            {importSummary && (
              <Alert className="border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                <CheckCircle2 className="size-4 text-emerald-600" />
                <AlertTitle>入库完成摘要</AlertTitle>
                <AlertDescription className="text-xs">
                  新增 <strong>{importSummary.added}</strong> 条，自动跳过重复{' '}
                  <strong>{importSummary.skipped_duplicates}</strong> 条 · 当前可用库存{' '}
                  <strong>{importSummary.available}</strong> 条
                </AlertDescription>
              </Alert>
            )}
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => setImportOpen(false)}
            >
              关闭
            </Button>
            <Button
              type="button"
              disabled={
                !importProductId ||
                parsedLines.length === 0 ||
                importMutation.isPending
              }
              onClick={() => importMutation.mutate()}
            >
              {importMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              导入 {parsedLines.length > 0 ? `(${parsedLines.length} 条)` : ''}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Single Item Confirm */}
      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title="删除该条未使用卡密？"
        description={`确定删除卡密 #${deleteTarget?.id}（${deleteTarget?.content_masked || '••••'}）吗？已发出的历史订单证据不会受影响。`}
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deleteTarget) deleteMutation.mutate(deleteTarget.id)
        }}
      />

      {/* One-Click Dedup Confirm */}
      <ConfirmDialog
        open={dedupConfirmOpen}
        onOpenChange={setDedupConfirmOpen}
        title="确认执行一键去重？"
        description={`将扫描「${selectedProductLabel}」下所有未消耗卡密，保留最早入库的一条并清除其余相同 SHA-256 指纹的重复卡密（已发出记录不受影响）。`}
        confirmLabel="开始去重"
        loading={dedupMutation.isPending}
        onConfirm={() => dedupMutation.mutate()}
      />

      {/* Purge Expired Confirm */}
      <ConfirmDialog
        open={purgeConfirmOpen}
        onOpenChange={setPurgeConfirmOpen}
        title="确认清理已过期卡密？"
        description={`将永久清除「${selectedProductLabel}」下所有已过有效期且未发出的卡密（共 ${statusCounts.expired} 条），已发出订单审计记录将被完整保留。`}
        confirmLabel="确认清理过期卡密"
        variant="destructive"
        loading={purgeExpiredMutation.isPending}
        onConfirm={() => purgeExpiredMutation.mutate()}
      />
    </div>
  )
}
