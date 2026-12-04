import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  GitBranch,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import type {
  DeliveryProduct,
  SpecMapping,
  SpecMappingInput,
} from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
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
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

const QUICK_SPEC_CHIPS = ['月卡', '季卡', '半年卡', '年卡', '独享', '共享', '成品号', '代充']

export interface SpecMappingsSectionProps {
  products: DeliveryProduct[]
}

export function SpecMappingsSection({ products }: SpecMappingsSectionProps) {
  const qc = useQueryClient()

  const mappingsQuery = useQuery({
    queryKey: ['spec-mappings'],
    queryFn: () => apiClient.listSpecMappings(),
  })
  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const itemsQuery = useQuery({
    queryKey: ['items-for-spec-map'],
    queryFn: () => apiClient.listItems({ status: 'online' }),
  })

  const mappings = mappingsQuery.data ?? []
  const accounts = accountsQuery.data ?? []
  const onlineItems = itemsQuery.data ?? []

  const productMap = React.useMemo(() => {
    const m = new Map<number, DeliveryProduct>()
    for (const p of products) m.set(p.id, p)
    return m
  }, [products])

  const [dialogOpen, setDialogOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<SpecMapping | null>(null)
  const [deleteTarget, setDeleteTarget] = React.useState<SpecMapping | null>(null)

  // Form fields
  const [accountScope, setAccountScope] = React.useState<string>('0')
  const [platformItemId, setPlatformItemId] = React.useState<string>('')
  const [specKeyword, setSpecKeyword] = React.useState<string>('')
  const [productId, setProductId] = React.useState<string>('')
  const [priority, setPriority] = React.useState<string>('10')
  const [enabled, setEnabled] = React.useState<boolean>(true)

  const openCreate = () => {
    setEditing(null)
    setAccountScope('0')
    setPlatformItemId('')
    setSpecKeyword('')
    setProductId(products[0] ? String(products[0].id) : '')
    setPriority('10')
    setEnabled(true)
    setDialogOpen(true)
  }

  const openEdit = (row: SpecMapping) => {
    setEditing(row)
    setAccountScope(String(row.account_id || 0))
    setPlatformItemId(row.platform_item_id || '')
    setSpecKeyword(row.spec_keyword || '')
    setProductId(String(row.product_id))
    setPriority(String(row.priority ?? 0))
    setEnabled(Boolean(row.enabled))
    setDialogOpen(true)
  }

  const invalidate = () => {
    void qc.invalidateQueries({ queryKey: ['spec-mappings'] })
  }

  const saveMutation = useMutation({
    mutationFn: async () => {
      const kw = specKeyword.trim()
      const pid = Number(productId)
      if (!kw || !pid) {
        throw new Error('请填写规格关键词并选择目标发货商品')
      }
      const payload: SpecMappingInput = {
        account_id: Number(accountScope) || 0,
        platform_item_id: platformItemId.trim(),
        spec_keyword: kw,
        product_id: pid,
        priority: Math.round(Number(priority) || 0),
        enabled,
      }
      if (editing) {
        return apiClient.updateSpecMapping(editing.id, payload)
      }
      return apiClient.createSpecMapping(payload)
    },
    onSuccess: () => {
      setDialogOpen(false)
      setEditing(null)
      invalidate()
      toast.success(editing ? '多规格 SKU 映射已更新' : '已新增多规格 SKU 映射')
    },
    onError: (err) => toast.error(errorMessage(err, '保存规格映射失败')),
  })

  const toggleMutation = useMutation({
    mutationFn: ({ id, next }: { id: number; next: boolean }) =>
      apiClient.updateSpecMapping(id, { enabled: next }),
    onSuccess: () => {
      invalidate()
      toast.success('规格映射状态已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '切换状态失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteSpecMapping(id),
    onSuccess: () => {
      setDeleteTarget(null)
      invalidate()
      toast.success('规格映射规则已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除规格映射失败')),
  })

  const handleQuickItemPick = (val: string) => {
    if (val === '__all__') {
      setPlatformItemId('')
      return
    }
    const found = onlineItems.find((it) => it.item_id === val)
    if (found) {
      setPlatformItemId(found.item_id)
      if (found.account_id) {
        setAccountScope(String(found.account_id))
      }
    }
  }

  return (
    <div className="space-y-4 pt-2">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold flex items-center gap-2">
            <GitBranch className="size-4 text-primary" />
            多规格 SKU 映射规则
            <Badge variant="secondary" className="text-[11px]">
              {mappings.length} 条映射
            </Badge>
          </h2>
          <p className="text-xs text-muted-foreground">
            同一商品链接含多规格（如月卡/季卡/独享）或多件连拍（× N）时，根据订单规格关键词自动路由至目标发货商品。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void mappingsQuery.refetch()}
            disabled={mappingsQuery.isFetching}
          >
            <RefreshCw
              className={`size-3.5 ${mappingsQuery.isFetching ? 'animate-spin' : ''}`}
            />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={products.length === 0}
            onClick={openCreate}
          >
            <Plus className="size-4" />
            新建规格映射
          </Button>
        </div>
      </div>

      {mappingsQuery.isLoading ? (
        <Skeleton className="h-44 w-full rounded-xl" />
      ) : mappings.length === 0 ? (
        <EmptyState
          icon={GitBranch}
          title="还没有配置多规格 SKU 映射"
          description="当一个闲鱼宝贝设置多个规格选项（例如：月卡 ¥19 / 季卡 ¥49 / 年卡 ¥169）时，添加规格关键词即可自动分流发货。"
          action={
            <Button
              type="button"
              size="sm"
              disabled={products.length === 0}
              onClick={openCreate}
            >
              <Plus className="size-4" />
              新建第一条规格映射
            </Button>
          }
        />
      ) : (
        <Card>
          <CardContent className="p-0">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>适用商品范围</TableHead>
                  <TableHead>规格关键词</TableHead>
                  <TableHead>目标发货商品 / 货源</TableHead>
                  <TableHead className="text-center">优先级</TableHead>
                  <TableHead className="text-center">启用</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {mappings.map((row) => {
                  const targetProd = productMap.get(row.product_id)
                  const prodName =
                    row.product_name || targetProd?.name || `商品 #${row.product_id}`
                  const skuCode = row.sku_code || targetProd?.sku_code || ''

                  return (
                    <TableRow key={row.id}>
                      <TableCell>
                        {row.platform_item_id ? (
                          <div className="space-y-0.5">
                            {row.item_title && (
                              <div className="line-clamp-1 max-w-[220px] text-xs font-medium">
                                {row.item_title}
                              </div>
                            )}
                            <div className="flex items-center gap-1.5 text-[11px] text-muted-foreground">
                              <code className="rounded bg-muted px-1 py-0.5 font-mono">
                                ID: {row.platform_item_id}
                              </code>
                              {row.account_id > 0 && (
                                <span>
                                  · {row.account_nickname || `账号#${row.account_id}`}
                                </span>
                              )}
                            </div>
                          </div>
                        ) : (
                          <div className="flex items-center gap-1.5">
                            <Badge variant="secondary" className="text-[11px]">
                              全局通用（不限商品）
                            </Badge>
                            {row.account_id > 0 && (
                              <span className="text-xs text-muted-foreground">
                                {row.account_nickname || `账号#${row.account_id}`}
                              </span>
                            )}
                          </div>
                        )}
                      </TableCell>
                      <TableCell>
                        <div className="inline-flex items-center gap-1.5">
                          <code className="rounded-md border border-primary/25 bg-primary/10 px-2 py-0.5 font-mono text-xs font-medium text-primary">
                            {row.spec_keyword}
                          </code>
                          <ArrowRight className="size-3.5 text-muted-foreground" />
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="font-medium text-sm">{prodName}</div>
                        {skuCode && (
                          <code className="text-[11px] text-muted-foreground font-mono">
                            {skuCode}
                          </code>
                        )}
                      </TableCell>
                      <TableCell className="text-center">
                        <Badge variant="outline" className="font-mono text-[11px]">
                          {row.priority}
                        </Badge>
                      </TableCell>
                      <TableCell className="text-center">
                        <Switch
                          checked={Boolean(row.enabled)}
                          disabled={toggleMutation.isPending}
                          onCheckedChange={(next) =>
                            toggleMutation.mutate({ id: row.id, next })
                          }
                        />
                      </TableCell>
                      <TableCell className="text-right whitespace-nowrap">
                        <div className="flex items-center justify-end gap-1">
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            title="编辑规格映射"
                            onClick={() => openEdit(row)}
                          >
                            <Pencil className="size-3.5" />
                          </Button>
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            title="删除规格映射"
                            className="text-destructive hover:text-destructive"
                            onClick={() => setDeleteTarget(row)}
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

      {/* Create / Edit Spec Mapping Dialog */}
      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>
              {editing ? '编辑多规格 SKU 映射' : '新建多规格 SKU 映射'}
            </DialogTitle>
            <DialogDescription>
              当订单规格文本（sku_spec）或商品标题包含指定关键词时，自动切换到对应目标商品履约发货。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label>适用闲鱼账号</Label>
                <Select value={accountScope} onValueChange={setAccountScope}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="0">全部账号通用</SelectItem>
                    {accounts.map((a) => (
                      <SelectItem key={a.id} value={String(a.id)}>
                        {a.nickname || a.account_id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="spec-priority">匹配优先级（越大越优先）</Label>
                <Input
                  id="spec-priority"
                  type="number"
                  step="1"
                  value={priority}
                  onChange={(e) => setPriority(e.target.value)}
                />
              </div>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="spec-item-id">限定商品 ID（可选，留空匹配所有商品）</Label>
              </div>
              {onlineItems.length > 0 && (
                <Select
                  value={
                    onlineItems.some((i) => i.item_id === platformItemId)
                      ? platformItemId
                      : '__all__'
                  }
                  onValueChange={handleQuickItemPick}
                >
                  <SelectTrigger className="h-8 text-xs">
                    <SelectValue placeholder="从在售宝贝快速选择（或下方手动输入商品 ID）…" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">不限特定商品（全局规格匹配）</SelectItem>
                    {onlineItems.map((it) => (
                      <SelectItem key={`${it.account_id}-${it.item_id}`} value={it.item_id}>
                        {it.title.slice(0, 28)} ({it.item_id})
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              <Input
                id="spec-item-id"
                value={platformItemId}
                onChange={(e) => setPlatformItemId(e.target.value)}
                placeholder="例如：812345678901（留空则对所有商品规格生效）"
                className="font-mono text-xs"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="spec-keyword">规格关键词 *</Label>
              <div className="flex flex-wrap gap-1 pb-0.5">
                {QUICK_SPEC_CHIPS.map((chip) => (
                  <button
                    key={chip}
                    type="button"
                    onClick={() => setSpecKeyword(chip)}
                    className="rounded border bg-muted/40 px-2 py-0.5 text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground cursor-pointer"
                  >
                    {chip}
                  </button>
                ))}
              </div>
              <Input
                id="spec-keyword"
                value={specKeyword}
                onChange={(e) => setSpecKeyword(e.target.value)}
                placeholder="例如：月卡 / 季卡 / 独享 / 3个月（不区分大小写）"
              />
            </div>

            <div className="space-y-1.5">
              <Label>目标发货商品 / 货源 *</Label>
              <Select value={productId} onValueChange={setProductId}>
                <SelectTrigger>
                  <SelectValue placeholder="选择路由到的目标发货规则" />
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

            <div className="flex items-center justify-between rounded-lg border px-3 py-2">
              <span className="text-sm">启用此规格映射规则</span>
              <Switch checked={enabled} onCheckedChange={setEnabled} />
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button
              disabled={
                !specKeyword.trim() || !productId || saveMutation.isPending
              }
              onClick={() => saveMutation.mutate()}
            >
              {saveMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              {editing ? '保存修改' : '创建映射'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title="确认删除规格映射规则？"
        description={
          deleteTarget
            ? `删除后包含关键词「${deleteTarget.spec_keyword}」的订单将回退使用默认商品绑定。`
            : undefined
        }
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
