import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Image as ImageIcon,
  Loader2,
  MoreHorizontal,
  PackageCheck,
  Plus,
  Search,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { getAccountStatusToneMeta } from '@/lib/status-tokens'
import { cn, errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type {
  ComplianceScanResult,
  DeliveryProduct,
  ListingDraft,
  PresetPublishResponse,
} from '@/types/index'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { buildItemWorkspaceNav } from '@/lib/item-nav'
import { EmptyState } from '@/components/common/EmptyState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { StatusBadge } from '@/components/common/StatusBadge'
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
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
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
  const { isLocked, runLocked } = useActionLock()

  const [searchText, setSearchText] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'preset' | 'draft'>('all')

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

  // CSV Bulk Import Dialog
  const [bulkOpen, setBulkOpen] = useState(false)
  const [bulkCSV, setBulkCSV] = useState(
    'title,description,price_cny,quantity,category_name,image_urls\n示例数字商品,拍下自动发货使用说明,19.9,10,软件服务,'
  )
  const [bulkResult, setBulkResult] = useState<{
    message: string
    results: Array<{ row: number; ok: boolean; title?: string; error?: string }>
  } | null>(null)
  const [bulkSubmitting, setBulkSubmitting] = useState(false)

  // 1-Click Publish to Xianyu Dialog
  const [publishingCard, setPublishingCard] = useState<ListingDraft | null>(null)
  const [selectedAccountIds, setSelectedAccountIds] = useState<number[]>([])
  const [allowDuplicate, setAllowDuplicate] = useState(false)
  const [publishBusy, setPublishBusy] = useState(false)
  const [publishResults, setPublishResults] = useState<
    Array<{
      accountId: number
      accountName: string
      result?: PresetPublishResponse
      error?: string
    }>
  >([])

  // Per-Product Bargaining Floor & Low-Stock Threshold Quick Dialog
  const [guardCard, setGuardCard] = useState<ListingDraft | null>(null)
  const [guardProductId, setGuardProductId] = useState<string>('')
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
  const itemsCountQuery = useQuery({
    queryKey: ['items', 'all'],
    queryFn: () => apiClient.listItems({}),
  })
  const exposureQuery = useQuery({
    queryKey: ['exposure-insights', 'all'],
    queryFn: () => apiClient.getExposureInsights(),
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const itemsCount = (itemsCountQuery.data ?? []).length
  const unpolishedCount = exposureQuery.data?.summary?.unpolished_online ?? 0

  const productMap = useMemo(() => {
    const map = new Map<number, DeliveryProduct>()
    products.forEach((p) => map.set(p.id, p))
    return map
  }, [products])

  // Cards are reusable templates & drafts (not clone children)
  const cards = useMemo(() => {
    const all = listingsQuery.data ?? []
    return all.filter((l) => !l.source_listing_id)
  }, [listingsQuery.data])

  const filterCounts = useMemo(() => {
    let preset = 0
    let draft = 0
    for (const c of cards) {
      if (c.is_preset || c.status === 'preset') preset++
      else draft++
    }
    return { all: cards.length, preset, draft }
  }, [cards])

  const filteredCards = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return cards.filter((c) => {
      const isPresetCard = Boolean(c.is_preset || c.status === 'preset')
      if (statusFilter === 'preset' && !isPresetCard) return false
      if (statusFilter === 'draft' && isPresetCard) return false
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
      toast.success('商品模板已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除商品模板失败')),
  })

  const openGuardDialog = (card: ListingDraft) => {
    const initialPid = card.product_id ?? products[0]?.id ?? null
    const prod = initialPid ? productMap.get(initialPid) : undefined
    setGuardCard(card)
    setGuardProductId(initialPid ? String(initialPid) : '')
    setGuardLowStock(
      String(prod?.low_stock_threshold ?? prod?.low_stock_alert ?? 5)
    )
  }

  const handleGuardProductSelect = (val: string) => {
    setGuardProductId(val)
    const prod = productMap.get(Number(val))
    if (prod) {
      setGuardLowStock(
        String(prod.low_stock_threshold ?? prod.low_stock_alert ?? 5)
      )
    }
  }

  const saveGuardMutation = useMutation({
    mutationFn: async () => {
      if (!guardCard || !guardProductId) {
        throw new Error('请先选择关联的自动发货规则')
      }
      const pid = Number(guardProductId)
      const threshold = Math.max(0, Math.floor(Number(guardLowStock) || 0))
      if (guardCard.product_id !== pid) {
        await apiClient.patchListing(guardCard.id, { product_id: pid })
      }
      return apiClient.patchProduct(pid, {
        low_stock_threshold: threshold,
        low_stock_alert: threshold,
      })
    },
    onSuccess: () => {
      setGuardCard(null)
      void queryClient.invalidateQueries({ queryKey: ['products'] })
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      toast.success('已保存库存预警阈值')
    },
    onError: (err) => toast.error(errorMessage(err, '保存设置失败')),
  })

  const handleScanCard = async (card: ListingDraft) => {
    if (scanningId === card.id || isLocked(`card:scan:${card.id}`)) return
    await runLocked(`card:scan:${card.id}`, async () => {
      setScanningId(card.id)
      try {
        const res = await apiClient.scanCompliance({
          title: card.title,
          description: card.description,
        })
        setComplianceMap((prev) => ({ ...prev, [card.id]: res }))
        if (res.safe) {
          toast.success(`「${card.title.slice(0, 14)}」合规通过，无违禁词`)
        } else {
          toast.warning(`发现 ${res.hits.length} 处敏感词，建议点击「编辑」替换`)
        }
      } catch (err) {
        toast.error(errorMessage(err, '违禁词检查失败'))
      } finally {
        setScanningId(null)
      }
    })
  }

  const openPublishDialog = (card: ListingDraft) => {
    setPublishingCard(card)
    const defaultIds = accounts.filter((a) => a.enabled).map((a) => a.id)
    setSelectedAccountIds(
      card.account_id && defaultIds.includes(card.account_id)
        ? [card.account_id]
        : defaultIds.length > 0
          ? [defaultIds[0]]
          : accounts[0]
            ? [accounts[0].id]
            : []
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
      toast.warning('请至少勾选一个要发布的闲鱼账号')
      return
    }
    const cardId = publishingCard.id
    if (publishBusy || isLocked(`card:publish:${cardId}`)) return
    await runLocked(`card:publish:${cardId}`, async () => {
      setPublishBusy(true)
      try {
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
            const res = await apiClient.publishPreset(cardId, {
              dry_run: dryRun,
              account_id: accId,
              allow_duplicate: allowDuplicate,
            })
            results.push({ accountId: accId, accountName: accName, result: res })
          } catch (err) {
            results.push({
              accountId: accId,
              accountName: accName,
              error: errorMessage(err, '上架失败'),
            })
          }
        }

        setPublishResults(results)

        const okCount = results.filter((r) => r.result?.ok).length
        if (!dryRun && okCount > 0) {
          void queryClient.invalidateQueries({ queryKey: ['listings'] })
          void queryClient.invalidateQueries({ queryKey: ['items'] })
          void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        }
        toast[okCount === results.length ? 'success' : 'warning'](
          dryRun
            ? `预演完成：${okCount}/${results.length} 个账号检查通过`
            : `上架完成：成功发布至 ${okCount}/${results.length} 个账号`
        )
      } finally {
        setPublishBusy(false)
      }
    })
  }

  return (
    <div className="space-y-4">
      <h1 className="sr-only">商品模板</h1>

      {/* Single Clean Underline Hub Bar + Right Actions */}
      <SectionSubNav
        items={buildItemWorkspaceNav({
          itemsCount,
          unpolishedCount,
          templateCount: cards.length,
        })}
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-3 text-xs"
              onClick={() => {
                setBulkResult(null)
                setBulkOpen(true)
              }}
            >
              CSV 批量导入
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-3 text-xs"
              onClick={() => navigate('/publish')}
            >
              <Plus className="size-3.5" />
              新建模板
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

      {/* Single-Row Filter & Search Bar */}
      <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
        <div
          role="tablist"
          aria-label="模板类型筛选"
          className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs w-fit"
        >
          {(
            [
              { key: 'all', label: '全部', count: filterCounts.all },
              { key: 'preset', label: '模板', count: filterCounts.preset },
              { key: 'draft', label: '草稿', count: filterCounts.draft },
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
                <span className="font-mono text-[11px] tabular-nums">
                  {tab.count}
                </span>
              </button>
            )
          })}
        </div>

        <div className="relative w-full sm:w-[240px]">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            aria-label="搜索商品模板"
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            placeholder="搜索模板标题或描述…"
            className="h-9 pl-8 text-xs"
          />
        </div>
      </div>

      <h2 className="sr-only">模板列表</h2>

      {/* Responsive Template Grid */}
      {listingsQuery.isLoading ? (
        <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-[310px] rounded-lg" />
          ))}
        </div>
      ) : filteredCards.length === 0 ? (
        <EmptyState
          icon={PackageCheck}
          title={cards.length === 0 ? '暂无已保存的商品模板' : '未找到匹配的模板'}
          description={
            cards.length === 0
              ? '发布商品时点击「存为草稿/模板」，即可在此支持多账号快速重新上架。'
              : '可尝试切换模板筛选或清空搜索关键词。'
          }
          action={
            <Button
              type="button"
              size="sm"
              onClick={() => navigate('/publish')}
            >
              <Plus className="size-3.5" />
              新建模板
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
            const isPresetTemplate = Boolean(card.is_preset || card.status === 'preset')
            const boundProduct = card.product_id
              ? productMap.get(card.product_id) ?? null
              : null
            const floorPrice = boundProduct
              ? computeProfitFloor(boundProduct.upstream_cost_cny, boundProduct.min_profit_cny)
              : null

            return (
              <Card key={card.id} className="flex flex-col overflow-hidden py-0 gap-0">
                {/* 16:10 Compact Cover */}
                <div className="relative aspect-[16/10] w-full overflow-hidden bg-muted border-b">
                  {cover ? (
                    <button
                      type="button"
                      aria-label={`查看模板「${card.title}」图片`}
                      className="size-full cursor-pointer"
                      onClick={() =>
                        setLightbox({ open: true, images: imgs, title: card.title })
                      }
                    >
                      <img
                        src={cover}
                        alt={card.title}
                        className="size-full object-cover transition-transform duration-200 hover:scale-[1.02]"
                        loading="lazy"
                      />
                    </button>
                  ) : (
                    <div className="flex size-full flex-col items-center justify-center gap-1 text-muted-foreground">
                      <ImageIcon className="size-6 opacity-40" />
                      <span className="text-[11px]">无封面图</span>
                    </div>
                  )}

                  {/* Top-left badges */}
                  <div className="pointer-events-none absolute top-2 left-2 flex flex-wrap gap-1">
                    <StatusBadge
                      tone="neutral"
                      label={isPresetTemplate ? '模板' : '草稿'}
                      className="bg-background/95 backdrop-blur-xs"
                    />
                    {card.preset_stats && card.preset_stats.published_count > 0 && (
                      <StatusBadge
                        tone="success"
                        dot
                        label={`已上架 ${card.preset_stats.published_count}`}
                        className="bg-background/95 backdrop-blur-xs"
                      />
                    )}
                  </div>

                  {/* Top-right compliance check */}
                  <div className="absolute top-2 right-2">
                    {scan ? (
                      <button
                        type="button"
                        disabled={scanningId === card.id || isLocked(`card:scan:${card.id}`)}
                        onClick={() => void handleScanCard(card)}
                        className={cn(
                          'inline-flex h-6 items-center gap-1 rounded-md border px-2 text-[11px] font-medium shadow-2xs cursor-pointer disabled:opacity-60',
                          scan.safe
                            ? 'border-emerald-500/35 bg-background/95 text-emerald-700 dark:text-emerald-300'
                            : 'border-amber-500/45 bg-amber-500/95 text-amber-950'
                        )}
                      >
                        {scan.safe ? (
                          <>
                            <ShieldCheck className="size-3" />
                            合规
                          </>
                        ) : (
                          <>
                            <ShieldAlert className="size-3" />
                            {scan.hits.length} 处敏感词
                          </>
                        )}
                      </button>
                    ) : (
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        className="h-6 px-2 text-[11px] bg-background/90 backdrop-blur-xs"
                        disabled={scanningId === card.id || isLocked(`card:scan:${card.id}`)}
                        onClick={() => void handleScanCard(card)}
                      >
                        {scanningId === card.id || isLocked(`card:scan:${card.id}`)
                          ? '检查中…'
                          : '合规检测'}
                      </Button>
                    )}
                  </div>
                </div>

                <CardHeader className="p-3.5 pb-1.5">
                  <div className="line-clamp-2 min-h-[2.25rem] text-sm font-medium leading-snug">
                    {card.title}
                  </div>
                  <div className="flex items-center justify-between pt-1">
                    <span className="text-sm font-semibold text-foreground tabular-nums">
                      {formatPrice(price)}
                    </span>
                    <span className="text-xs text-muted-foreground tabular-nums">
                      库存 {card.quantity ?? 1}
                    </span>
                  </div>
                </CardHeader>

                <CardContent className="flex-1 px-3.5 pb-3 pt-0 space-y-2">
                  <p className="line-clamp-2 text-xs text-muted-foreground leading-relaxed">
                    {card.description || '暂无商品描述'}
                  </p>

                  <div className="flex flex-wrap items-center gap-1.5 text-xs">
                    {boundProduct ? (
                      <StatusBadge
                        tone="success"
                        dot
                        label={`已绑：${boundProduct.name}`}
                        className="max-w-full truncate text-[11px]"
                      />
                    ) : (
                      <StatusBadge
                        tone="neutral"
                        label="未绑发货规则"
                        className="text-[11px]"
                      />
                    )}

                    {boundProduct && floorPrice !== null && floorPrice > 0 && (
                      <Badge variant="outline" className="text-[11px] tabular-nums">
                        AI议价最低 {formatPrice(floorPrice)}
                      </Badge>
                    )}
                  </div>
                </CardContent>

                <CardFooter className="border-t bg-muted/15 px-3 py-2.5 flex items-center gap-1.5">
                  <Button
                    type="button"
                    size="sm"
                    className="flex-1 h-8 text-xs font-medium"
                    disabled={
                      isLocked(`card:publish:${card.id}`) || isLocked(`card:del:${card.id}`)
                    }
                    onClick={() => openPublishDialog(card)}
                  >
                    快速上架
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-8 px-2.5 text-xs"
                    disabled={isLocked(`card:del:${card.id}`)}
                    onClick={() => navigate(`/publish?cardId=${card.id}`)}
                  >
                    编辑
                  </Button>

                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={`更多模板操作：${card.title}`}
                      >
                        <MoreHorizontal className="size-4" />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <DropdownMenuItem
                        disabled={products.length === 0 || isLocked(`card:save:${card.id}`)}
                        onClick={() => openGuardDialog(card)}
                      >
                        <SlidersHorizontal className="size-4" />
                        库存预警阈值
                      </DropdownMenuItem>
                      <DropdownMenuItem
                        disabled={scanningId === card.id || isLocked(`card:scan:${card.id}`)}
                        onClick={() => void handleScanCard(card)}
                      >
                        <ShieldCheck className="size-4" />
                        重新检查违禁词
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        disabled={isLocked(`card:del:${card.id}`)}
                        onClick={() => setDeletingCard(card)}
                      >
                        <Trash2 className="size-4" />
                        删除模板
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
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

      {/* Quick Publish Template to Xianyu Dialog */}
      <Dialog
        open={Boolean(publishingCard)}
        onOpenChange={(open) => !open && setPublishingCard(null)}
      >
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">快速上架至闲鱼</DialogTitle>
            <DialogDescription className="text-xs leading-relaxed">
              将模板「{publishingCard?.title}」发布到所选闲鱼账号，已绑定的自动发货规则将自动同步生效。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-2">
              <div className="text-xs font-medium text-foreground">
                选择目标闲鱼账号（已选 {selectedAccountIds.length} 个）
              </div>
              {accounts.length === 0 ? (
                <div className="rounded-lg border border-dashed p-5 text-center space-y-2.5">
                  <p className="text-xs text-muted-foreground">
                    暂无已绑定的闲鱼账号，请先前往扫码添加。
                  </p>
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => {
                      setPublishingCard(null)
                      navigate('/accounts')
                    }}
                  >
                    前往添加闲鱼账号
                  </Button>
                </div>
              ) : (
                <div className="max-h-52 space-y-1.5 overflow-y-auto rounded-lg border p-2">
                  {accounts.map((acc) => {
                    const checked = selectedAccountIds.includes(acc.id)
                    const accMeta = getAccountStatusToneMeta(acc)
                    return (
                      <label
                        key={acc.id}
                        className={cn(
                          'flex min-h-10 items-center justify-between gap-2 rounded-md px-3 py-2 text-sm cursor-pointer transition-colors',
                          checked
                            ? 'border border-primary/40 bg-primary/[0.06] dark:border-blue-400/40 dark:bg-primary/15'
                            : 'hover:bg-muted/50'
                        )}
                      >
                        <div className="flex items-center gap-2.5 min-w-0">
                          <Checkbox
                            aria-label={`选择闲鱼账号 ${acc.nickname || acc.account_id}`}
                            checked={checked}
                            onCheckedChange={() => toggleAccountSelection(acc.id)}
                          />
                          <span className="truncate font-medium">
                            {acc.nickname || acc.account_id}
                          </span>
                        </div>
                        <StatusBadge
                          tone={accMeta.tone}
                          label={accMeta.shortLabel}
                          dot={accMeta.dot}
                        />
                      </label>
                    )
                  })}
                </div>
              )}
            </div>

            <label className="flex items-center gap-2.5 rounded-lg border bg-muted/20 px-3 py-2.5 text-xs text-muted-foreground cursor-pointer">
              <Checkbox
                aria-label="允许同一账号重复发布同款商品"
                checked={allowDuplicate}
                onCheckedChange={(v) => setAllowDuplicate(Boolean(v))}
              />
              <span>
                允许在同一账号重复发布同款商品（默认关闭以防重复铺货）
              </span>
            </label>

            {(publishingCard?.quantity ?? 1) > 1 &&
              selectedAccountIds.some((id) => {
                const a = accounts.find((x) => x.id === id)
                return a && a.seller_type !== 'fish_shop'
              }) && (
                <div className="rounded-lg border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200">
                  闲鱼个人卖家账号仅支持单链接库存 1 件，上架时将自动按 1 件提交。
                </div>
              )}

            {publishResults.length > 0 && (
              <div className="space-y-2 rounded-lg border bg-muted/25 p-3 max-h-48 overflow-y-auto">
                <div className="text-xs font-medium">发布结果</div>
                {publishResults.map((item) => (
                  <div
                    key={item.accountId}
                    className="flex flex-col gap-1 rounded-md border bg-background px-3 py-2 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium">{item.accountName}</span>
                      {item.result?.ok ? (
                        <StatusBadge
                          tone={item.result.dry_run ? 'warning' : 'success'}
                          dot
                          label={item.result.dry_run ? '预演通过' : '已上架'}
                        />
                      ) : (
                        <StatusBadge tone="danger" label="未成功" dot />
                      )}
                    </div>
                    <div className="text-muted-foreground">
                      {item.error || item.result?.message}
                    </div>
                    {item.result?.warnings && item.result.warnings.length > 0 && (
                      <div className="text-amber-800 dark:text-amber-300">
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
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={
                publishBusy ||
                (publishingCard ? isLocked(`card:publish:${publishingCard.id}`) : false) ||
                selectedAccountIds.length === 0
              }
              onClick={() => void runMultiAccountPublish(true)}
            >
              预演检查
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9 px-4"
              disabled={
                publishBusy ||
                (publishingCard ? isLocked(`card:publish:${publishingCard.id}`) : false) ||
                selectedAccountIds.length === 0
              }
              onClick={() => void runMultiAccountPublish(false)}
            >
              {(publishBusy ||
                (publishingCard ? isLocked(`card:publish:${publishingCard.id}`) : false)) && (
                <Loader2 className="size-3.5 animate-spin" />
              )}
              {publishBusy ||
              (publishingCard ? isLocked(`card:publish:${publishingCard.id}`) : false)
                ? '正在上架…'
                : `立即上架 (${selectedAccountIds.length})`}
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
            <DialogTitle className="text-base font-semibold">
              库存预警阈值
            </DialogTitle>
            <DialogDescription className="text-xs leading-relaxed">
              为模板关联的发货规则设置低库存提醒。AI 议价保底由「进价 + 单笔最低净利」自动计算，在发货规则里修改。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="guard-product-select">关联自动发货规则 *</Label>
              <Select
                value={guardProductId}
                onValueChange={handleGuardProductSelect}
              >
                <SelectTrigger id="guard-product-select" className="min-h-9">
                  <SelectValue placeholder="选择自动发货规则" />
                </SelectTrigger>
                <SelectContent>
                  {products.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                      {p.sku_code ? ` (${p.sku_code})` : ''}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-3">
              {(() => {
                const selectedProd = guardProductId ? productMap.get(Number(guardProductId)) : undefined
                const derivedFloor = selectedProd
                  ? computeProfitFloor(selectedProd.upstream_cost_cny, selectedProd.min_profit_cny)
                  : null
                return (
                  <div className="rounded-md border bg-muted/25 px-3 py-2 text-xs text-muted-foreground tabular-nums">
                    {derivedFloor !== null
                      ? `AI 议价最低价：${formatPrice(derivedFloor)}（进价 ${formatPrice(selectedProd?.upstream_cost_cny)} + 最低净利 ¥${selectedProd?.min_profit_cny ?? 0}）`
                      : '该规则无进价，AI 不议价'}
                  </div>
                )
              })()}

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="card-low-stock">低库存提醒阈值</Label>
                <Input
                  id="card-low-stock"
                  type="number"
                  min="0"
                  step="1"
                  value={guardLowStock}
                  onChange={(e) => setGuardLowStock(e.target.value)}
                  className="min-h-9"
                />
                <p className="text-[11px] text-muted-foreground">
                  可用卡密小于等于该数量时触发补货通知
                </p>
              </div>
            </div>
          </div>

          <DialogFooter className="gap-2 sm:flex-row">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              onClick={() => setGuardCard(null)}
            >
              取消
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9"
              disabled={
                !guardProductId ||
                saveGuardMutation.isPending ||
                (guardCard ? isLocked(`card:save:${guardCard.id}`) : false)
              }
              onClick={() => {
                if (!guardCard) return
                void runLocked(`card:save:${guardCard.id}`, () =>
                  saveGuardMutation.mutateAsync()
                )
              }}
            >
              {(saveGuardMutation.isPending ||
                (guardCard ? isLocked(`card:save:${guardCard.id}`) : false)) && (
                <Loader2 className="size-3.5 animate-spin" />
              )}
              {saveGuardMutation.isPending ||
              (guardCard ? isLocked(`card:save:${guardCard.id}`) : false)
                ? '保存中…'
                : '保存设置'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Confirm */}
      <Dialog open={bulkOpen} onOpenChange={setBulkOpen}>
        <DialogContent className="sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>CSV / TSV 批量导入商品模板</DialogTitle>
            <DialogDescription>
              支持逗号或 Tab 分隔（最多 200 行），导入时自动执行违禁词合规体检。表头字段：title,description,price_cny,quantity,category_name,image_urls（多图用 | 分隔）。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            <textarea
              aria-label="CSV 批量导入内容"
              rows={8}
              value={bulkCSV}
              onChange={(e) => setBulkCSV(e.target.value)}
              className="w-full rounded-md border border-input bg-background p-2.5 font-mono text-xs"
            />
            {bulkResult && (
              <div className="max-h-40 overflow-auto rounded-md border bg-muted/30 p-2.5 text-xs space-y-1">
                <div className="font-semibold text-foreground">{bulkResult.message}</div>
                {bulkResult.results.map((r) => (
                  <div
                    key={r.row}
                    className={
                      r.ok
                        ? 'text-emerald-700 dark:text-emerald-400'
                        : 'text-rose-700 dark:text-rose-400'
                    }
                  >
                    第 {r.row} 行：{r.title || '—'} — {r.ok ? '已创建草稿模板' : r.error || '失败'}
                  </div>
                ))}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" size="sm" onClick={() => setBulkOpen(false)}>
              关闭
            </Button>
            <Button
              type="button"
              size="sm"
              disabled={bulkSubmitting}
              onClick={() => {
                void runLocked('cards:bulk-import', async () => {
                  setBulkSubmitting(true)
                  try {
                    const res = await apiClient.bulkImportListings({
                      csv_text: bulkCSV,
                      save_as_preset: true,
                    })
                    setBulkResult({ message: res.message, results: res.results })
                    void queryClient.invalidateQueries({ queryKey: ['listings'] })
                    toast.success(res.message)
                  } catch (err) {
                    toast.error(errorMessage(err, '批量导入失败'))
                  } finally {
                    setBulkSubmitting(false)
                  }
                })
              }}
            >
              {bulkSubmitting ? '导入中…' : '开始合规检查并导入'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deletingCard)}
        onOpenChange={(open) => !open && setDeletingCard(null)}
        title="确认删除该商品模板？"
        description={
          deletingCard
            ? `删除模板「${deletingCard.title}」不会影响已在闲鱼上架销售的商品。`
            : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deletingCard ? isLocked(`card:del:${deletingCard.id}`) : false)
        }
        onConfirm={() => {
          if (deletingCard) {
            const targetId = deletingCard.id
            void runLocked(`card:del:${targetId}`, () => deleteMutation.mutateAsync(targetId))
          }
        }}
      />
    </div>
  )
}
