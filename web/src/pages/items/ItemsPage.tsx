import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowDownToLine,
  ArrowUpDown,
  ArrowUpFromLine,
  ChevronLeft,
  ChevronRight,
  Edit3,
  Eye,
  Heart,
  Image as ImageIcon,
  Link2,
  MoreHorizontal,
  Plus,
  RefreshCw,
  Search,
  ShoppingBag,
  Sparkles,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatPrice,
  formatRelativeTime,
  resolveMediaUrl,
} from '@/lib/utils'
import type { ItemEditResponse, XianyuItem } from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { EmptyState } from '@/components/common/EmptyState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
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
import { Skeleton } from '@/components/ui/skeleton'

type StatusFilter = 'all' | 'online' | 'auditing' | 'offline' | 'sold'

const STATUS_BADGE: Record<
  string,
  { label: string; variant: 'success' | 'warning' | 'secondary' | 'info' | 'outline' }
> = {
  online: { label: '在售', variant: 'success' },
  auditing: { label: '审核中', variant: 'warning' },
  offline: { label: '已下架', variant: 'secondary' },
  sold: { label: '已售出', variant: 'info' },
}

export function ItemsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()

  const [accountFilter, setAccountFilter] = useState<string>(
    searchParams.get('accountId') || 'all'
  )
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all')
  const [unboundOnly, setUnboundOnly] = useState<boolean>(
    searchParams.get('unbound') === '1'
  )
  const [searchText, setSearchText] = useState('')
  const [syncingAccount, setSyncingAccount] = useState(false)
  const [priceSort, setPriceSort] = useState<'asc' | 'desc' | null>(null)
  const [pageIndex, setPageIndex] = useState(0)

  // Lightbox state
  const [lightbox, setLightbox] = useState<{
    open: boolean
    images: string[]
    title: string
  }>({ open: false, images: [], title: '' })

  // Edit Sheet state
  const [editingItem, setEditingItem] = useState<XianyuItem | null>(null)
  const [editTitle, setEditTitle] = useState('')
  const [editDesc, setEditDesc] = useState('')
  const [editPrice, setEditPrice] = useState('')
  const [editQty, setEditQty] = useState('')
  const [dryRunPreview, setDryRunPreview] = useState<ItemEditResponse | null>(null)

  // Bind Product Dialog state
  const [bindingItem, setBindingItem] = useState<XianyuItem | null>(null)
  const [selectedProductId, setSelectedProductId] = useState<string>('none')

  // Delete Confirm state
  const [deletingItem, setDeletingItem] = useState<XianyuItem | null>(null)

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: () => apiClient.listProducts(),
  })
  const itemsQuery = useQuery({
    queryKey: ['items', accountFilter],
    queryFn: () =>
      apiClient.listItems(
        accountFilter !== 'all' ? { account_id: Number(accountFilter) } : {}
      ),
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const allItems = itemsQuery.data ?? []

  const accountNameMap = useMemo(() => {
    const map = new Map<number, string>()
    accounts.forEach((a) => map.set(a.id, a.nickname || a.account_id))
    return map
  }, [accounts])

  const productNameMap = useMemo(() => {
    const map = new Map<number, string>()
    products.forEach((p) => map.set(p.id, p.name))
    return map
  }, [products])

  const statusCounts = useMemo(() => {
    const counts = { all: allItems.length, online: 0, auditing: 0, offline: 0, sold: 0 }
    for (const item of allItems) {
      if (item.status === 'online') counts.online++
      else if (item.status === 'auditing') counts.auditing++
      else if (item.status === 'offline') counts.offline++
      else if (item.status === 'sold') counts.sold++
    }
    return counts
  }, [allItems])

  const filteredItems = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return allItems.filter((item) => {
      if (statusFilter !== 'all' && item.status !== statusFilter) return false
      if (unboundOnly && item.product_id !== null) return false
      if (kw) {
        const hay = `${item.title} ${item.item_id} ${item.product_name ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [allItems, statusFilter, unboundOnly, searchText])

  const invalidateItems = () => {
    void queryClient.invalidateQueries({ queryKey: ['items'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }

  const handleSyncItems = async () => {
    const targetIds =
      accountFilter !== 'all'
        ? [Number(accountFilter)]
        : accounts.filter((a) => a.enabled).map((a) => a.id)
    if (targetIds.length === 0) {
      toast.info('暂无可用的在线闲鱼账号')
      return
    }
    setSyncingAccount(true)
    try {
      let totalSynced = 0
      for (const id of targetIds) {
        const res = await apiClient.syncAccountItems(id, 'all')
        totalSynced += res.synced ?? 0
      }
      invalidateItems()
      toast.success(`已同步 ${targetIds.length} 个账号，共 ${totalSynced} 件商品`)
    } catch (err) {
      toast.error(errorMessage(err, '同步商品失败'))
    } finally {
      setSyncingAccount(false)
    }
  }

  const shelveMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.shelveItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      invalidateItems()
      toast.success(res.message || '商品已上架')
    },
    onError: (err) => toast.error(errorMessage(err, '上架失败')),
  })

  const unshelveMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.unshelveItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      invalidateItems()
      toast.success(res.message || '商品已下架')
    },
    onError: (err) => toast.error(errorMessage(err, '下架失败')),
  })

  const polishMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.polishItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      invalidateItems()
      toast.success(res.message || '擦亮成功')
    },
    onError: (err) => toast.error(errorMessage(err, '擦亮失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.deleteItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      setDeletingItem(null)
      invalidateItems()
      toast.success(res.message || '商品已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除商品失败')),
  })

  const bindMutation = useMutation({
    mutationFn: ({
      item,
      productId,
    }: {
      item: XianyuItem
      productId: number | null
    }) => apiClient.bindItemProduct(item.item_id, productId, item.account_id),
    onSuccess: () => {
      setBindingItem(null)
      invalidateItems()
      toast.success('发货规则绑定已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '绑定发货规则失败')),
  })

  const editMutation = useMutation({
    mutationFn: ({
      item,
      dryRun,
    }: {
      item: XianyuItem
      dryRun: boolean
    }) =>
      apiClient.editItem(item.item_id, {
        account_id: item.account_id,
        title: editTitle.trim(),
        description: editDesc,
        price_cny: Number(editPrice),
        quantity: Number(editQty),
        dry_run: dryRun,
      }),
    onSuccess: (res, vars) => {
      if (vars.dryRun) {
        setDryRunPreview(res)
        toast.info('已生成试运行修改预览')
      } else {
        setEditingItem(null)
        setDryRunPreview(null)
        invalidateItems()
        toast.success(res.message || '商品修改已提交')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '修改商品失败')),
  })

  const openEditSheet = (item: XianyuItem) => {
    setEditingItem(item)
    setEditTitle(item.title || '')
    setEditDesc(item.description || '')
    setEditPrice(String(item.price_cny ?? 0))
    setEditQty(String(item.quantity ?? 1))
    setDryRunPreview(null)
  }

  const openBindDialog = (item: XianyuItem) => {
    setBindingItem(item)
    setSelectedProductId(item.product_id ? String(item.product_id) : 'none')
  }

  const ITEM_PAGE_SIZE = 20

  useEffect(() => {
    setPageIndex(0)
  }, [accountFilter, statusFilter, unboundOnly, searchText, priceSort])

  const sortedItems = useMemo(() => {
    if (!priceSort) return filteredItems
    const dir = priceSort === 'asc' ? 1 : -1
    return [...filteredItems].sort((a, b) => (a.price_cny - b.price_cny) * dir)
  }, [filteredItems, priceSort])

  const totalPages = Math.max(1, Math.ceil(sortedItems.length / ITEM_PAGE_SIZE))
  const safePageIndex = Math.min(pageIndex, totalPages - 1)
  const pagedItems = useMemo(
    () =>
      sortedItems.slice(
        safePageIndex * ITEM_PAGE_SIZE,
        (safePageIndex + 1) * ITEM_PAGE_SIZE
      ),
    [sortedItems, safePageIndex]
  )

  return (
    <div className="space-y-5">
      <PageHeader
        title="在售商品管理"
        description="统一管理各闲鱼账号在线/下架商品，支持试运行改价、擦亮与发货规则绑定"
        badge={<Badge variant="secondary">共 {allItems.length} 件</Badge>}
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={syncingAccount}
              onClick={() => void handleSyncItems()}
            >
              <RefreshCw className={cn('size-4', syncingAccount && 'animate-spin')} />
              {syncingAccount ? '同步中…' : '同步闲鱼商品'}
            </Button>
            <Button size="sm" onClick={() => navigate('/publish')}>
              <Plus className="size-4" />
              发布新商品
            </Button>
          </>
        }
      />

      {/* Filter Toolbar */}
      <div className="flex flex-col gap-3 rounded-xl border bg-card p-3.5 lg:flex-row lg:items-center lg:justify-between">
        <Tabs
          value={statusFilter}
          onValueChange={(v) => setStatusFilter(v as StatusFilter)}
        >
          <TabsList>
            <TabsTrigger value="all">全部 ({statusCounts.all})</TabsTrigger>
            <TabsTrigger value="online">在售 ({statusCounts.online})</TabsTrigger>
            <TabsTrigger value="auditing">审核中 ({statusCounts.auditing})</TabsTrigger>
            <TabsTrigger value="offline">下架 ({statusCounts.offline})</TabsTrigger>
            <TabsTrigger value="sold">已售 ({statusCounts.sold})</TabsTrigger>
          </TabsList>
        </Tabs>

        <div className="flex flex-wrap items-center gap-2.5">
          <Select value={accountFilter} onValueChange={setAccountFilter}>
            <SelectTrigger className="w-[170px] h-9">
              <SelectValue placeholder="全部账号" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部闲鱼账号</SelectItem>
              {accounts.map((acc) => (
                <SelectItem key={acc.id} value={String(acc.id)}>
                  {acc.nickname || acc.account_id}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <div className="relative w-full sm:w-[220px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder="搜索标题 / 商品 ID…"
              className="pl-8 h-9"
            />
          </div>

          <label className="flex items-center gap-2 rounded-lg border px-2.5 py-1.5 text-xs font-medium cursor-pointer select-none">
            <Switch checked={unboundOnly} onCheckedChange={setUnboundOnly} />
            <span>仅看未绑定</span>
          </label>
        </div>
      </div>

      {/* Data Table */}
      {itemsQuery.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-16 w-full rounded-lg" />
          ))}
        </div>
      ) : filteredItems.length === 0 ? (
        <EmptyState
          icon={ShoppingBag}
          title="没有匹配的商品"
          description="尝试调整筛选条件，或点击右上角「同步闲鱼商品」从线上拉取列表。"
          action={
            <Button variant="outline" size="sm" onClick={() => void handleSyncItems()}>
              <RefreshCw className="size-4" />
              立即同步商品
            </Button>
          }
        />
      ) : (
        <div className="space-y-3">
          <div className="rounded-xl border bg-card">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>封面</TableHead>
                  <TableHead>商品信息</TableHead>
                  <TableHead>
                    <Button
                      variant="ghost"
                      size="sm"
                      className="-ml-2 h-8 px-2"
                      onClick={() =>
                        setPriceSort((prev) =>
                          prev === null ? 'asc' : prev === 'asc' ? 'desc' : null
                        )
                      }
                    >
                      价格
                      <ArrowUpDown className="size-3.5" />
                    </Button>
                  </TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>绑定发货规则</TableHead>
                  <TableHead>曝光 / 想要</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {pagedItems.map((item) => {
                  const imgs = item.image_urls ?? []
                  const cover = imgs[0] ? resolveMediaUrl(imgs[0]) : ''
                  const accName =
                    item.account_nickname ||
                    accountNameMap.get(item.account_id) ||
                    `#${item.account_id}`
                  const st = STATUS_BADGE[item.status] ?? {
                    label: item.status || '未知',
                    variant: 'outline' as const,
                  }
                  const boundName =
                    item.product_name ||
                    (item.product_id ? productNameMap.get(item.product_id) : null)
                  const isOnline = item.status === 'online'
                  const isAuditing = item.status === 'auditing'
                  return (
                    <TableRow key={item.id}>
                      <TableCell>
                        <button
                          type="button"
                          disabled={imgs.length === 0}
                          onClick={() =>
                            imgs.length > 0 &&
                            setLightbox({ open: true, images: imgs, title: item.title })
                          }
                          className={cn(
                            'relative flex size-12 shrink-0 items-center justify-center overflow-hidden rounded-lg border bg-muted',
                            imgs.length > 0 &&
                              'cursor-pointer hover:ring-2 hover:ring-primary/50'
                          )}
                          title={imgs.length > 0 ? '点击查看大图' : '无封面图'}
                        >
                          {cover ? (
                            <img
                              src={cover}
                              alt={item.title}
                              className="size-full object-cover"
                              loading="lazy"
                            />
                          ) : (
                            <ImageIcon className="size-4 text-muted-foreground" />
                          )}
                          {imgs.length > 1 && (
                            <span className="absolute right-0.5 bottom-0.5 rounded bg-black/65 px-1 text-[10px] font-medium text-white">
                              {imgs.length}
                            </span>
                          )}
                        </button>
                      </TableCell>
                      <TableCell>
                        <div className="min-w-[220px] max-w-[360px] space-y-1">
                          <div className="line-clamp-2 text-sm font-medium leading-snug">
                            {item.title}
                          </div>
                          <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                            <span className="font-mono">{item.item_id}</span>
                            <span>·</span>
                            <span>{accName}</span>
                            {item.polished_at && (
                              <>
                                <span>·</span>
                                <span>擦亮 {formatRelativeTime(item.polished_at)}</span>
                              </>
                            )}
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="space-y-0.5 tabular-nums">
                          <div className="font-semibold text-foreground">
                            {formatPrice(item.price_cny)}
                          </div>
                          <div className="text-xs text-muted-foreground">
                            库存 {item.quantity ?? 0}
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant={st.variant}>{st.label}</Badge>
                      </TableCell>
                      <TableCell>
                        {boundName ? (
                          <Button
                            variant="ghost"
                            size="sm"
                            className="h-auto px-2 py-1 text-xs"
                            onClick={() => openBindDialog(item)}
                          >
                            <Link2 className="size-3.5 text-emerald-500" />
                            <span className="max-w-[140px] truncate">{boundName}</span>
                          </Button>
                        ) : (
                          <Button
                            variant="outline"
                            size="sm"
                            className="h-7 px-2 text-xs text-amber-600 border-amber-500/40 hover:bg-amber-500/10"
                            onClick={() => openBindDialog(item)}
                          >
                            未绑定
                          </Button>
                        )}
                      </TableCell>
                      <TableCell>
                        <div className="flex items-center gap-3 text-xs text-muted-foreground tabular-nums">
                          <span className="inline-flex items-center gap-1">
                            <Eye className="size-3.5" />
                            {item.view_count ?? 0}
                          </span>
                          <span className="inline-flex items-center gap-1">
                            <Heart className="size-3.5" />
                            {item.want_count ?? 0}
                          </span>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="flex items-center justify-end gap-1">
                          <Button
                            variant="ghost"
                            size="icon-sm"
                            title="编辑商品"
                            onClick={() => openEditSheet(item)}
                          >
                            <Edit3 className="size-4" />
                          </Button>
                          {isOnline && (
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              title="擦亮商品"
                              disabled={polishMutation.isPending}
                              onClick={() => polishMutation.mutate(item)}
                            >
                              <Sparkles className="size-4 text-amber-500" />
                            </Button>
                          )}
                          <DropdownMenu>
                            <DropdownMenuTrigger asChild>
                              <Button variant="ghost" size="icon-sm" aria-label="更多操作">
                                <MoreHorizontal className="size-4" />
                              </Button>
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              <DropdownMenuItem onClick={() => openEditSheet(item)}>
                                <Edit3 className="size-4" />
                                编辑价格 / 文案
                              </DropdownMenuItem>
                              <DropdownMenuItem onClick={() => openBindDialog(item)}>
                                <Link2 className="size-4" />
                                绑定发货规则
                              </DropdownMenuItem>
                              {isOnline ? (
                                <DropdownMenuItem
                                  onClick={() => unshelveMutation.mutate(item)}
                                >
                                  <ArrowDownToLine className="size-4" />
                                  下架商品
                                </DropdownMenuItem>
                              ) : !isAuditing ? (
                                <DropdownMenuItem
                                  onClick={() => shelveMutation.mutate(item)}
                                >
                                  <ArrowUpFromLine className="size-4" />
                                  重新上架
                                </DropdownMenuItem>
                              ) : null}
                              {isOnline && (
                                <DropdownMenuItem
                                  onClick={() => polishMutation.mutate(item)}
                                >
                                  <Sparkles className="size-4" />
                                  立即擦亮
                                </DropdownMenuItem>
                              )}
                              <DropdownMenuSeparator />
                              <DropdownMenuItem
                                variant="destructive"
                                onClick={() => setDeletingItem(item)}
                              >
                                <Trash2 className="size-4" />
                                删除商品
                              </DropdownMenuItem>
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>

          {/* Pagination */}
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <div>
              显示第 {safePageIndex * ITEM_PAGE_SIZE + 1} -{' '}
              {Math.min((safePageIndex + 1) * ITEM_PAGE_SIZE, sortedItems.length)}{' '}
              条，共 {sortedItems.length} 条
            </div>
            <div className="flex items-center gap-1.5">
              <Button
                variant="outline"
                size="sm"
                disabled={safePageIndex <= 0}
                onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
              >
                <ChevronLeft className="size-4" />
                上一页
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={safePageIndex >= totalPages - 1}
                onClick={() => setPageIndex((p) => Math.min(totalPages - 1, p + 1))}
              >
                下一页
                <ChevronRight className="size-4" />
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Lightbox */}
      <ImageLightbox
        open={lightbox.open}
        images={lightbox.images}
        title={lightbox.title}
        onClose={() => setLightbox((prev) => ({ ...prev, open: false }))}
      />

      {/* Inline Edit Sheet with dry_run Diff Preview */}
      <Sheet
        open={Boolean(editingItem)}
        onOpenChange={(open) => {
          if (!open) {
            setEditingItem(null)
            setDryRunPreview(null)
          }
        }}
      >
        <SheetContent className="sm:max-w-lg overflow-y-auto">
          <SheetHeader>
            <SheetTitle>编辑在售商品</SheetTitle>
            <SheetDescription>
              支持先执行试运行（Dry-Run）预览字段变更 Diff，确认后再提交到闲鱼。
            </SheetDescription>
          </SheetHeader>

          {editingItem && (
            <div className="space-y-4 px-4 py-2">
              <div className="space-y-1.5">
                <Label htmlFor="edit-title">商品标题</Label>
                <Input
                  id="edit-title"
                  value={editTitle}
                  onChange={(e) => setEditTitle(e.target.value)}
                />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div className="space-y-1.5">
                  <Label htmlFor="edit-price">售价 (CNY)</Label>
                  <Input
                    id="edit-price"
                    type="number"
                    step="0.01"
                    min="0"
                    value={editPrice}
                    onChange={(e) => setEditPrice(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="edit-qty">库存数量</Label>
                  <Input
                    id="edit-qty"
                    type="number"
                    min="0"
                    value={editQty}
                    onChange={(e) => setEditQty(e.target.value)}
                  />
                </div>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="edit-desc">商品描述</Label>
                <Textarea
                  id="edit-desc"
                  rows={6}
                  value={editDesc}
                  onChange={(e) => setEditDesc(e.target.value)}
                />
              </div>

              {dryRunPreview && (
                <div className="rounded-lg border border-sky-500/30 bg-sky-500/5 p-3 space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-semibold text-sky-700 dark:text-sky-300">
                      试运行 Diff 预览
                    </span>
                    <Badge variant="info">Dry-Run</Badge>
                  </div>
                  <p className="text-xs text-muted-foreground">{dryRunPreview.message}</p>
                  {dryRunPreview.diff && (
                    <pre className="max-h-40 overflow-auto rounded bg-background/80 p-2 text-[11px] font-mono">
                      {JSON.stringify(dryRunPreview.diff, null, 2)}
                    </pre>
                  )}
                </div>
              )}
            </div>
          )}

          <SheetFooter className="gap-2 sm:flex-row sm:justify-end">
            <Button
              variant="outline"
              disabled={!editingItem || editMutation.isPending}
              onClick={() =>
                editingItem && editMutation.mutate({ item: editingItem, dryRun: true })
              }
            >
              试运行预览 Diff
            </Button>
            <Button
              disabled={!editingItem || editMutation.isPending}
              onClick={() =>
                editingItem && editMutation.mutate({ item: editingItem, dryRun: false })
              }
            >
              {editMutation.isPending ? '提交中…' : '确认保存并同步'}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      {/* Bind Delivery Product Dialog */}
      <Dialog
        open={Boolean(bindingItem)}
        onOpenChange={(open) => !open && setBindingItem(null)}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>绑定自动发货规则</DialogTitle>
            <DialogDescription>
              为「{bindingItem?.title}」绑定发货规则后，买家拍下付款将自动按规则履约。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-2 py-2">
            <Label>选择发货规则</Label>
            <Select value={selectedProductId} onValueChange={setSelectedProductId}>
              <SelectTrigger>
                <SelectValue placeholder="请选择发货规则" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="none">不绑定（仅手动发货）</SelectItem>
                {products.map((p) => (
                  <SelectItem key={p.id} value={String(p.id)}>
                    {p.name} ({p.sku_code}) · ¥{p.default_price_cny}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setBindingItem(null)}>
              取消
            </Button>
            <Button
              disabled={!bindingItem || bindMutation.isPending}
              onClick={() =>
                bindingItem &&
                bindMutation.mutate({
                  item: bindingItem,
                  productId:
                    selectedProductId === 'none' ? null : Number(selectedProductId),
                })
              }
            >
              {bindMutation.isPending ? '保存中…' : '保存绑定'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Confirm Dialog */}
      <ConfirmDialog
        open={Boolean(deletingItem)}
        onOpenChange={(open) => !open && setDeletingItem(null)}
        title="确认删除该闲鱼商品？"
        description={
          deletingItem
            ? `将从闲鱼端删除「${deletingItem.title}」(${deletingItem.item_id})，此操作不可撤销。`
            : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deletingItem) deleteMutation.mutate(deletingItem)
        }}
      />
    </div>
  )
}
