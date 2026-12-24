import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDownToLine,
  ArrowUpDown,
  ArrowUpFromLine,
  ChevronLeft,
  ChevronRight,
  Eye,
  Flame,
  Heart,
  Image as ImageIcon,
  Link2,
  Loader2,
  MoreHorizontal,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Shield,
  ShoppingBag,
  Trash2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { getShelfStatusToneMeta } from '@/lib/status-tokens'
import {
  cn,
  errorMessage,
  formatDateTime,
  formatPrice,
  resolveMediaUrl,
} from '@/lib/utils'
import type { DeliveryMode, DeliveryProduct, ItemEditResponse, XianyuItem } from '@/types/index'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { buildItemWorkspaceNav } from '@/lib/item-nav'
import { EmptyState } from '@/components/common/EmptyState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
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
import { ExposurePanel } from './ExposurePanel'
import { AutolistPanel } from './AutolistPanel'
import { AutomationRunsPanel } from './AutomationRunsPanel'
import { PriceSuggestPanel } from '@/pages/delivery/rules/PriceSuggestPanel'

function deriveDefaultPriceKeyword(item: XianyuItem, prod?: DeliveryProduct): string {
  const firstKw = prod?.title_keywords?.find((k) => k.trim())?.trim()
  if (firstKw) return firstKw
  if (prod?.name?.trim()) return prod.name.trim()
  const cleaned = (item.title || '')
    .replace(/[【】[\]]/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
  return Array.from(cleaned).slice(0, 24).join('')
}

function formatRuleStockSummary(prod?: DeliveryProduct): string | null {
  if (!prod) return null
  if (prod.delivery_mode === 'supplier') {
    return `上游 ${prod.upstream_stock ?? '—'}`
  }
  if (prod.delivery_mode === 'stock') {
    return `卡密余 ${prod.stock_available}`
  }
  return null
}

type StatusFilter = 'all' | 'online' | 'auditing' | 'offline' | 'sold' | 'deleted'

const DELIVERY_MODE_LABEL: Record<DeliveryMode | string, string> = {
  text: '固定内容（网盘/教程）',
  stock: '一单一码卡密',
  supplier: '上游货源代发',
  webhook: '自定义 Webhook',
}

export function ItemsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [searchParams, setSearchParams] = useSearchParams()

  const isExposureView = searchParams.get('tab') === 'exposure'
  const isAutolistView = searchParams.get('tab') === 'autolist'
  const isRunsView = searchParams.get('tab') === 'runs'
  const productIdParam = searchParams.get('productId')
  const activeProductFilterId = useMemo(() => {
    if (!productIdParam) return null
    const n = Number(productIdParam)
    return Number.isInteger(n) && n > 0 ? n : null
  }, [productIdParam])

  const [accountFilter, setAccountFilter] = useState<string>(
    searchParams.get('accountId') || 'all'
  )
  const [statusFilter, setStatusFilter] = useState<StatusFilter>(
    searchParams.get('status') === 'deleted'
      ? 'deleted'
      : searchParams.get('unbound') === '1'
        ? 'online'
        : 'all'
  )

  useEffect(() => {
    const paramStatus = searchParams.get('status')
    if (paramStatus === 'deleted') {
      setStatusFilter('deleted')
    }
  }, [searchParams])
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

  // Quick Reprice Dialog state
  const [quickPriceItem, setQuickPriceItem] = useState<XianyuItem | null>(null)
  const [quickPrice, setQuickPrice] = useState('')

  // Edit Sheet state
  const [editingItem, setEditingItem] = useState<XianyuItem | null>(null)
  const [editTitle, setEditTitle] = useState('')
  const [editDesc, setEditDesc] = useState('')
  const [editPrice, setEditPrice] = useState('')
  const [editQty, setEditQty] = useState('')
  const [dryRunPreview, setDryRunPreview] = useState<ItemEditResponse | null>(null)
  const [imageScanResult, setImageScanResult] = useState<{
    passed: boolean
    message?: string
    results: Array<{ index: number; url: string; passed: boolean; message?: string }>
  } | null>(null)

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
  const deletedItemsQuery = useQuery({
    queryKey: ['items', 'deleted', accountFilter],
    queryFn: () =>
      apiClient.listItems({
        status: 'deleted',
        ...(accountFilter !== 'all' ? { account_id: Number(accountFilter) } : {}),
      }),
  })
  const listingsCountQuery = useQuery({
    queryKey: ['listings'],
    queryFn: () => apiClient.listListings(),
  })
  const exposureQuery = useQuery({
    queryKey: ['exposure-insights', accountFilter !== 'all' ? Number(accountFilter) : 'all'],
    queryFn: () =>
      apiClient.getExposureInsights(
        accountFilter !== 'all' ? Number(accountFilter) : undefined
      ),
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const allItems = itemsQuery.data ?? []
  const deletedItems = deletedItemsQuery.data ?? []
  const templateCount = useMemo(
    () => (listingsCountQuery.data ?? []).filter((l) => !l.source_listing_id).length,
    [listingsCountQuery.data]
  )

  const oosMap = useMemo(() => {
    const map = new Map<string, { oos_protected?: boolean; pre_oos_price_cny?: number | null }>()
    for (const ins of exposureQuery.data?.items ?? []) {
      if (ins.oos_protected) {
        map.set(`${ins.account_id}-${ins.item_id}`, {
          oos_protected: ins.oos_protected,
          pre_oos_price_cny: ins.pre_oos_price_cny,
        })
      }
    }
    return map
  }, [exposureQuery.data?.items])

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

  const productById = useMemo(() => {
    const map = new Map<number, (typeof products)[number]>()
    products.forEach((p) => map.set(p.id, p))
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

  const unboundOnlineCount = useMemo(
    () => allItems.filter((i) => i.status === 'online' && !i.product_id).length,
    [allItems]
  )

  const unpolishedCount = exposureQuery.data?.summary?.unpolished_online ?? 0

  const filteredDeletedItems = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return deletedItems.filter((item) => {
      if (activeProductFilterId !== null && item.product_id !== activeProductFilterId) return false
      if (kw) {
        const hay = `${item.title} ${item.item_id} ${item.removed_reason ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [deletedItems, activeProductFilterId, searchText])

  const filteredItems = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return allItems.filter((item) => {
      if (activeProductFilterId !== null && item.product_id !== activeProductFilterId) return false
      if (statusFilter !== 'all' && item.status !== statusFilter) return false
      if (unboundOnly && item.product_id !== null) return false
      if (kw) {
        const hay = `${item.title} ${item.item_id} ${item.product_name ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [allItems, activeProductFilterId, statusFilter, unboundOnly, searchText])

  const activeProductFilterName =
    activeProductFilterId !== null
      ? productNameMap.get(activeProductFilterId) || `规则 #${activeProductFilterId}`
      : ''

  const clearProductFilter = () => {
    const nextParams = new URLSearchParams(searchParams)
    nextParams.delete('productId')
    setSearchParams(nextParams, { replace: true })
  }

  const invalidateItems = () => {
    void queryClient.invalidateQueries({ queryKey: ['items'] })
    void queryClient.invalidateQueries({ queryKey: ['exposure-insights'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  }

  const handleSyncItems = async () => {
    if (syncingAccount || isLocked('items:sync')) return
    const targetIds =
      accountFilter !== 'all'
        ? [Number(accountFilter)]
        : accounts.filter((a) => a.enabled).map((a) => a.id)
    if (targetIds.length === 0) {
      toast.info('暂无可用的在线闲鱼账号，请先前往「账号与设置」扫码绑定')
      return
    }
    await runLocked('items:sync', async () => {
      setSyncingAccount(true)
      try {
        let totalSynced = 0
        let totalRemoved = 0
        for (const id of targetIds) {
          const res = await apiClient.syncAccountItems(id, 'all')
          totalSynced += res.synced ?? 0
          totalRemoved += res.removed_items?.length ?? 0
        }
        invalidateItems()
        if (totalRemoved > 0) {
          toast.warning(
            `同步完成（${totalSynced} 件），发现 ${totalRemoved} 件商品从在售列表消失，请到「平台移除」查看原因`
          )
        } else {
          toast.success(`已同步 ${targetIds.length} 个账号，共拉取 ${totalSynced} 件商品`)
        }
      } catch (err) {
        toast.error(errorMessage(err, '同步商品失败'))
      } finally {
        setSyncingAccount(false)
      }
    })
  }

  const scanImagesMutation = useMutation({
    mutationFn: (item: XianyuItem) =>
      apiClient.scanComplianceImages({
        image_urls: item.image_urls ?? [],
        item_id: item.item_id,
      }),
    onSuccess: (res) => {
      setImageScanResult(res)
      if (res.passed) {
        toast.success(res.message || '图片合规检测通过')
      } else {
        toast.warning(res.message || '检测到疑似违规图片')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '图片合规检测失败')),
  })

  const probeRemovedMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.probeRemovedItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      invalidateItems()
      if (res.suspected) {
        toast.warning(`疑似违规/被移除：${res.reason}`)
      } else {
        toast.info(res.reason || '已更新移除原因')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '查询移除原因失败')),
  })

  const handleToggleUnboundFilter = () => {
    if (isExposureView) {
      const nextParams = new URLSearchParams(searchParams)
      nextParams.delete('tab')
      setSearchParams(nextParams, { replace: true })
    }
    if (unboundOnly) {
      setUnboundOnly(false)
      setStatusFilter('all')
    } else {
      setStatusFilter('online')
      setUnboundOnly(true)
    }
  }

  const shelveMutation = useMutation({
    mutationFn: (item: XianyuItem) => apiClient.shelveItem(item.item_id, item.account_id),
    onSuccess: (res) => {
      invalidateItems()
      toast.success(res.message || '商品已重新上架')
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
      toast.success(res.message || '擦亮成功，排名已刷新')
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
    onSuccess: (_, vars) => {
      setBindingItem(null)
      invalidateItems()
      toast.success(
        vars.productId
          ? '已绑定自动发货规则，买家付款后将自动发货'
          : '已取消自动发货绑定（改为手动发货）'
      )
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
        toast.info('已生成修改预演对比，确认无误后点击保存即可')
      } else {
        setEditingItem(null)
        setDryRunPreview(null)
        invalidateItems()
        toast.success(res.message || '商品价格与描述已同步到闲鱼')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '修改商品失败')),
  })

  const handlePolishItem = (item: XianyuItem) => {
    void runLocked(`polish:${item.item_id}`, () => polishMutation.mutateAsync(item))
  }

  const handleShelveItem = (item: XianyuItem) => {
    void runLocked(`shelve:${item.item_id}`, () => shelveMutation.mutateAsync(item))
  }

  const handleUnshelveItem = (item: XianyuItem) => {
    void runLocked(`unshelve:${item.item_id}`, () => unshelveMutation.mutateAsync(item))
  }

  const handleDeleteItem = (item: XianyuItem) => {
    void runLocked(`delete:${item.item_id}`, () => deleteMutation.mutateAsync(item))
  }

  const handleBindItem = (item: XianyuItem, productId: number | null) => {
    void runLocked(`bind:${item.item_id}`, () =>
      bindMutation.mutateAsync({ item, productId })
    )
  }

  const quickPriceMutation = useMutation({
    mutationFn: ({ item, priceCny }: { item: XianyuItem; priceCny: number }) =>
      apiClient.editItem(item.item_id, {
        account_id: item.account_id,
        price_cny: priceCny,
        dry_run: false,
      }),
    onSuccess: (res) => {
      setQuickPriceItem(null)
      invalidateItems()
      void queryClient.invalidateQueries({ queryKey: ['products'] })
      toast.success(res.message || '闲鱼售价已同步更新')
    },
    onError: (err) => toast.error(errorMessage(err, '快捷改价失败')),
  })

  const handleQuickReprice = (item: XianyuItem) => {
    const nextPrice = Number(quickPrice)
    if (!Number.isFinite(nextPrice) || nextPrice <= 0) {
      toast.warning('请输入大于 0 的闲鱼售价')
      return
    }
    void runLocked(`reprice:${item.item_id}`, async () => {
      try {
        await quickPriceMutation.mutateAsync({ item, priceCny: nextPrice })
      } catch {
        // handled by quickPriceMutation.onError
      }
    })
  }

  const openQuickPriceDialog = (item: XianyuItem) => {
    setQuickPriceItem(item)
    setQuickPrice(String(item.price_cny ?? ''))
  }

  const handleEditItem = (item: XianyuItem, dryRun: boolean) => {
    void runLocked(`edit:${item.item_id}:${dryRun ? 'dry' : 'live'}`, () =>
      editMutation.mutateAsync({ item, dryRun })
    )
  }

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
    if (item.product_id) {
      setSelectedProductId(String(item.product_id))
    } else if (products.length === 1) {
      setSelectedProductId(String(products[0].id))
    } else {
      setSelectedProductId('none')
    }
  }

  const ITEM_PAGE_SIZE = 20

  useEffect(() => {
    setPageIndex(0)
  }, [accountFilter, activeProductFilterId, statusFilter, unboundOnly, searchText, priceSort])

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

  const statusTabs = useMemo(() => {
    const base: Array<{ key: StatusFilter; label: string; count: number }> = [
      { key: 'all', label: '全部', count: statusCounts.all },
      { key: 'online', label: '在售', count: statusCounts.online },
      { key: 'auditing', label: '审核中', count: statusCounts.auditing },
      { key: 'offline', label: '已下架', count: statusCounts.offline },
    ]
    if (statusCounts.sold > 0 || statusFilter === 'sold') {
      base.push({ key: 'sold', label: '已售出', count: statusCounts.sold })
    }
    if (deletedItems.length > 0 || statusFilter === 'deleted') {
      base.push({ key: 'deleted', label: '平台移除', count: deletedItems.length })
    }
    return base
  }, [statusCounts, statusFilter, deletedItems.length])

  return (
    <div className="space-y-4">
      <h1 className="sr-only">
        {isExposureView ? '曝光擦亮' : isAutolistView ? '自动扩品' : isRunsView ? '自动执行记录' : '在售商品'}
      </h1>

      {/* Single Clean Underline Hub Bar + Right Actions */}
      <SectionSubNav
        items={buildItemWorkspaceNav({
          itemsCount: allItems.length,
          unpolishedCount,
          templateCount,
        })}
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-3 text-xs"
              disabled={syncingAccount || isLocked('items:sync')}
              onClick={() => void handleSyncItems()}
            >
              <RefreshCw
                className={cn(
                  'size-3.5',
                  (syncingAccount || isLocked('items:sync')) && 'animate-spin'
                )}
              />
              {syncingAccount || isLocked('items:sync') ? '同步中…' : '同步商品'}
            </Button>
            <Button
              type="button"
              size="sm"
              className="h-8 px-3 text-xs font-medium"
              onClick={() => navigate('/publish')}
            >
              <Plus className="size-3.5" />
              发布商品
            </Button>
          </>
        }
      />

      {isExposureView ? (
        <ExposurePanel
          accountId={accountFilter !== 'all' ? Number(accountFilter) : undefined}
          accountNameMap={accountNameMap}
        />
      ) : isAutolistView ? (
        <AutolistPanel />
      ) : isRunsView ? (
        <AutomationRunsPanel
          accountId={accountFilter !== 'all' ? Number(accountFilter) : undefined}
          accountNameMap={accountNameMap}
        />
      ) : (
        <>
          {/* Active Rule Filter Banner (?productId=<id>) */}
          {activeProductFilterId !== null && (
            <div
              role="region"
              aria-label="发货规则联动筛选提示"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-primary/25 bg-primary/[0.06] px-3.5 py-2 text-xs text-foreground shadow-2xs dark:border-blue-400/30 dark:bg-primary/15"
            >
              <div className="flex items-center gap-2 min-w-0">
                <Link2 className="size-3.5 shrink-0 text-primary dark:text-blue-300" />
                <span className="truncate">
                  正在查看关联发货规则「<strong className="font-semibold">{activeProductFilterName}</strong>」的商品（共{' '}
                  <span className="font-mono tabular-nums">{filteredItems.length}</span> 件）
                </span>
              </div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 shrink-0 bg-background px-2.5 text-xs font-medium"
                onClick={clearProductFilter}
              >
                <X className="size-3.5" />
                查看全部商品
              </Button>
            </div>
          )}

          {/* Slim 1-Line Warning Bar ONLY when unboundOnlineCount > 0 */}
          {unboundOnlineCount > 0 && (
            <div
              role="region"
              aria-label="未绑定自动发货提醒"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-amber-200/90 bg-amber-50/80 px-3.5 py-2 text-xs text-amber-950 shadow-2xs dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-100"
            >
              <div className="flex items-center gap-2 min-w-0">
                <AlertTriangle className="size-3.5 shrink-0 text-amber-700 dark:text-amber-300" />
                <span>
                  <strong className="font-semibold">
                    {unboundOnlineCount} 件在售商品未绑定自动发货
                  </strong>
                  <span className="hidden sm:inline text-amber-800/90 dark:text-amber-200/90">
                    {' '}
                    — 买家拍下需人工处理，点击规则列可快速完成绑定
                  </span>
                </span>
              </div>
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 shrink-0 border-amber-300/90 bg-white px-2.5 text-xs font-medium text-amber-950 shadow-2xs hover:bg-amber-100/60 hover:text-amber-950 dark:border-amber-400/35 dark:bg-amber-950/40 dark:text-amber-100 dark:hover:bg-amber-500/20"
                onClick={handleToggleUnboundFilter}
              >
                {unboundOnly ? '显示全部商品' : '筛选未绑定'}
              </Button>
            </div>
          )}

          {/* Clean Single-Row Search & Status Filter Bar */}
          <div className="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
            <div
              role="tablist"
              aria-label="商品状态筛选"
              className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs w-fit"
            >
              {statusTabs.map((tab) => {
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
                        active
                          ? 'text-primary dark:text-blue-200'
                          : 'text-muted-foreground'
                      )}
                    >
                      {tab.count}
                    </span>
                  </button>
                )
              })}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              {accounts.length > 0 ? (
                <Select value={accountFilter} onValueChange={setAccountFilter}>
                  <SelectTrigger
                    aria-label="按闲鱼账号筛选"
                    className="h-9 w-full sm:w-[155px] text-xs"
                  >
                    <SelectValue placeholder="全部闲鱼账号" />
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
              ) : null}

              <div className="relative w-full sm:w-[220px]">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="搜索商品标题或商品 ID"
                  spellCheck={false}
                  autoComplete="off"
                  value={searchText}
                  onChange={(e) => setSearchText(e.target.value)}
                  placeholder="搜索商品标题或 ID…"
                  className="h-9 pl-8 text-xs"
                />
              </div>

              <label className="flex h-9 items-center gap-2 rounded-md border bg-card px-2.5 text-xs text-muted-foreground cursor-pointer select-none hover:text-foreground">
                <Switch
                  checked={unboundOnly}
                  onCheckedChange={setUnboundOnly}
                  aria-label="仅看未绑规则商品"
                />
                <span>仅未绑定</span>
              </label>
            </div>
          </div>

          <h2 className="sr-only">商品列表</h2>

          {/* Loading / Empty / Responsive Mobile Cards + Desktop Table */}
          {statusFilter === 'deleted' ? (
            <div className="space-y-3">
              <div
                role="region"
                aria-label="平台移除说明"
                className="flex flex-wrap items-center gap-2 rounded-lg border border-rose-200/90 bg-rose-50/80 px-3.5 py-2.5 text-xs text-rose-950 shadow-2xs dark:border-rose-500/30 dark:bg-rose-500/10 dark:text-rose-100"
              >
                <AlertTriangle className="size-3.5 shrink-0 text-rose-700 dark:text-rose-300" />
                <span>
                  这里显示同步时从闲鱼列表消失的商品（非本系统删除）。闲鱼网页版没有违规记录接口，
                  <strong>如为违规处罚，请在闲鱼 App『我的 → 设置/客服 → 违规记录/申诉』查看与申诉</strong>。
                </span>
              </div>
              {deletedItemsQuery.isLoading ? (
                <div className="space-y-2.5">
                  {Array.from({ length: 3 }).map((_, i) => (
                    <Skeleton key={i} className="h-20 w-full rounded-lg" />
                  ))}
                </div>
              ) : filteredDeletedItems.length === 0 ? (
                <EmptyState
                  icon={ShoppingBag}
                  title="暂无平台移除商品"
                  description="同步时如果发现原本在售或审核中的商品消失，会自动记录在这里并推送提醒。"
                />
              ) : (
                <>
                  <div className="space-y-2.5 md:hidden">
                    {filteredDeletedItems.map((item) => {
                      const accName =
                        item.account_nickname ||
                        accountNameMap.get(item.account_id) ||
                        `账号 #${item.account_id}`
                      const isProbing =
                        probeRemovedMutation.isPending &&
                        probeRemovedMutation.variables?.item_id === item.item_id
                      return (
                        <div key={item.id} className="rounded-lg border bg-card p-3.5 space-y-2">
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0 space-y-1">
                              <div className="line-clamp-2 text-sm font-medium text-foreground">
                                {item.title || item.item_id}
                              </div>
                              <div className="text-xs text-muted-foreground font-mono">
                                {item.item_id} · {accName}
                              </div>
                            </div>
                            {item.removed_suspected_violation ? (
                              <StatusBadge tone="danger" label="疑似违规" dot />
                            ) : (
                              <StatusBadge tone="neutral" label="已移除" />
                            )}
                          </div>
                          <div className="text-xs text-muted-foreground">
                            移除时间：{formatDateTime(item.removed_at || item.synced_at)}
                          </div>
                          <div className="rounded-md bg-muted/50 px-2.5 py-1.5 text-xs text-foreground">
                            {item.removed_reason || '闲鱼在售列表中消失（非本系统删除）'}
                          </div>
                          <div className="flex justify-end">
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              disabled={isProbing}
                              onClick={() => probeRemovedMutation.mutate(item)}
                            >
                              {isProbing ? (
                                <Loader2 className="size-3.5 animate-spin" />
                              ) : (
                                <RefreshCw className="size-3.5" />
                              )}
                              查原因
                            </Button>
                          </div>
                        </div>
                      )
                    })}
                  </div>

                  <div className="hidden overflow-hidden rounded-lg border bg-card md:block">
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>商品</TableHead>
                          <TableHead className="w-[110px]">状态</TableHead>
                          <TableHead className="w-[160px]">移除时间</TableHead>
                          <TableHead>原因说明</TableHead>
                          <TableHead className="w-[110px] text-right">操作</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {filteredDeletedItems.map((item) => {
                          const accName =
                            item.account_nickname ||
                            accountNameMap.get(item.account_id) ||
                            `账号 #${item.account_id}`
                          const isProbing =
                            probeRemovedMutation.isPending &&
                            probeRemovedMutation.variables?.item_id === item.item_id
                          return (
                            <TableRow key={item.id}>
                              <TableCell>
                                <div className="min-w-0 space-y-0.5">
                                  <div className="max-w-[320px] truncate text-sm font-medium text-foreground" title={item.title}>
                                    {item.title || item.item_id}
                                  </div>
                                  <div className="flex items-center gap-2 text-xs text-muted-foreground">
                                    <CopyableText value={item.item_id} className="font-mono text-xs" />
                                    <span>·</span>
                                    <span>{accName}</span>
                                  </div>
                                </div>
                              </TableCell>
                              <TableCell>
                                {item.removed_suspected_violation ? (
                                  <StatusBadge tone="danger" label="疑似违规" dot />
                                ) : (
                                  <StatusBadge tone="neutral" label="已移除" />
                                )}
                              </TableCell>
                              <TableCell className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
                                {formatDateTime(item.removed_at || item.synced_at)}
                              </TableCell>
                              <TableCell className="max-w-[380px] text-xs text-foreground">
                                {item.removed_reason || '闲鱼在售列表中消失（非本系统删除）'}
                              </TableCell>
                              <TableCell className="text-right">
                                <Button
                                  type="button"
                                  variant="outline"
                                  size="sm"
                                  className="h-8 text-xs"
                                  disabled={isProbing}
                                  onClick={() => probeRemovedMutation.mutate(item)}
                                >
                                  {isProbing ? (
                                    <Loader2 className="size-3.5 animate-spin" />
                                  ) : (
                                    <RefreshCw className="size-3.5" />
                                  )}
                                  查原因
                                </Button>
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
          ) : itemsQuery.isLoading ? (
            <div className="space-y-2.5">
              {Array.from({ length: 5 }).map((_, i) => (
                <Skeleton key={i} className="h-20 w-full rounded-lg" />
              ))}
            </div>
          ) : filteredItems.length === 0 ? (
            <EmptyState
              icon={ShoppingBag}
              title={
                allItems.length === 0
                  ? '暂无已同步的闲鱼商品'
                  : unboundOnly
                    ? '当前没有未绑定自动发货的商品'
                    : '未找到匹配筛选条件的商品'
              }
              description={
                allItems.length === 0
                  ? '可点击「同步商品」拉取闲鱼在售列表，或直接点击「发布商品」上架。'
                  : unboundOnly
                    ? '当前筛选范围内在售商品均已绑定自动发货规则。'
                    : '可尝试切换状态筛选或清空搜索关键词。'
              }
              action={
                <div className="flex flex-wrap items-center justify-center gap-2">
                  {activeProductFilterId !== null ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={clearProductFilter}
                    >
                      查看全部商品
                    </Button>
                  ) : null}
                  {unboundOnly ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setUnboundOnly(false)
                        setStatusFilter('all')
                      }}
                    >
                      查看全部商品
                    </Button>
                  ) : null}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={syncingAccount || isLocked('items:sync')}
                    onClick={() => void handleSyncItems()}
                  >
                    <RefreshCw
                      className={cn(
                        'size-3.5',
                        (syncingAccount || isLocked('items:sync')) && 'animate-spin'
                      )}
                    />
                    {syncingAccount || isLocked('items:sync') ? '同步中…' : '同步商品'}
                  </Button>
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => navigate('/publish')}
                  >
                    <Plus className="size-3.5" />
                    发布商品
                  </Button>
                </div>
              }
            />
          ) : (
            <div className="space-y-3">
              {/* Mobile Responsive Card List (< md) */}
              <div className="space-y-2.5 md:hidden">
                {pagedItems.map((item) => {
                  const imgs = item.image_urls ?? []
                  const cover = imgs[0] ? resolveMediaUrl(imgs[0]) : ''
                  const accName =
                    item.account_nickname ||
                    accountNameMap.get(item.account_id) ||
                    `账号 #${item.account_id}`
                  const extraItem = item as XianyuItem & {
                    oos_protected?: boolean
                    pre_oos_price_cny?: number | null
                  }
                  const oosInfo = oosMap.get(`${item.account_id}-${item.item_id}`) ?? {
                    oos_protected: extraItem.oos_protected,
                    pre_oos_price_cny: extraItem.pre_oos_price_cny,
                  }
                  const shelfMeta = getShelfStatusToneMeta(item.status, oosInfo)
                  const boundProd = item.product_id ? productById.get(item.product_id) : undefined
                  const boundName =
                    item.product_name ||
                    (item.product_id ? productNameMap.get(item.product_id) : null)
                  const boundStockSummary = formatRuleStockSummary(boundProd)
                  const isOnline = item.status === 'online'
                  const isAuditing = item.status === 'auditing'

                  return (
                    <div
                      key={item.id}
                      className="rounded-lg border bg-card p-3.5 space-y-3"
                    >
                      {/* Cover + Title + Price */}
                      <div className="flex items-start gap-3">
                        <button
                          type="button"
                          disabled={imgs.length === 0}
                          aria-label={imgs.length > 0 ? `查看「${item.title}」大图` : '无封面图'}
                          onClick={() =>
                            imgs.length > 0 &&
                            setLightbox({ open: true, images: imgs, title: item.title })
                          }
                          className={cn(
                            'relative flex size-14 shrink-0 items-center justify-center overflow-hidden rounded-md border bg-muted',
                            imgs.length > 0 && 'cursor-pointer hover:ring-1 hover:ring-foreground/30'
                          )}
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
                            <span className="absolute right-0.5 bottom-0.5 rounded bg-black/70 px-1 text-[10px] font-medium text-white tabular-nums">
                              {imgs.length}
                            </span>
                          )}
                        </button>

                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="line-clamp-2 text-sm font-medium leading-snug text-foreground">
                            {item.title}
                          </div>
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex flex-wrap items-baseline gap-2">
                              <span className="text-sm font-semibold text-foreground tabular-nums">
                                {formatPrice(item.price_cny)}
                              </span>
                              {(() => {
                                const prod = item.product_id ? productById.get(item.product_id) : undefined
                                const cost = prod?.upstream_cost_cny
                                const isOosProtected = Boolean(oosInfo?.oos_protected) || item.price_cny >= 999
                                if (!prod || !cost || cost <= 0 || isOosProtected) return null
                                const floor = computeProfitFloor(cost, prod.min_profit_cny)
                                const profit = Math.round((item.price_cny - cost) * 100) / 100
                                if (floor !== null && item.price_cny < floor - 1e-6) {
                                  return (
                                    <span className="text-[11px] font-medium text-amber-700 dark:text-amber-300 tabular-nums">
                                      低于保底 {formatPrice(floor)}
                                    </span>
                                  )
                                }
                                return (
                                  <span className="text-[11px] text-muted-foreground tabular-nums">
                                    每单赚 {formatPrice(profit)}
                                  </span>
                                )
                              })()}
                            </div>
                            <StatusBadge
                              tone={shelfMeta.tone}
                              label={shelfMeta.shortLabel || shelfMeta.label}
                              dot={shelfMeta.dot}
                            />
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                            <span>{accName}</span>
                            <span>·</span>
                            <span className="tabular-nums">
                              曝光 {item.exposure_count ?? 0} / 浏览 {item.view_count ?? 0} / 想要 {item.want_count ?? 0}
                            </span>
                            {item.item_id && (
                              <>
                                <span>·</span>
                                <CopyableText
                                  value={item.item_id}
                                  label="商品ID"
                                  truncateMaxWidth="max-w-[120px]"
                                  className="text-xs"
                                />
                              </>
                            )}
                          </div>
                        </div>
                      </div>

                      {/* Effortless 1-Tap Bind Rule Button */}
                      <button
                        type="button"
                        disabled={isLocked(`bind:${item.item_id}`)}
                        onClick={() => openBindDialog(item)}
                        className={cn(
                          'flex min-h-9 w-full items-center justify-between gap-2 rounded-md border px-3 py-1.5 text-left text-xs transition-colors cursor-pointer disabled:opacity-60',
                          boundName
                            ? 'border-border bg-muted/35 text-foreground hover:bg-accent/50'
                            : isOnline
                              ? 'border-amber-500/40 bg-amber-500/12 font-medium text-amber-800 hover:bg-amber-500/18 dark:text-amber-300'
                              : 'border-dashed border-border text-muted-foreground hover:bg-accent/40 hover:text-foreground'
                        )}
                      >
                        <span className="flex items-center gap-2 min-w-0 truncate">
                          <span
                            className={cn(
                              'size-1.5 shrink-0 rounded-full',
                              boundName
                                ? 'bg-emerald-500'
                                : isOnline
                                  ? 'bg-amber-500'
                                  : 'bg-muted-foreground/50'
                            )}
                          />
                          <span className="min-w-0 truncate">
                            {boundName ? `已绑定：${boundName}` : '未绑发货规则 · 点击绑定'}
                          </span>
                          {boundName && boundStockSummary && (
                            <span className="shrink-0 rounded bg-background/80 px-1.5 py-0.5 text-[10px] text-muted-foreground tabular-nums">
                              {boundStockSummary}
                            </span>
                          )}
                        </span>
                        <span className="shrink-0 text-[11px] text-muted-foreground">
                          {boundName ? '更换' : '绑定'}
                        </span>
                      </button>

                      {/* Mobile Action Row */}
                      <div className="grid grid-cols-3 gap-2 border-t pt-2.5">
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="min-h-9 text-xs"
                          disabled={
                            isLocked(`reprice:${item.item_id}`) ||
                            isLocked(`edit:${item.item_id}:live`) ||
                            isLocked(`delete:${item.item_id}`)
                          }
                          onClick={() => openQuickPriceDialog(item)}
                        >
                          {isLocked(`reprice:${item.item_id}`) && (
                            <Loader2 className="size-3.5 animate-spin" />
                          )}
                          改价
                        </Button>

                        {isOnline ? (
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="min-h-9 text-xs"
                            disabled={
                              isLocked(`polish:${item.item_id}`) ||
                              isLocked(`unshelve:${item.item_id}`)
                            }
                            onClick={() => handlePolishItem(item)}
                          >
                            {isLocked(`polish:${item.item_id}`) && (
                              <Loader2 className="size-3.5 animate-spin" />
                            )}
                            擦亮
                          </Button>
                        ) : !isAuditing ? (
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            className="min-h-9 text-xs"
                            disabled={isLocked(`shelve:${item.item_id}`)}
                            onClick={() => handleShelveItem(item)}
                          >
                            {isLocked(`shelve:${item.item_id}`) && (
                              <Loader2 className="size-3.5 animate-spin" />
                            )}
                            上架
                          </Button>
                        ) : (
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            disabled
                            className="min-h-9 text-xs"
                          >
                            审核中
                          </Button>
                        )}

                        <DropdownMenu>
                          <DropdownMenuTrigger asChild>
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              className="min-h-9 text-xs"
                              aria-label={`更多操作：${item.title}`}
                            >
                              <MoreHorizontal className="size-4" />
                            </Button>
                          </DropdownMenuTrigger>
                          <DropdownMenuContent align="end">
                            <DropdownMenuItem
                              disabled={
                                isLocked(`edit:${item.item_id}:live`) ||
                                isLocked(`delete:${item.item_id}`)
                              }
                              onClick={() => openEditSheet(item)}
                            >
                              <Pencil className="size-4" />
                              编辑标题与详情
                            </DropdownMenuItem>
                            <DropdownMenuItem
                              disabled={isLocked(`bind:${item.item_id}`)}
                              onClick={() => openBindDialog(item)}
                            >
                              <Link2 className="size-4" />
                              绑定发货规则
                            </DropdownMenuItem>
                            {isOnline ? (
                              <DropdownMenuItem
                                disabled={
                                  isLocked(`unshelve:${item.item_id}`) ||
                                  isLocked(`polish:${item.item_id}`)
                                }
                                onClick={() => handleUnshelveItem(item)}
                              >
                                <ArrowDownToLine className="size-4" />
                                下架商品
                              </DropdownMenuItem>
                            ) : !isAuditing ? (
                              <DropdownMenuItem
                                disabled={isLocked(`shelve:${item.item_id}`)}
                                onClick={() => handleShelveItem(item)}
                              >
                                <ArrowUpFromLine className="size-4" />
                                重新上架
                              </DropdownMenuItem>
                            ) : null}
                            <DropdownMenuSeparator />
                            <DropdownMenuItem
                              variant="destructive"
                              disabled={
                                isLocked(`delete:${item.item_id}`) ||
                                isLocked(`shelve:${item.item_id}`) ||
                                isLocked(`unshelve:${item.item_id}`)
                              }
                              onClick={() => setDeletingItem(item)}
                            >
                              <Trash2 className="size-4" />
                              从闲鱼删除
                            </DropdownMenuItem>
                          </DropdownMenuContent>
                        </DropdownMenu>
                      </div>
                    </div>
                  )
                })}
              </div>

              {/* Desktop Table (>= md) */}
              <div className="hidden md:block min-w-0 max-w-full overflow-hidden rounded-lg border bg-card">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead className="w-14">封面</TableHead>
                      <TableHead>商品信息</TableHead>
                      <TableHead>
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="-ml-2 h-8 px-2 text-xs font-medium"
                          onClick={() =>
                            setPriceSort((prev) =>
                              prev === null ? 'asc' : prev === 'asc' ? 'desc' : null
                            )
                          }
                        >
                          售价
                          <ArrowUpDown className="size-3.5" />
                        </Button>
                      </TableHead>
                      <TableHead>状态</TableHead>
                      <TableHead>自动发货规则</TableHead>
                      <TableHead>曝光 / 浏览 / 想要</TableHead>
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
                      const extraItem = item as XianyuItem & {
                        oos_protected?: boolean
                        pre_oos_price_cny?: number | null
                      }
                      const oosInfo = oosMap.get(`${item.account_id}-${item.item_id}`) ?? {
                        oos_protected: extraItem.oos_protected,
                        pre_oos_price_cny: extraItem.pre_oos_price_cny,
                      }
                      const shelfMeta = getShelfStatusToneMeta(item.status, oosInfo)
                      const boundProd = item.product_id ? productById.get(item.product_id) : undefined
                      const boundName =
                        item.product_name ||
                        (item.product_id ? productNameMap.get(item.product_id) : null)
                      const boundStockSummary = formatRuleStockSummary(boundProd)
                      const isOnline = item.status === 'online'
                      const isAuditing = item.status === 'auditing'

                      return (
                        <TableRow key={item.id}>
                          <TableCell>
                            <button
                              type="button"
                              disabled={imgs.length === 0}
                              aria-label={imgs.length > 0 ? `查看「${item.title}」大图` : '无封面图'}
                              onClick={() =>
                                imgs.length > 0 &&
                                setLightbox({ open: true, images: imgs, title: item.title })
                              }
                              className={cn(
                                'relative flex size-10 shrink-0 items-center justify-center overflow-hidden rounded-md border bg-muted',
                                imgs.length > 0 &&
                                  'cursor-pointer hover:ring-1 hover:ring-foreground/30'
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
                                <span className="absolute right-0.5 bottom-0.5 rounded bg-black/70 px-1 text-[10px] font-medium text-white tabular-nums">
                                  {imgs.length}
                                </span>
                              )}
                            </button>
                          </TableCell>
                          <TableCell>
                            <div className="max-w-[260px] space-y-0.5 whitespace-normal">
                              <div className="line-clamp-2 text-sm font-medium leading-snug">
                                {item.title}
                              </div>
                              <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                <span className="truncate max-w-[110px]">{accName}</span>
                                {item.item_id && (
                                  <>
                                    <span>·</span>
                                    <CopyableText
                                      value={item.item_id}
                                      label="商品ID"
                                      truncateMaxWidth="max-w-[110px]"
                                      className="text-xs"
                                    />
                                  </>
                                )}
                                {item.polished_at && (
                                  <>
                                    <span>·</span>
                                    <RelativeTimeTicker
                                      value={item.polished_at}
                                      prefix="擦亮 "
                                    />
                                  </>
                                )}
                              </div>
                            </div>
                          </TableCell>
                          <TableCell className="whitespace-nowrap">
                            <div className="space-y-0.5 tabular-nums">
                              <div className="font-medium text-foreground">
                                {formatPrice(item.price_cny)}
                              </div>
                              <div className="text-xs text-muted-foreground">
                                库存 {item.quantity ?? 0}
                              </div>
                              {(() => {
                                const prod = item.product_id ? productById.get(item.product_id) : undefined
                                const cost = prod?.upstream_cost_cny
                                const isOosProtected = Boolean(oosInfo?.oos_protected) || item.price_cny >= 999
                                if (!prod || !cost || cost <= 0 || isOosProtected) return null
                                const floor = computeProfitFloor(cost, prod.min_profit_cny)
                                const profit = Math.round((item.price_cny - cost) * 100) / 100
                                if (floor !== null && item.price_cny < floor - 1e-6) {
                                  return (
                                    <div className="text-[11px] font-medium text-amber-700 dark:text-amber-300">
                                      低于保底 {formatPrice(floor)}
                                    </div>
                                  )
                                }
                                return (
                                  <div className="text-[11px] text-muted-foreground">
                                    每单赚 {formatPrice(profit)}
                                  </div>
                                )
                              })()}
                            </div>
                          </TableCell>
                          <TableCell>
                            <div className="space-y-0.5">
                              <StatusBadge
                                tone={shelfMeta.tone}
                                label={shelfMeta.shortLabel}
                                dot={shelfMeta.dot}
                                title={shelfMeta.label}
                              />
                              {isOnline &&
                                oosInfo?.oos_protected &&
                                oosInfo.pre_oos_price_cny != null && (
                                  <div className="text-[11px] text-muted-foreground tabular-nums whitespace-nowrap">
                                    原价 {formatPrice(oosInfo.pre_oos_price_cny)}
                                  </div>
                                )}
                            </div>
                          </TableCell>
                          <TableCell>
                            {boundName ? (
                              <div className="space-y-0.5">
                                <button
                                  type="button"
                                  title={`已绑定：${boundName}（点击更换）`}
                                  disabled={isLocked(`bind:${item.item_id}`)}
                                  onClick={() => openBindDialog(item)}
                                  className="inline-flex max-w-[210px] items-center gap-1.5 rounded-md border border-border bg-muted/35 px-2.5 py-1 text-xs font-medium text-foreground transition-colors hover:bg-accent cursor-pointer disabled:opacity-60"
                                >
                                  <span className="size-1.5 shrink-0 rounded-full bg-emerald-500" />
                                  <span className="truncate">已绑定：{boundName}</span>
                                </button>
                                {boundStockSummary && (
                                  <div className="pl-1 text-[11px] text-muted-foreground tabular-nums">
                                    {boundStockSummary}
                                  </div>
                                )}
                              </div>
                            ) : isOnline ? (
                              <button
                                type="button"
                                disabled={isLocked(`bind:${item.item_id}`)}
                                onClick={() => openBindDialog(item)}
                                className="inline-flex items-center gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/12 px-2.5 py-1 text-xs font-medium text-amber-800 transition-colors hover:bg-amber-500/20 dark:text-amber-300 cursor-pointer whitespace-nowrap disabled:opacity-60"
                              >
                                <span className="size-1.5 shrink-0 rounded-full bg-amber-500" />
                                <span>未绑发货规则 · 点击绑定</span>
                              </button>
                            ) : (
                              <button
                                type="button"
                                disabled={isLocked(`bind:${item.item_id}`)}
                                onClick={() => openBindDialog(item)}
                                className="inline-flex items-center gap-1.5 rounded-md border border-dashed border-border px-2.5 py-1 text-xs text-muted-foreground transition-colors hover:bg-accent/50 hover:text-foreground cursor-pointer whitespace-nowrap disabled:opacity-60"
                              >
                                <span>未绑发货规则 · 点击绑定</span>
                              </button>
                            )}
                          </TableCell>
                          <TableCell className="whitespace-nowrap">
                            <div className="flex items-center gap-2.5 text-xs text-muted-foreground tabular-nums">
                              <span className="inline-flex items-center gap-1" title="曝光次数">
                                <Flame className="size-3.5" />
                                {item.exposure_count ?? 0}
                              </span>
                              <span className="inline-flex items-center gap-1" title="浏览人数">
                                <Eye className="size-3.5" />
                                {item.view_count ?? 0}
                              </span>
                              <span className="inline-flex items-center gap-1" title="想要人数">
                                <Heart className="size-3.5" />
                                {item.want_count ?? 0}
                              </span>
                            </div>
                          </TableCell>
                          <TableCell className="whitespace-nowrap">
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                type="button"
                                variant="outline"
                                size="sm"
                                className="h-8 px-2.5 text-xs"
                                title="快捷改价与 AI 同行比价"
                                disabled={
                                  isLocked(`reprice:${item.item_id}`) ||
                                  isLocked(`edit:${item.item_id}:live`) ||
                                  isLocked(`delete:${item.item_id}`)
                                }
                                onClick={() => openQuickPriceDialog(item)}
                              >
                                {isLocked(`reprice:${item.item_id}`) && (
                                  <Loader2 className="size-3.5 animate-spin" />
                                )}
                                改价
                              </Button>
                              {isOnline ? (
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="sm"
                                  className="h-8 px-2.5 text-xs"
                                  title="擦亮刷新排名"
                                  disabled={
                                    isLocked(`polish:${item.item_id}`) ||
                                    isLocked(`unshelve:${item.item_id}`)
                                  }
                                  onClick={() => handlePolishItem(item)}
                                >
                                  {isLocked(`polish:${item.item_id}`) && (
                                    <Loader2 className="size-3.5 animate-spin" />
                                  )}
                                  擦亮
                                </Button>
                              ) : !isAuditing ? (
                                <Button
                                  type="button"
                                  variant="ghost"
                                  size="sm"
                                  className="h-8 px-2.5 text-xs"
                                  disabled={isLocked(`shelve:${item.item_id}`)}
                                  onClick={() => handleShelveItem(item)}
                                >
                                  {isLocked(`shelve:${item.item_id}`) && (
                                    <Loader2 className="size-3.5 animate-spin" />
                                  )}
                                  上架
                                </Button>
                              ) : null}
                              <DropdownMenu>
                                <DropdownMenuTrigger asChild>
                                  <Button
                                    type="button"
                                    variant="ghost"
                                    size="icon-sm"
                                    aria-label={`更多操作：${item.title}`}
                                  >
                                    <MoreHorizontal className="size-4" />
                                  </Button>
                                </DropdownMenuTrigger>
                                <DropdownMenuContent align="end">
                                  <DropdownMenuItem
                                    disabled={
                                      isLocked(`edit:${item.item_id}:live`) ||
                                      isLocked(`delete:${item.item_id}`)
                                    }
                                    onClick={() => openEditSheet(item)}
                                  >
                                    <Pencil className="size-4" />
                                    编辑标题与详情
                                  </DropdownMenuItem>
                                  <DropdownMenuItem
                                    disabled={isLocked(`bind:${item.item_id}`)}
                                    onClick={() => openBindDialog(item)}
                                  >
                                    <Link2 className="size-4" />
                                    绑定自动发货规则
                                  </DropdownMenuItem>
                                  {isOnline ? (
                                    <DropdownMenuItem
                                      disabled={
                                        isLocked(`unshelve:${item.item_id}`) ||
                                        isLocked(`polish:${item.item_id}`)
                                      }
                                      onClick={() => handleUnshelveItem(item)}
                                    >
                                      <ArrowDownToLine className="size-4" />
                                      下架商品
                                    </DropdownMenuItem>
                                  ) : !isAuditing ? (
                                    <DropdownMenuItem
                                      disabled={isLocked(`shelve:${item.item_id}`)}
                                      onClick={() => handleShelveItem(item)}
                                    >
                                      <ArrowUpFromLine className="size-4" />
                                      重新上架
                                    </DropdownMenuItem>
                                  ) : null}
                                  {oosInfo.oos_protected && (
                                    <DropdownMenuItem
                                      onClick={() => navigate('/delivery/watchdog')}
                                    >
                                      <Shield className="size-4" />
                                      查看缺货保护设置
                                    </DropdownMenuItem>
                                  )}
                                  <DropdownMenuSeparator />
                                  <DropdownMenuItem
                                    variant="destructive"
                                    disabled={
                                      isLocked(`delete:${item.item_id}`) ||
                                      isLocked(`shelve:${item.item_id}`) ||
                                      isLocked(`unshelve:${item.item_id}`)
                                    }
                                    onClick={() => setDeletingItem(item)}
                                  >
                                    <Trash2 className="size-4" />
                                    从闲鱼删除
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
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                <div className="tabular-nums">
                  显示第 {safePageIndex * ITEM_PAGE_SIZE + 1} -{' '}
                  {Math.min((safePageIndex + 1) * ITEM_PAGE_SIZE, sortedItems.length)} 件，共{' '}
                  {sortedItems.length} 件商品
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
            </div>
          )}
        </>
      )}

      {/* Lightbox */}
      <ImageLightbox
        open={lightbox.open}
        images={lightbox.images}
        title={lightbox.title}
        onClose={() => setLightbox((prev) => ({ ...prev, open: false }))}
      />

      {/* Quick Reprice + AI Peer Pricing Dialog */}
      <Dialog
        open={Boolean(quickPriceItem)}
        onOpenChange={(open) => !open && setQuickPriceItem(null)}
      >
        <DialogContent className="sm:max-w-lg max-h-[90vh] overflow-y-auto overscroll-contain">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">快捷改价</DialogTitle>
            <DialogDescription className="text-xs leading-relaxed">
              实时调整闲鱼线上售价，可直接查询同行价并一键填入。
            </DialogDescription>
          </DialogHeader>

          {quickPriceItem && (() => {
            const prod = quickPriceItem.product_id
              ? productById.get(quickPriceItem.product_id)
              : undefined
            const cost = prod?.upstream_cost_cny ?? null
            const minProf = prod?.min_profit_cny ?? 0
            const hasCost = cost !== null && cost > 0
            const floor = hasCost ? computeProfitFloor(cost, minProf) : null
            const parsedPrice = Number(quickPrice)
            const validPrice = quickPrice.trim() !== '' && Number.isFinite(parsedPrice) && parsedPrice > 0
            const profit =
              hasCost && validPrice ? Math.round((parsedPrice - cost) * 100) / 100 : null
            const belowFloor =
              floor !== null && validPrice && parsedPrice < floor - 1e-6
            const defaultKw = deriveDefaultPriceKeyword(quickPriceItem, prod)

            return (
              <div className="space-y-4 py-1 min-w-0">
                <div className="rounded-lg border bg-muted/25 px-3 py-2.5 space-y-1">
                  <div className="line-clamp-2 text-sm font-medium leading-snug text-foreground">
                    {quickPriceItem.title}
                  </div>
                  <div className="text-xs text-muted-foreground tabular-nums">
                    当前闲鱼标价：
                    <span className="font-semibold text-foreground">
                      {formatPrice(quickPriceItem.price_cny)}
                    </span>
                  </div>
                  {(quickPriceItem.cooldown_days_left ?? 0) > 0 && (
                    <div className="mt-1.5 flex items-start gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/12 px-2.5 py-2 text-xs font-medium text-amber-800 dark:text-amber-200">
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
                      <span>
                        距上次核心修改不足 7 天（冷却剩余 {quickPriceItem.cooldown_days_left} 天），频繁改价可能触发闲鱼复审降权；仅建议在亏本保底等紧急情况调整。
                      </span>
                    </div>
                  )}
                </div>

                <div className="space-y-1.5">
                  <Label htmlFor="quick-item-price" className="text-xs font-medium">
                    闲鱼售价 (¥)
                  </Label>
                  <Input
                    id="quick-item-price"
                    type="number"
                    step="0.01"
                    min="0.01"
                    value={quickPrice}
                    onChange={(e) => setQuickPrice(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault()
                        handleQuickReprice(quickPriceItem)
                      }
                    }}
                    placeholder="输入新售价，如 19.9"
                    className="h-10 text-base font-semibold tabular-nums"
                  />

                  {hasCost && prod && (
                    <div className="space-y-1 pt-0.5 text-xs tabular-nums">
                      <p className="text-muted-foreground leading-relaxed">
                        关联规则：{prod.name} · 进价 {formatPrice(cost)} · 保底净利 ¥{minProf}
                        {floor !== null ? ` · 防亏保底价 ${formatPrice(floor)}` : ''}
                      </p>
                      {profit !== null && (
                        <p
                          className={cn(
                            'leading-relaxed',
                            belowFloor
                              ? 'font-medium text-amber-700 dark:text-amber-300'
                              : 'text-emerald-700 dark:text-emerald-400'
                          )}
                        >
                          改价后每单净赚 {formatPrice(profit)}
                        </p>
                      )}
                      {belowFloor && (
                        <div className="flex items-start gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/12 px-2.5 py-2 text-xs font-medium text-amber-800 dark:text-amber-200">
                          <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
                          <span>低于防亏保底价，买家拍下会被防亏本拦截</span>
                        </div>
                      )}
                    </div>
                  )}
                </div>

                <PriceSuggestPanel
                  key={quickPriceItem.item_id}
                  defaultKeyword={defaultKw}
                  productName={prod?.name || quickPriceItem.title || ''}
                  productId={prod?.id}
                  costCny={cost}
                  minProfitCny={minProf}
                  currentPrice={validPrice ? parsedPrice : quickPriceItem.price_cny || 0}
                  onApply={(price) => setQuickPrice(String(price))}
                />
              </div>
            )
          })()}

          <DialogFooter className="gap-2 sm:flex-row">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              onClick={() => setQuickPriceItem(null)}
            >
              取消
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9"
              disabled={
                !quickPriceItem ||
                quickPriceMutation.isPending ||
                isLocked(`reprice:${quickPriceItem.item_id}`)
              }
              onClick={() => quickPriceItem && handleQuickReprice(quickPriceItem)}
            >
              {quickPriceItem &&
                (quickPriceMutation.isPending ||
                  isLocked(`reprice:${quickPriceItem.item_id}`)) && (
                  <Loader2 className="size-3.5 animate-spin" />
                )}
              {quickPriceItem &&
              (quickPriceMutation.isPending || isLocked(`reprice:${quickPriceItem.item_id}`))
                ? '正在同步…'
                : '立即同步闲鱼改价'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Inline Edit Sheet */}
      <Sheet
        open={Boolean(editingItem)}
        onOpenChange={(open) => {
          if (!open) {
            setEditingItem(null)
            setDryRunPreview(null)
            setImageScanResult(null)
          }
        }}
      >
        <SheetContent className="sm:max-w-lg overflow-y-auto">
          <SheetHeader>
            <SheetTitle>修改商品售价与描述</SheetTitle>
            <SheetDescription>
              修改后点击「保存并同步」即可更新闲鱼线上商品，也可先执行预演对比改动字段。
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
              <div className="grid grid-cols-2 gap-3 [&>*]:min-w-0">
                <div className="space-y-1.5">
                  <Label htmlFor="edit-price">闲鱼标价 (¥)</Label>
                  <Input
                    id="edit-price"
                    type="number"
                    step="0.01"
                    min="0"
                    value={editPrice}
                    onChange={(e) => setEditPrice(e.target.value)}
                  />
                  {(() => {
                    const boundProd = editingItem.product_id
                      ? productById.get(editingItem.product_id)
                      : undefined
                    const cost = boundProd?.upstream_cost_cny
                    if (!boundProd || !cost || cost <= 0) return null
                    const minProf = boundProd.min_profit_cny ?? 0
                    const floor = computeProfitFloor(cost, minProf)
                    const nextPrice = Number(editPrice) || 0
                    const profit = Math.round((nextPrice - cost) * 100) / 100
                    const belowFloor = floor !== null && nextPrice > 0 && nextPrice < floor - 1e-6
                    return (
                      <p
                        className={cn(
                          'text-[11px] leading-snug tabular-nums',
                          belowFloor
                            ? 'font-medium text-amber-700 dark:text-amber-300'
                            : 'text-muted-foreground'
                        )}
                      >
                        进价 {formatPrice(cost)} · 最低净利 ¥{minProf}
                        {floor !== null ? ` · 保底 ${formatPrice(floor)}` : ''} · 按此价每单赚{' '}
                        {formatPrice(profit)}
                        {belowFloor && '（低于保底，买家下单会被防亏本拦截）'}
                      </p>
                    )
                  })()}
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

              {(editingItem.image_urls?.length ?? 0) > 0 && (
                <div className="rounded-lg border bg-muted/25 p-3 space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-medium text-foreground">
                      主图与详情图 OCR 合规检测（共 {editingItem.image_urls?.length ?? 0} 张）
                    </span>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 text-xs"
                      disabled={scanImagesMutation.isPending}
                      onClick={() => scanImagesMutation.mutate(editingItem)}
                    >
                      {scanImagesMutation.isPending ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Shield className="size-3.5" />
                      )}
                      检测图片文字违规
                    </Button>
                  </div>
                  {imageScanResult && (
                    <div className="space-y-1.5 pt-1">
                      {imageScanResult.results.map((r) => (
                        <div
                          key={r.index}
                          className="flex items-start justify-between gap-2 rounded bg-background px-2.5 py-1.5 text-xs border"
                        >
                          <span className="text-foreground">
                            第 {r.index} 张：{r.message || (r.passed ? '通过' : '存在风险')}
                          </span>
                          <StatusBadge
                            tone={r.passed ? 'success' : 'danger'}
                            label={r.passed ? '通过' : '违规'}
                          />
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {dryRunPreview && (
                <div className="rounded-lg border bg-muted/30 p-3 space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-semibold text-foreground">
                      修改预演对比（未提交闲鱼）
                    </span>
                    <StatusBadge tone="warning" label="预演检查" dot />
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
              type="button"
              variant="outline"
              className="min-h-9"
              disabled={
                !editingItem ||
                editMutation.isPending ||
                isLocked(`edit:${editingItem.item_id}:dry`) ||
                isLocked(`edit:${editingItem.item_id}:live`)
              }
              onClick={() => editingItem && handleEditItem(editingItem, true)}
            >
              {editingItem && isLocked(`edit:${editingItem.item_id}:dry`) && (
                <Loader2 className="size-4 animate-spin" />
              )}
              预演对比
            </Button>
            <Button
              type="button"
              className="min-h-9"
              disabled={
                !editingItem ||
                editMutation.isPending ||
                isLocked(`edit:${editingItem.item_id}:dry`) ||
                isLocked(`edit:${editingItem.item_id}:live`)
              }
              onClick={() => editingItem && handleEditItem(editingItem, false)}
            >
              {editingItem &&
                (editMutation.isPending ||
                  isLocked(`edit:${editingItem.item_id}:live`)) && (
                  <Loader2 className="size-4 animate-spin" />
                )}
              {editingItem &&
              (editMutation.isPending || isLocked(`edit:${editingItem.item_id}:live`))
                ? '正在同步…'
                : '保存并同步'}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      {/* Crisp Auto-Delivery Rule Picker Dialog */}
      <Dialog
        open={Boolean(bindingItem)}
        onOpenChange={(open) => !open && setBindingItem(null)}
      >
        <DialogContent className="sm:max-w-lg max-h-[85vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">绑定自动发货规则</DialogTitle>
            <DialogDescription className="text-xs leading-relaxed">
              为「{bindingItem?.title}」指定发货规则后，买家付款即由系统自动交付固定内容、卡密或代发商品。
            </DialogDescription>
          </DialogHeader>

          {products.length === 0 ? (
            <div className="rounded-lg border border-dashed bg-muted/25 p-5 text-center space-y-3">
              <p className="text-sm font-medium text-foreground">
                暂无可用的自动发货规则
              </p>
              <p className="text-xs text-muted-foreground leading-relaxed">
                请先前往「自动发货」创建一条发货规则，完成后即可在此一键绑定。
              </p>
              <Button
                type="button"
                size="sm"
                onClick={() => {
                  setBindingItem(null)
                  navigate('/delivery/rules')
                }}
              >
                前往创建发货规则
              </Button>
            </div>
          ) : (
            <div className="min-w-0 space-y-2 py-1">
              <div className="max-h-72 space-y-1.5 overflow-y-auto pr-1">
                {products.map((p) => {
                  const selected = selectedProductId === String(p.id)
                  const modeLabel =
                    DELIVERY_MODE_LABEL[p.delivery_mode] ?? p.delivery_mode
                  return (
                    <label
                      key={p.id}
                      className={cn(
                        'flex cursor-pointer items-start gap-3 rounded-lg border p-3 transition-colors',
                        selected
                          ? 'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15'
                          : 'border-border bg-card hover:bg-muted/40'
                      )}
                    >
                      <input
                        type="radio"
                        name="bind-delivery-rule"
                        value={String(p.id)}
                        checked={selected}
                        onChange={() => setSelectedProductId(String(p.id))}
                        className="mt-0.5 accent-primary"
                      />
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="text-sm font-medium text-foreground">
                            {p.name}
                          </span>
                          {p.upstream_cost_cny != null && p.upstream_cost_cny > 0 && (
                            <span className="text-xs text-muted-foreground tabular-nums">
                              进价 {formatPrice(p.upstream_cost_cny)} · 保底净利 ¥
                              {p.min_profit_cny ?? 0}
                            </span>
                          )}
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                          <span>{modeLabel}</span>
                          {p.delivery_mode === 'stock' && (
                            <span>· 可用卡密 {p.stock_available}</span>
                          )}
                          {p.sku_code && <span className="font-mono">· {p.sku_code}</span>}
                        </div>
                      </div>
                    </label>
                  )
                })}

                <label
                  className={cn(
                    'flex cursor-pointer items-center gap-3 rounded-lg border p-3 transition-colors',
                    selectedProductId === 'none'
                      ? 'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15'
                      : 'border-border bg-card hover:bg-muted/40'
                  )}
                >
                  <input
                    type="radio"
                    name="bind-delivery-rule"
                    value="none"
                    checked={selectedProductId === 'none'}
                    onChange={() => setSelectedProductId('none')}
                    className="accent-primary"
                  />
                  <div className="text-xs text-muted-foreground">
                    暂不绑定（买家付款后由人工手动发货）
                  </div>
                </label>
              </div>
            </div>
          )}

          <DialogFooter className="gap-2 sm:flex-row">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              onClick={() => setBindingItem(null)}
            >
              取消
            </Button>
            {products.length > 0 && (
              <Button
                type="button"
                size="sm"
                className="min-h-9"
                disabled={
                  !bindingItem ||
                  bindMutation.isPending ||
                  isLocked(`bind:${bindingItem.item_id}`)
                }
                onClick={() =>
                  bindingItem &&
                  handleBindItem(
                    bindingItem,
                    selectedProductId === 'none' ? null : Number(selectedProductId)
                  )
                }
              >
                {bindingItem &&
                (bindMutation.isPending || isLocked(`bind:${bindingItem.item_id}`)) ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : null}
                {bindingItem &&
                (bindMutation.isPending || isLocked(`bind:${bindingItem.item_id}`))
                  ? '保存中…'
                  : selectedProductId === 'none'
                    ? '设为手动发货'
                    : '确认绑定'}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Confirm Dialog */}
      <ConfirmDialog
        open={Boolean(deletingItem)}
        onOpenChange={(open) => !open && setDeletingItem(null)}
        title="确认从闲鱼删除这件商品？"
        description={
          deletingItem
            ? `将从闲鱼线上彻底删除「${deletingItem.title}」，删除后不可恢复（如仅暂停销售，建议选择「下架商品」）。`
            : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deletingItem ? isLocked(`delete:${deletingItem.item_id}`) : false)
        }
        onConfirm={() => {
          if (deletingItem) handleDeleteItem(deletingItem)
        }}
      />
    </div>
  )
}
