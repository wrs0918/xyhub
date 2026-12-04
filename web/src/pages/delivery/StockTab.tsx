import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Database,
  FileUp,
  Loader2,
  Plus,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatDateTime } from '@/lib/utils'
import type { InventoryImportResponse, InventoryItemRecord } from '@/types/index'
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
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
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
  const [statusFilter, setStatusFilter] = React.useState<'all' | 'available' | 'consumed'>('all')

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
        consumed:
          statusFilter === 'all' ? undefined : statusFilter === 'consumed' ? true : false,
      }),
  })

  // Batch import dialog
  const [importOpen, setImportOpen] = React.useState(false)
  const [importProductId, setImportProductId] = React.useState<string>('')
  const [importText, setImportText] = React.useState('')
  const [importSummary, setImportSummary] = React.useState<InventoryImportResponse | null>(null)
  const [deleteTarget, setDeleteTarget] = React.useState<InventoryItemRecord | null>(null)

  const productMap = React.useMemo(() => {
    const map = new Map<number, string>()
    for (const p of products) map.set(p.id, `${p.name} (${p.sku_code})`)
    return map
  }, [products])

  const openImport = () => {
    const defaultId =
      selectedProductId !== 'all'
        ? selectedProductId
        : products.find((p) => p.delivery_mode === 'stock')?.id
          ? String(products.find((p) => p.delivery_mode === 'stock')!.id)
          : products[0]
            ? String(products[0].id)
            : ''
    setImportProductId(defaultId)
    setImportText('')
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
      setImportText((prev) => (prev.trim() ? `${prev.trim()}\n${text.trim()}` : text.trim()))
      toast.success(`已读取文件「${file.name}」`)
    } catch {
      toast.error('读取文件失败')
    } finally {
      e.target.value = ''
    }
  }

  const importMutation = useMutation({
    mutationFn: () => apiClient.importInventory(Number(importProductId), parsedLines),
    onSuccess: (res) => {
      setImportSummary(res)
      setImportText('')
      toast.success(
        `导入完成：新增 ${res.added} 条，SHA-256 去重跳过 ${res.skipped_duplicates} 条`
      )
      void qc.invalidateQueries({ queryKey: ['inventory'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '导入卡密失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteInventoryItem(id),
    onSuccess: () => {
      toast.success('已删除该条未使用卡密')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['inventory'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => toast.error(errorMessage(err, '删除卡密失败')),
  })

  const items = inventoryQuery.data?.items ?? []

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">本地卡密库存</h2>
          <p className="text-xs text-muted-foreground">
            支持按行批量粘贴或文本文件导入，自动基于 SHA-256 指纹去重；发货按先进先出 (FIFO) 消耗。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void inventoryQuery.refetch()}
            disabled={inventoryQuery.isFetching}
          >
            <RefreshCw className={`size-3.5 ${inventoryQuery.isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button type="button" size="sm" onClick={openImport} disabled={products.length === 0}>
            <Plus className="size-4" />
            批量导入卡密
          </Button>
        </div>
      </div>

      {/* Filters */}
      <div className="flex flex-wrap items-center gap-3">
        <div className="w-64">
          <Select value={selectedProductId} onValueChange={setSelectedProductId}>
            <SelectTrigger>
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

        <div className="w-40">
          <Select
            value={statusFilter}
            onValueChange={(v) => setStatusFilter(v as 'all' | 'available' | 'consumed')}
          >
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部状态</SelectItem>
              <SelectItem value="available">仅看可用</SelectItem>
              <SelectItem value="consumed">仅看已消耗</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="ml-auto text-xs text-muted-foreground">
          当前显示 <strong className="text-foreground tabular-nums">{items.length}</strong> 条记录
        </div>
      </div>

      {inventoryQuery.isLoading ? (
        <Skeleton className="h-64 w-full rounded-xl" />
      ) : items.length === 0 ? (
        <EmptyState
          icon={Database}
          title="暂无卡密记录"
          description="点击「批量导入卡密」粘贴账号密码、兑换码或激活链接（每行一条），系统会自动去重入库。"
          action={
            <Button type="button" onClick={openImport} disabled={products.length === 0}>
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
                  <TableHead>关联订单</TableHead>
                  <TableHead>入库 / 消耗时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell className="font-mono text-xs text-muted-foreground">
                      #{row.id}
                    </TableCell>
                    <TableCell className="max-w-[200px] truncate text-sm">
                      {productMap.get(row.product_id) || `规则 #${row.product_id}`}
                    </TableCell>
                    <TableCell className="max-w-[280px] truncate font-mono text-xs">
                      {row.content_masked || row.content || '••••••'}
                    </TableCell>
                    <TableCell>
                      {row.consumed ? (
                        <Badge variant="secondary" className="text-[11px]">
                          已消耗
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
                    <TableCell className="font-mono text-xs text-muted-foreground">
                      {row.order_no || '—'}
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                      {row.consumed
                        ? `消耗于 ${formatDateTime(row.consumed_at)}`
                        : `入库于 ${formatDateTime(row.created_at)}`}
                    </TableCell>
                    <TableCell className="text-right">
                      {!row.consumed ? (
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
                ))}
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
              每行一条卡密/账号密码；后端会自动计算 SHA-256 指纹，重复卡密会被自动跳过。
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
                rows={8}
                className="font-mono text-xs"
                placeholder={`user1@example.com----Pass1234\nuser2@example.com----Pass5678\nXY-CODE-ABCD-1234`}
                value={importText}
                onChange={(e) => setImportText(e.target.value)}
              />
              <div className="text-xs text-muted-foreground">
                已识别 <strong className="text-foreground tabular-nums">{parsedLines.length}</strong>{' '}
                行待导入内容
              </div>
            </div>

            {importSummary && (
              <Alert className="border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                <CheckCircle2 className="size-4 text-emerald-600" />
                <AlertTitle>SHA-256 去重导入摘要</AlertTitle>
                <AlertDescription className="text-xs">
                  成功新增 <strong>{importSummary.added}</strong> 条 · 重复跳过{' '}
                  <strong>{importSummary.skipped_duplicates}</strong> 条 · 当前总可用库存{' '}
                  <strong>{importSummary.available}</strong> 条
                </AlertDescription>
              </Alert>
            )}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setImportOpen(false)}>
              关闭
            </Button>
            <Button
              type="button"
              disabled={!importProductId || parsedLines.length === 0 || importMutation.isPending}
              onClick={() => importMutation.mutate()}
            >
              {importMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              导入 {parsedLines.length > 0 ? `(${parsedLines.length} 条)` : ''}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title="删除该条未使用卡密？"
        description={`确定删除卡密 #${deleteTarget?.id}（${deleteTarget?.content_masked || '••••'}）吗？`}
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
