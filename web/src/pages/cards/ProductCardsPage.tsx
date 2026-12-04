import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  Copy,
  Edit3,
  Image as ImageIcon,
  PackageCheck,
  Plus,
  Rocket,
  Search,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type {
  ComplianceScanResult,
  DeliveryProduct,
  ListingDraft,
  PresetPublishResponse,
} from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { EmptyState } from '@/components/common/EmptyState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Checkbox } from '@/components/ui/checkbox'
import { Label } from '@/components/ui/label'
import { Card, CardContent, CardFooter, CardHeader } from '@/components/ui/card'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'

export function ProductCardsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const [searchText, setSearchText] = useState('')
  const [statusFilter, setStatusFilter] = useState<string>('all')

  // Lightbox
  const [lightbox, setLightbox] = useState<{
    open: boolean
    images: string[]
    title: string
  }>({ open: false, images: [], title: '' })

  // Compliance results cached by card ID
  const [complianceMap, setComplianceMap] = useState<
    Record<number, ComplianceScanResult>
  >({})
  const [scanningId, setScanningId] = useState<number | null>(null)

  // Delete confirm
  const [deletingCard, setDeletingCard] = useState<ListingDraft | null>(null)

  // Clone & Multi-Account Publish Dialog
  const [publishingCard, setPublishingCard] = useState<ListingDraft | null>(null)
  const [selectedAccountIds, setSelectedAccountIds] = useState<number[]>([])
  const [allowDuplicate, setAllowDuplicate] = useState(false)
  const [publishBusy, setPublishBusy] = useState(false)
  const [publishResults, setPublishResults] = useState<
    Array<{ accountId: number; accountName: string; result?: PresetPublishResponse; error?: string }>
  >([])

  // Per-Product Bargaining Floor & Low-Stock Threshold Quick Dialog
  const [guardCard, setGuardCard] = useState<ListingDraft | null>(null)
  const [guardProductId, setGuardProductId] = useState<string>('')
  const [guardMinPrice, setGuardMinPrice] = useState<string>('0')
  const [guardLowStock, setGuardLowStock] = useState<string>('5')

  const listingsQuery = useQuery({
    queryKey: ['listings'],
    queryFn: () => apiClient.listListings(),
  })
  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: () => apiClient.listProducts(),
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []

  const productMap = useMemo(() => {
    const map = new Map<number, DeliveryProduct>()
    products.forEach((p) => map.set(p.id, p))
    return map
  }, [products])

  // Cards are reusable presets & drafts (not clone children)
  const cards = useMemo(() => {
    const all = listingsQuery.data ?? []
    return all.filter((l) => !l.source_listing_id)
  }, [listingsQuery.data])

  const filteredCards = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return cards.filter((c) => {
      if (statusFilter === 'preset' && !c.is_preset && c.status !== 'preset') return false
      if (statusFilter === 'draft' && (c.is_preset || c.status === 'preset')) return false
      if (kw) {
        const hay = `${c.title} ${c.description} ${c.category_name ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [cards, searchText, statusFilter])

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteListing(id),
    onSuccess: () => {
      setDeletingCard(null)
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success('商品卡片已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除商品卡片失败')),
  })

  const openGuardDialog = (card: ListingDraft) => {
    const initialPid = card.product_id ?? products[0]?.id ?? null
    const prod = initialPid ? productMap.get(initialPid) : undefined
    setGuardCard(card)
    setGuardProductId(initialPid ? String(initialPid) : '')
    setGuardMinPrice(String(prod?.min_price_cny ?? 0))
    setGuardLowStock(
      String(prod?.low_stock_threshold ?? prod?.low_stock_alert ?? 5)
    )
  }

  const handleGuardProductSelect = (val: string) => {
    setGuardProductId(val)
    const prod = productMap.get(Number(val))
    if (prod) {
      setGuardMinPrice(String(prod.min_price_cny ?? 0))
      setGuardLowStock(
        String(prod.low_stock_threshold ?? prod.low_stock_alert ?? 5)
      )
    }
  }

  const saveGuardMutation = useMutation({
    mutationFn: async () => {
      if (!guardCard || !guardProductId) {
        throw new Error('请先选择关联的发货商品规则')
      }
      const pid = Number(guardProductId)
      const minPrice = Math.max(0, Number(guardMinPrice) || 0)
      const threshold = Math.max(0, Math.floor(Number(guardLowStock) || 0))
      if (guardCard.product_id !== pid) {
        await apiClient.patchListing(guardCard.id, { product_id: pid })
      }
      return apiClient.patchProduct(pid, {
        min_price_cny: minPrice,
        low_stock_threshold: threshold,
        low_stock_alert: threshold,
      })
    },
    onSuccess: () => {
      setGuardCard(null)
      void queryClient.invalidateQueries({ queryKey: ['products'] })
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      toast.success('商品议价底线与低库存预警阈值已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '保存防线参数失败')),
  })

  const handleScanCard = async (card: ListingDraft) => {
    setScanningId(card.id)
    try {
      const res = await apiClient.scanCompliance({
        title: card.title,
        description: card.description,
      })
      setComplianceMap((prev) => ({ ...prev, [card.id]: res }))
      if (res.safe) {
        toast.success(`「${card.title.slice(0, 14)}…」合规检测通过`)
      } else {
        toast.warning(`检测到 ${res.hits.length} 处合规风险词`)
      }
    } catch (err) {
      toast.error(errorMessage(err, '合规检测失败'))
    } finally {
      setScanningId(null)
    }
  }

  const openPublishDialog = (card: ListingDraft) => {
    setPublishingCard(card)
    const defaultIds = accounts.filter((a) => a.enabled).map((a) => a.id)
    setSelectedAccountIds(
      card.account_id && defaultIds.includes(card.account_id)
        ? [card.account_id]
        : defaultIds.slice(0, 1)
    )
    setAllowDuplicate(false)
    setPublishResults([])
  }

  const toggleAccountSelection = (id: number) => {
    setSelectedAccountIds((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
    )
  }

  const runMultiAccountPublish = async (dryRun: boolean) => {
    if (!publishingCard || selectedAccountIds.length === 0) {
      toast.warning('请至少选择一个目标闲鱼账号')
      return
    }
    setPublishBusy(true)
    const results: Array<{
      accountId: number
      accountName: string
      result?: PresetPublishResponse
      error?: string
    }> = []

    for (const accId of selectedAccountIds) {
      const acc = accounts.find((a) => a.id === accId)
      const accName = acc?.nickname || acc?.account_id || `账号 #${accId}`
      try {
        const res = await apiClient.publishPreset(publishingCard.id, {
          dry_run: dryRun,
          account_id: accId,
          allow_duplicate: allowDuplicate,
        })
        results.push({ accountId: accId, accountName: accName, result: res })
      } catch (err) {
        results.push({
          accountId: accId,
          accountName: accName,
          error: errorMessage(err, '发布失败'),
        })
      }
    }

    setPublishResults(results)
    setPublishBusy(false)

    const okCount = results.filter((r) => r.result?.ok).length
    if (!dryRun && okCount > 0) {
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      void queryClient.invalidateQueries({ queryKey: ['items'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    }
    toast[okCount === results.length ? 'success' : 'warning'](
      dryRun
        ? `试运行完成：${okCount}/${results.length} 个账号校验通过`
        : `多号发布完成：成功 ${okCount}/${results.length} 个账号`
    )
  }

  return (
    <div className="space-y-5">
      <PageHeader
        title="商品卡片库"
        description="整理好的可复用商品模板，支持合规状态检查、一键克隆与多账号批量上架"
        badge={<Badge variant="secondary">{cards.length} 张卡片</Badge>}
        actions={
          <Button size="sm" onClick={() => navigate('/publish')}>
            <Plus className="size-4" />
            新建商品卡片
          </Button>
        }
      />

      {/* Search & Filter */}
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="relative w-full sm:max-w-sm">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            placeholder="搜索卡片标题、描述、类目…"
            className="pl-8"
          />
        </div>
        <Select value={statusFilter} onValueChange={setStatusFilter}>
          <SelectTrigger className="w-[160px]">
            <SelectValue placeholder="卡片类型" />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部卡片 ({cards.length})</SelectItem>
            <SelectItem value="preset">预发模板</SelectItem>
            <SelectItem value="draft">普通草稿</SelectItem>
          </SelectContent>
        </Select>
      </div>

      {/* Responsive Card Grid */}
      {listingsQuery.isLoading ? (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
          {Array.from({ length: 8 }).map((_, i) => (
            <Skeleton key={i} className="h-[340px] rounded-xl" />
          ))}
        </div>
      ) : filteredCards.length === 0 ? (
        <EmptyState
          icon={PackageCheck}
          title="还没有商品卡片"
          description="前往「发品与比价」创建可复用的商品模板，即可随时克隆上架到多个闲鱼账号。"
          action={
            <Button size="sm" onClick={() => navigate('/publish')}>
              <Plus className="size-4" />
              去创建卡片
            </Button>
          }
        />
      ) : (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
          {filteredCards.map((card) => {
            const imgs = card.image_paths ?? []
            const cover = imgs[0] ? resolveMediaUrl(imgs[0]) : ''
            const price = card.price_cny ?? card.price ?? 0
            const scan = complianceMap[card.id]
            const boundProduct = card.product_id
              ? productMap.get(card.product_id) ?? null
              : null
            const floorPrice = boundProduct?.min_price_cny ?? 0
            const lowStockThreshold =
              boundProduct?.low_stock_threshold ?? boundProduct?.low_stock_alert ?? 5

            return (
              <Card key={card.id} className="flex flex-col overflow-hidden py-0 gap-0">
                {/* 1:1 Cover */}
                <div className="relative aspect-square w-full overflow-hidden bg-muted">
                  {cover ? (
                    <button
                      type="button"
                      className="size-full cursor-pointer"
                      onClick={() =>
                        setLightbox({ open: true, images: imgs, title: card.title })
                      }
                    >
                      <img
                        src={cover}
                        alt={card.title}
                        className="size-full object-cover transition-transform duration-200 hover:scale-105"
                        loading="lazy"
                      />
                    </button>
                  ) : (
                    <div className="flex size-full flex-col items-center justify-center gap-1.5 text-muted-foreground">
                      <ImageIcon className="size-8 opacity-50" />
                      <span className="text-xs">暂无封面图</span>
                    </div>
                  )}

                  {/* Top-left badges */}
                  <div className="pointer-events-none absolute top-2 left-2 flex flex-wrap gap-1">
                    <Badge variant={card.is_preset || card.status === 'preset' ? 'default' : 'secondary'}>
                      {card.is_preset || card.status === 'preset' ? '预发卡片' : card.status}
                    </Badge>
                    {card.preset_stats && card.preset_stats.published_count > 0 && (
                      <Badge variant="success">
                        已发 {card.preset_stats.published_count} 次
                      </Badge>
                    )}
                  </div>

                  {/* Top-right compliance badge */}
                  <div className="absolute top-2 right-2">
                    {scan ? (
                      <Badge
                        variant={
                          scan.safe
                            ? 'success'
                            : scan.risk_level === 'high'
                              ? 'destructive'
                              : 'warning'
                        }
                        className="cursor-pointer shadow-xs"
                        onClick={() => void handleScanCard(card)}
                      >
                        {scan.safe ? (
                          <>
                            <ShieldCheck className="size-3" />
                            合规通过
                          </>
                        ) : (
                          <>
                            <ShieldAlert className="size-3" />
                            {scan.hits.length} 处风险
                          </>
                        )}
                      </Badge>
                    ) : (
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        className="h-6 px-2 text-[11px] bg-background/85 backdrop-blur-xs"
                        disabled={scanningId === card.id}
                        onClick={() => void handleScanCard(card)}
                      >
                        <ShieldCheck className="size-3" />
                        {scanningId === card.id ? '扫描中' : '合规检测'}
                      </Button>
                    )}
                  </div>
                </div>

                <CardHeader className="p-3.5 pb-2">
                  <div className="line-clamp-2 min-h-[2.5rem] text-sm font-semibold leading-snug">
                    {card.title}
                  </div>
                  <div className="flex items-center justify-between pt-1">
                    <span className="text-base font-bold text-primary tabular-nums">
                      {formatPrice(price)}
                    </span>
                    <span className="text-xs text-muted-foreground">
                      库存 {card.quantity ?? 1}
                    </span>
                  </div>
                </CardHeader>

                <CardContent className="flex-1 px-3.5 pb-3 pt-0 space-y-2">
                  <p className="line-clamp-2 text-xs text-muted-foreground">
                    {card.description || '暂无描述'}
                  </p>
                  <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
                    {card.category_name && (
                      <Badge variant="outline" className="text-[11px]">
                        {card.category_name}
                      </Badge>
                    )}
                    {boundProduct && (
                      <Badge variant="info" className="text-[11px]">
                        规则：{boundProduct.name}
                      </Badge>
                    )}
                    {boundProduct && floorPrice > 0 && (
                      <Badge variant="outline" className="font-mono text-[11px]">
                        底价 {formatPrice(floorPrice)}
                      </Badge>
                    )}
                    {boundProduct && (
                      <Badge variant="secondary" className="font-mono text-[10px]">
                        预警 ≤{lowStockThreshold}
                      </Badge>
                    )}
                  </div>
                </CardContent>

                <CardFooter className="border-t bg-muted/20 p-2.5 flex items-center justify-between gap-1.5">
                  <Button
                    size="sm"
                    className="flex-1 h-8 text-xs"
                    onClick={() => openPublishDialog(card)}
                  >
                    <Copy className="size-3.5" />
                    克隆多号上架
                  </Button>
                  <Button
                    variant="outline"
                    size="icon-sm"
                    title="配置议价底线与低库存预警"
                    disabled={products.length === 0}
                    onClick={() => openGuardDialog(card)}
                  >
                    <SlidersHorizontal className="size-3.5" />
                  </Button>
                  <Button
                    variant="outline"
                    size="icon-sm"
                    title="编辑卡片"
                    onClick={() => navigate(`/publish?cardId=${card.id}`)}
                  >
                    <Edit3 className="size-3.5" />
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    title="删除卡片"
                    className="text-muted-foreground hover:text-destructive"
                    onClick={() => setDeletingCard(card)}
                  >
                    <Trash2 className="size-3.5" />
                  </Button>
                </CardFooter>
              </Card>
            )
          })}
        </div>
      )}

      {/* Lightbox */}
      <ImageLightbox
        open={lightbox.open}
        images={lightbox.images}
        title={lightbox.title}
        onClose={() => setLightbox((prev) => ({ ...prev, open: false }))}
      />

      {/* 1-Click Clone & Multi-Account Publish Dialog */}
      <Dialog
        open={Boolean(publishingCard)}
        onOpenChange={(open) => !open && setPublishingCard(null)}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <Rocket className="size-4 text-primary" />
              一键克隆与多账号上架
            </DialogTitle>
            <DialogDescription>
              将卡片「{publishingCard?.title}」克隆发布到选中的闲鱼账号，支持先试运行检查重复铺货与合规风险。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-2">
              <Label>选择目标闲鱼账号（已选 {selectedAccountIds.length} 个）</Label>
              {accounts.length === 0 ? (
                <div className="rounded-lg border border-dashed p-4 text-center text-xs text-muted-foreground">
                  暂无闲鱼账号，请先在账号页扫码连接。
                </div>
              ) : (
                <div className="max-h-48 space-y-1.5 overflow-y-auto rounded-lg border p-2">
                  {accounts.map((acc) => {
                    const checked = selectedAccountIds.includes(acc.id)
                    return (
                      <label
                        key={acc.id}
                        className={cn(
                          'flex items-center justify-between gap-2 rounded-md px-2.5 py-2 text-sm cursor-pointer transition-colors',
                          checked ? 'bg-primary/8' : 'hover:bg-muted/60'
                        )}
                      >
                        <div className="flex items-center gap-2.5 min-w-0">
                          <Checkbox
                            checked={checked}
                            onCheckedChange={() => toggleAccountSelection(acc.id)}
                          />
                          <span className="truncate font-medium">
                            {acc.nickname || acc.account_id}
                          </span>
                        </div>
                        <Badge variant={acc.ws_connected ? 'success' : 'secondary'}>
                          {acc.ws_connected ? '在线' : '离线'}
                        </Badge>
                      </label>
                    )
                  })}
                </div>
              )}
            </div>

            <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer">
              <Checkbox
                checked={allowDuplicate}
                onCheckedChange={(v) => setAllowDuplicate(Boolean(v))}
              />
              <span>允许同一账号重复铺货（忽略重复上架保护）</span>
            </label>

            {publishResults.length > 0 && (
              <div className="space-y-2 rounded-lg border bg-muted/30 p-3 max-h-48 overflow-y-auto">
                <div className="text-xs font-semibold">执行结果</div>
                {publishResults.map((item) => (
                  <div
                    key={item.accountId}
                    className="flex flex-col gap-1 rounded-md border bg-background px-2.5 py-2 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium">{item.accountName}</span>
                      {item.result?.ok ? (
                        <Badge variant={item.result.dry_run ? 'info' : 'success'}>
                          <CheckCircle2 className="size-3" />
                          {item.result.dry_run ? '试运行通过' : '已上架'}
                        </Badge>
                      ) : (
                        <Badge variant="destructive">失败</Badge>
                      )}
                    </div>
                    <div className="text-muted-foreground">
                      {item.error || item.result?.message}
                    </div>
                    {item.result?.warnings && item.result.warnings.length > 0 && (
                      <div className="text-amber-600 dark:text-amber-400">
                        提示：{item.result.warnings.join('；')}
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}
          </div>

          <DialogFooter className="gap-2 sm:flex-row">
            <Button
              variant="outline"
              disabled={publishBusy || selectedAccountIds.length === 0}
              onClick={() => void runMultiAccountPublish(true)}
            >
              试运行预览 (Dry-Run)
            </Button>
            <Button
              disabled={publishBusy || selectedAccountIds.length === 0}
              onClick={() => void runMultiAccountPublish(false)}
            >
              {publishBusy ? '发布中…' : `确认上架 (${selectedAccountIds.length})`}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Per-Product Floor Price & Low-Stock Threshold Dialog */}
      <Dialog
        open={Boolean(guardCard)}
        onOpenChange={(open) => !open && setGuardCard(null)}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <SlidersHorizontal className="size-4 text-primary" />
              议价底线与低库存预警
            </DialogTitle>
            <DialogDescription>
              为卡片「{guardCard?.title}」绑定的发货商品设置 AI 客服议价底线与实时库存推送阈值。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label>关联发货商品规则 *</Label>
              <Select
                value={guardProductId}
                onValueChange={handleGuardProductSelect}
              >
                <SelectTrigger>
                  <SelectValue placeholder="选择发货商品规则" />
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
                <Label htmlFor="card-min-price">议价底线 ¥ (min_price_cny)</Label>
                <Input
                  id="card-min-price"
                  type="number"
                  min="0"
                  step="0.1"
                  value={guardMinPrice}
                  onChange={(e) => setGuardMinPrice(e.target.value)}
                  placeholder="0 表示按全局折扣策略"
                />
                <p className="text-[11px] text-muted-foreground">
                  AI 智能客服绝不会承诺低于此金额的成交价
                </p>
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="card-low-stock">低库存预警阈值</Label>
                <Input
                  id="card-low-stock"
                  type="number"
                  min="0"
                  step="1"
                  value={guardLowStock}
                  onChange={(e) => setGuardLowStock(e.target.value)}
                />
                <p className="text-[11px] text-muted-foreground">
                  可用卡密 ≤ 阈值或归零时实时推送补货通知
                </p>
              </div>
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={() => setGuardCard(null)}>
              取消
            </Button>
            <Button
              disabled={!guardProductId || saveGuardMutation.isPending}
              onClick={() => saveGuardMutation.mutate()}
            >
              {saveGuardMutation.isPending ? '保存中…' : '保存参数'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Confirm */}
      <ConfirmDialog
        open={Boolean(deletingCard)}
        onOpenChange={(open) => !open && setDeletingCard(null)}
        title="确认删除商品卡片？"
        description={
          deletingCard ? `删除卡片「${deletingCard.title}」不会影响已上架的闲鱼商品。` : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deletingCard) deleteMutation.mutate(deletingCard.id)
        }}
      />
    </div>
  )
}
