import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  ChevronDown,
  ChevronRight,
  GitBranch,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type {
  DeliveryProduct,
  SpecMapping,
  SpecMappingInput,
} from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { Badge } from '@/components/ui/badge'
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

const QUICK_SPEC_CHIPS = ['周卡', '月卡', '季卡', '半年卡', '年卡', '独享', '共享', '成品号']

export interface SpecMappingsSectionProps {
  products: DeliveryProduct[]
}

export function SpecMappingsSection({ products }: SpecMappingsSectionProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [expanded, setExpanded] = React.useState<boolean>(false)
  const autoExpandedRef = React.useRef(false)

  const mappingsQuery = useQuery({
    queryKey: ['spec-mappings'],
    queryFn: () => apiClient.listSpecMappings(),
  })

  React.useEffect(() => {
    if (!autoExpandedRef.current && (mappingsQuery.data?.length ?? 0) > 0) {
      autoExpandedRef.current = true
      setExpanded(true)
    }
  }, [mappingsQuery.data])

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
    enabled: expanded,
  })
  const itemsQuery = useQuery({
    queryKey: ['items-for-spec-map'],
    queryFn: () => apiClient.listItems({ status: 'online' }),
    enabled: expanded,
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
    setExpanded(true)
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
        throw new Error('请填写规格关键词并选择目标发货规则')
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
      toast.success(editing ? '多规格发货映射已更新' : '已新增多规格发货映射')
    },
    onError: (err) => toast.error(errorMessage(err, '保存多规格映射失败')),
  })

  const toggleMutation = useMutation({
    mutationFn: ({ id, next }: { id: number; next: boolean }) =>
      apiClient.updateSpecMapping(id, { enabled: next }),
    onSuccess: () => {
      invalidate()
      toast.success('多规格映射状态已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '切换状态失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteSpecMapping(id),
    onSuccess: () => {
      setDeleteTarget(null)
      invalidate()
      toast.success('多规格映射已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除多规格映射失败')),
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
    <div className="rounded-lg border bg-card">
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
        className="flex min-h-11 w-full items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-muted/30 cursor-pointer rounded-lg"
      >
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <GitBranch className="size-3.5 text-muted-foreground shrink-0" />
          <span className="text-sm font-medium text-foreground">
            多规格分别发货映射
          </span>
          <span className="hidden sm:inline text-xs text-muted-foreground">
            同一商品含周卡/月卡/年卡等多规格时按关键词分流
          </span>
          <Badge variant="secondary" className="text-[11px]">
            {mappings.length > 0 ? `已设 ${mappings.length} 条` : '选配'}
          </Badge>
        </div>
        <div className="flex items-center gap-1 shrink-0 text-xs text-muted-foreground">
          <span>{expanded ? '收起' : '展开'}</span>
          {expanded ? (
            <ChevronDown className="size-3.5" />
          ) : (
            <ChevronRight className="size-3.5" />
          )}
        </div>
      </button>

      {expanded && (
        <div className="space-y-3.5 border-t px-4 py-3.5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-xs leading-relaxed text-muted-foreground max-w-2xl">
              单规格商品无需配置。当同一商品链接设置了多个规格（如「周卡 / 月卡 / 年卡」）时，可根据买家拍下的规格名称自动分流至对应发货规则。
            </p>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 px-2.5 text-xs"
                onClick={() => void mappingsQuery.refetch()}
                disabled={mappingsQuery.isFetching}
              >
                <RefreshCw
                  className={cn('size-3.5', mappingsQuery.isFetching && 'animate-spin')}
                />
                刷新
              </Button>
              <Button
                type="button"
                size="sm"
                className="h-8 px-3 text-xs"
                disabled={products.length === 0}
                onClick={openCreate}
              >
                <Plus className="size-3.5" />
                新增规格映射
              </Button>
            </div>
          </div>

          {mappingsQuery.isLoading ? (
            <Skeleton className="h-32 w-full rounded-lg" />
          ) : mappings.length === 0 ? (
            <EmptyState
              icon={GitBranch}
              title="暂未配置多规格映射"
              description="单规格商品直接绑定默认发货规则即可；多规格商品可在此添加规格关键词分流。"
              action={
                <Button
                  type="button"
                  size="sm"
                  disabled={products.length === 0}
                  onClick={openCreate}
                >
                  <Plus className="size-3.5" />
                  新增规格映射
                </Button>
              }
            />
          ) : (
            <>
              {/* Mobile Cards */}
              <div className="space-y-2 md:hidden">
                {mappings.map((row) => {
                  const targetProd = productMap.get(row.product_id)
                  const prodName =
                    row.product_name || targetProd?.name || `规则 #${row.product_id}`
                  return (
                    <div
                      key={row.id}
                      className="rounded-lg border bg-background p-3 space-y-2"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <div className="inline-flex items-center gap-1.5 flex-wrap">
                          <Badge variant="outline" className="font-mono text-xs">
                            {row.spec_keyword}
                          </Badge>
                          <ArrowRight className="size-3.5 text-muted-foreground" />
                          <span className="text-sm font-medium">{prodName}</span>
                        </div>
                        <Switch
                          checked={Boolean(row.enabled)}
                          disabled={
                            isLocked(`spec:toggle:${row.id}`) || isLocked(`spec:del:${row.id}`)
                          }
                          aria-label={`启用规格匹配 ${row.spec_keyword}`}
                          onCheckedChange={(next) =>
                            void runLocked(`spec:toggle:${row.id}`, () =>
                              toggleMutation.mutateAsync({ id: row.id, next })
                            )
                          }
                        />
                      </div>
                      <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                        <span className="truncate">
                          {row.platform_item_id
                            ? row.item_title || `商品 ID: ${row.platform_item_id}`
                            : '全部商品通用'}
                        </span>
                        <div className="flex items-center gap-1.5 shrink-0">
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 px-2.5 text-xs"
                            disabled={isLocked(`spec:del:${row.id}`)}
                            onClick={() => openEdit(row)}
                          >
                            <Pencil className="size-3" />
                            编辑
                          </Button>
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="h-8 px-2.5 text-xs text-destructive hover:text-destructive"
                            disabled={
                              isLocked(`spec:del:${row.id}`) ||
                              isLocked(`spec:toggle:${row.id}`)
                            }
                            onClick={() => setDeleteTarget(row)}
                          >
                            <Trash2 className="size-3" />
                          </Button>
                        </div>
                      </div>
                    </div>
                  )
                })}
              </div>

              {/* Desktop Table */}
              <div className="hidden md:block overflow-hidden rounded-lg border bg-background">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>适用商品范围</TableHead>
                      <TableHead>规格关键词</TableHead>
                      <TableHead>目标发货规则</TableHead>
                      <TableHead className="text-center">优先级</TableHead>
                      <TableHead className="text-center">状态</TableHead>
                      <TableHead className="text-right">操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {mappings.map((row) => {
                      const targetProd = productMap.get(row.product_id)
                      const prodName =
                        row.product_name || targetProd?.name || `规则 #${row.product_id}`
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
                                  <span>ID:</span>
                                  <CopyableText
                                    value={row.platform_item_id}
                                    label="商品ID"
                                    truncateMaxWidth="max-w-[150px]"
                                    className="text-[11px]"
                                  />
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
                                  全部商品通用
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
                              <code
                                className="max-w-[160px] truncate rounded border bg-muted/50 px-2 py-0.5 font-mono text-xs font-medium text-foreground"
                                title={row.spec_keyword}
                              >
                                {row.spec_keyword}
                              </code>
                              <ArrowRight className="size-3.5 text-muted-foreground" />
                            </div>
                          </TableCell>
                          <TableCell className="max-w-[240px]">
                            <div className="truncate font-medium text-sm" title={prodName}>
                              {prodName}
                            </div>
                            {skuCode && (
                              <CopyableText
                                value={skuCode}
                                label="规则编号"
                                truncateMaxWidth="max-w-[190px]"
                                className="text-[11px] text-muted-foreground"
                              />
                            )}
                          </TableCell>
                          <TableCell className="text-center">
                            <Badge variant="outline" className="font-mono text-[11px] tabular-nums">
                              {row.priority}
                            </Badge>
                          </TableCell>
                          <TableCell className="text-center">
                            <Switch
                              checked={Boolean(row.enabled)}
                              disabled={
                                isLocked(`spec:toggle:${row.id}`) ||
                                isLocked(`spec:del:${row.id}`)
                              }
                              aria-label={`启用规格匹配 ${row.spec_keyword}`}
                              onCheckedChange={(next) =>
                                void runLocked(`spec:toggle:${row.id}`, () =>
                                  toggleMutation.mutateAsync({ id: row.id, next })
                                )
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
                                aria-label={`编辑规格匹配 ${row.spec_keyword}`}
                                disabled={isLocked(`spec:del:${row.id}`)}
                                onClick={() => openEdit(row)}
                              >
                                <Pencil className="size-3.5" />
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                title="删除规格映射"
                                aria-label={`删除规格匹配 ${row.spec_keyword}`}
                                className="text-destructive hover:text-destructive"
                                disabled={
                                  isLocked(`spec:del:${row.id}`) ||
                                  isLocked(`spec:toggle:${row.id}`)
                                }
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
              </div>
            </>
          )}
        </div>
      )}

      {/* Create / Edit Spec Mapping Dialog */}
      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">
              {editing ? '编辑多规格映射' : '新增多规格映射'}
            </DialogTitle>
            <DialogDescription className="text-xs">
              当买家拍下的规格名称包含指定关键词时，自动分流至目标发货规则。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="spec-keyword" className="text-xs font-medium">
                规格包含关键词 *
              </Label>
              <div className="flex flex-wrap gap-1.5 pb-0.5">
                {QUICK_SPEC_CHIPS.map((chip) => (
                  <button
                    key={chip}
                    type="button"
                    onClick={() => setSpecKeyword(chip)}
                    className="h-7 rounded-md border bg-muted/35 px-2.5 text-xs text-muted-foreground transition-colors hover:border-primary/40 hover:text-primary cursor-pointer"
                  >
                    {chip}
                  </button>
                ))}
              </div>
              <Input
                id="spec-keyword"
                spellCheck={false}
                autoComplete="off"
                className="h-9"
                value={specKeyword}
                onChange={(e) => setSpecKeyword(e.target.value)}
                placeholder="例如：月卡 / 季卡 / 年卡 / 独享"
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="spec-target-product" className="text-xs font-medium">
                目标发货规则 *
              </Label>
              <Select value={productId} onValueChange={setProductId}>
                <SelectTrigger id="spec-target-product" className="h-9 text-xs">
                  <SelectValue placeholder="选择要自动发送的发货规则" />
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
              <Label htmlFor="spec-item-id" className="text-xs font-medium">
                限定在售商品（选填，留空对全部商品生效）
              </Label>
              {onlineItems.length > 0 && (
                <Select
                  value={
                    onlineItems.some((i) => i.item_id === platformItemId)
                      ? platformItemId
                      : '__all__'
                  }
                  onValueChange={handleQuickItemPick}
                >
                  <SelectTrigger aria-label="从在售商品快速选择" className="h-9 text-xs">
                    <SelectValue placeholder="从在售商品选择（或留空全部通用）…" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">全部在售商品通用</SelectItem>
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
                spellCheck={false}
                autoComplete="off"
                value={platformItemId}
                onChange={(e) => setPlatformItemId(e.target.value)}
                placeholder="留空全部通用，或填写指定商品 ID"
                className="h-9 font-mono text-xs"
              />
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="spec-account-scope" className="text-xs">
                  适用闲鱼账号
                </Label>
                <Select value={accountScope} onValueChange={setAccountScope}>
                  <SelectTrigger id="spec-account-scope" className="h-9 text-xs">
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

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="spec-priority" className="text-xs">
                  匹配优先级（数值越大越优先）
                </Label>
                <Input
                  id="spec-priority"
                  type="number"
                  step="1"
                  className="h-9 text-xs"
                  value={priority}
                  onChange={(e) => setPriority(e.target.value)}
                />
              </div>
            </div>

            <label className="flex items-center justify-between rounded-lg border px-3 py-2.5 cursor-pointer">
              <span className="text-xs font-medium">立即启用此多规格映射</span>
              <Switch
                checked={enabled}
                onCheckedChange={setEnabled}
                aria-label="立即启用此多规格映射"
              />
            </label>
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={saveMutation.isPending || isLocked('spec:save')}
              onClick={() => setDialogOpen(false)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey="spec:save"
              externalLoading={saveMutation.isPending}
              loadingText="正在保存…"
              size="sm"
              className="min-h-9"
              disabled={!specKeyword.trim() || !productId}
              onAction={() => runLocked('spec:save', () => saveMutation.mutateAsync())}
            >
              {editing ? '保存修改' : '保存映射'}
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title="确认删除多规格映射？"
        description={
          deleteTarget
            ? `删除后买家拍下「${deleteTarget.spec_keyword}」规格将回退使用商品绑定的默认发货规则。`
            : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`spec:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const id = deleteTarget.id
            void runLocked(`spec:del:${id}`, () => deleteMutation.mutateAsync(id))
          }
        }}
      />
    </div>
  )
}
