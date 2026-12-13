import { useCallback, useEffect, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, Loader2 } from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import type {
  ComplianceHit,
  ComplianceScanResult,
  ListingInputPayload,
  ListingPublishResponse,
} from '@/types/index'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { PublishFormCard } from './PublishFormCard'
import { ComplianceSidebarPanel } from './ComplianceSidebarPanel'
import { PriceSuggestPanel } from '@/pages/delivery/rules/PriceSuggestPanel'
import { ComplianceInsightsDialog } from './ComplianceInsightsDialog'

export function PublishPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [searchParams] = useSearchParams()
  const cardIdParam = searchParams.get('cardId')
  const editingCardId = cardIdParam ? Number(cardIdParam) : null

  const [extraMediaOpen, setExtraMediaOpen] = useState(false)
  const marketKeywordRef = useRef('')

  // Core Form State
  const [accountId, setAccountId] = useState<string>('')
  const [productId, setProductId] = useState<string>('none')
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [priceCny, setPriceCny] = useState('')
  const [quantity, setQuantity] = useState('1')
  const [categoryId, setCategoryId] = useState('')
  const [imagePaths, setImagePaths] = useState<string[]>([])
  const [videoPath, setVideoPath] = useState<string | null>(null)
  const [selectedAddress, setSelectedAddress] = useState<Record<string, unknown>>({})

  // Compliance Scanner
  const [scanning, setScanning] = useState(false)
  const [compliance, setCompliance] = useState<ComplianceScanResult | null>(null)
  const [insightsOpen, setInsightsOpen] = useState(false)

  // Save & Publish
  const [activeDraftId, setActiveDraftId] = useState<number | null>(editingCardId)
  const [editingIsPreset, setEditingIsPreset] = useState<boolean>(false)
  const [saving, setSaving] = useState(false)
  const [publishPreview, setPublishPreview] = useState<ListingPublishResponse | null>(null)

  // Lightbox
  const [lightbox, setLightbox] = useState<{ open: boolean; index: number }>({
    open: false,
    index: 0,
  })

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: () => apiClient.listProducts(),
  })
  const categoriesQuery = useQuery({
    queryKey: ['xianyu-categories'],
    queryFn: () => apiClient.listCategories(),
  })
  const listingsQuery = useQuery({
    queryKey: ['listings'],
    queryFn: () => apiClient.listListings(),
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const categories = categoriesQuery.data ?? []
  const selectedAccount = accounts.find((a) => String(a.id) === accountId)
  const selectedProduct =
    productId !== 'none' ? products.find((p) => String(p.id) === productId) : undefined
  const isPersonalSeller = Boolean(selectedAccount && selectedAccount.seller_type !== 'fish_shop')

  // Default account selection
  useEffect(() => {
    if (!accountId && accounts.length > 0) {
      const online = accounts.find((a) => a.enabled && a.ws_connected) ?? accounts[0]
      setAccountId(String(online.id))
    }
  }, [accountId, accounts])

  // Load editing card if cardId present
  useEffect(() => {
    setActiveDraftId(editingCardId)
    if (!editingCardId) {
      setEditingIsPreset(false)
      return
    }
    if (!listingsQuery.data) return
    const found = listingsQuery.data.find((l) => l.id === editingCardId)
    if (!found) return
    setEditingIsPreset(Boolean(found.is_preset || found.status === 'preset'))
    setAccountId(String(found.account_id || ''))
    setProductId(found.product_id ? String(found.product_id) : 'none')
    setTitle(found.title || '')
    setDescription(found.description || '')
    setPriceCny(String(found.price_cny ?? found.price ?? ''))
    setQuantity(String(found.quantity ?? 1))
    setCategoryId(found.category_id || '')
    setImagePaths(found.image_paths ?? [])
    setVideoPath(found.video_path ?? null)
    if (found.address && typeof found.address === 'object') {
      setSelectedAddress(found.address)
    }
    if (found.video_path || found.category_id) {
      setExtraMediaOpen(true)
    }
  }, [editingCardId, listingsQuery.data])

  // Compliance scanner (debounced + manual)
  const runComplianceScan = useCallback(
    async (t: string, d: string, silent = true) => {
      if (!t.trim() && !d.trim()) {
        setCompliance(null)
        return
      }
      setScanning(true)
      try {
        const res = await apiClient.scanCompliance({ title: t, description: d })
        setCompliance(res)
        if (!silent) {
          toast[res.safe ? 'success' : 'warning'](
            res.safe
              ? '合规检测通过，未发现违禁词'
              : `发现 ${res.hits.length} 处敏感词，建议一键替换`
          )
        }
      } catch (err) {
        if (!silent) toast.error(errorMessage(err, '违禁词检查失败'))
      } finally {
        setScanning(false)
      }
    },
    []
  )

  useEffect(() => {
    const timer = window.setTimeout(() => {
      if (title.trim() || description.trim()) {
        void runComplianceScan(title, description, true)
      } else {
        setCompliance(null)
      }
    }, 500)
    return () => window.clearTimeout(timer)
  }, [title, description, runComplianceScan])

  const applySingleReplacement = (hit: ComplianceHit) => {
    const target = hit.matched_text || hit.word
    if (!target) return
    const replacement = hit.replacement ?? ''
    setTitle((prev) => prev.split(target).join(replacement))
    setDescription((prev) => prev.split(target).join(replacement))
    toast.success(
      replacement
        ? `已将「${target}」替换为「${replacement}」`
        : `已移除敏感词「${target}」`
    )
  }

  const applyAllSanitized = () => {
    if (!compliance) return
    if (
      compliance.sanitized_title !== undefined ||
      compliance.sanitized_description !== undefined
    ) {
      if (compliance.sanitized_title !== undefined) setTitle(compliance.sanitized_title)
      if (compliance.sanitized_description !== undefined)
        setDescription(compliance.sanitized_description)
    } else {
      let nextTitle = title
      let nextDesc = description
      for (const hit of compliance.hits) {
        const target = hit.matched_text || hit.word
        if (target) {
          const rep = hit.replacement ?? ''
          nextTitle = nextTitle.split(target).join(rep)
          nextDesc = nextDesc.split(target).join(rep)
        }
      }
      setTitle(nextTitle)
      setDescription(nextDesc)
    }
    toast.success('已一键替换全部敏感词')
  }

  const handleWhitelistTerm = async (term: string, reason = '手动加白名单') => {
    const clean = term.trim()
    if (!clean) return
    await runLocked(`comp:wl:${clean.toLowerCase()}`, async () => {
      try {
        await apiClient.upsertComplianceRule({
          term: clean,
          mode: 'whitelist',
          reason,
          evidence_source: 'custom',
        })
        toast.success(`已将「${clean}」加入白名单`)
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        void queryClient.invalidateQueries({ queryKey: ['compliance-audit-insights'] })
        void runComplianceScan(title, description, true)
      } catch (err) {
        toast.error(errorMessage(err, '加入白名单失败'))
      }
    })
  }

  const handleAddRuleTerm = async (
    term: string,
    opts: {
      category?: string
      replacement?: string
      reason?: string
      evidence_source?: string
    } = {}
  ): Promise<boolean> => {
    const clean = term.trim()
    if (!clean) return false
    let succeeded = false
    await runLocked(`comp:add:${clean.toLowerCase()}`, async () => {
      try {
        await apiClient.upsertComplianceRule({
          term: clean,
          mode: 'rule',
          category: opts.category || 'ai_search_blocked',
          replacement: opts.replacement ?? '',
          reason: opts.reason || '自定义屏蔽词',
          evidence_source: opts.evidence_source || 'custom',
        })
        toast.success(`已将「${clean}」加入屏蔽词库`)
        succeeded = true
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        void queryClient.invalidateQueries({ queryKey: ['compliance-audit-insights'] })
        void runComplianceScan(title, description, true)
      } catch (err) {
        toast.error(errorMessage(err, '加入屏蔽词库失败'))
      }
    })
    return succeeded
  }

  const buildPayload = (isPreset: boolean): ListingInputPayload | null => {
    if (!accountId) {
      toast.warning('请选择发布账号')
      return null
    }
    if (!title.trim()) {
      toast.warning('请填写商品标题')
      return null
    }
    const price = Number(priceCny)
    if (!price || price <= 0) {
      toast.warning('请填写大于 0 的商品售价')
      return null
    }
    return {
      account_id: Number(accountId),
      product_id: productId === 'none' ? null : Number(productId),
      title: title.trim(),
      description,
      price_cny: price,
      quantity: Math.max(1, Number(quantity) || 1),
      category_id: categoryId,
      address: selectedAddress,
      image_paths: imagePaths,
      video_path: videoPath,
      is_preset: isPreset,
    }
  }

  const handleSaveDraft = async () => {
    if (saving || isLocked('publish:submit')) return
    await runLocked('publish:submit', async () => {
      const payload = buildPayload(true)
      if (!payload) return
      setSaving(true)
      try {
        const targetId = editingCardId ?? activeDraftId
        if (targetId) {
          await apiClient.patchListing(targetId, payload)
          toast.success('商品模板已更新')
        } else {
          const created = await apiClient.createListing(payload)
          setActiveDraftId(created.id)
          toast.success('已保存至商品模板库')
        }
        setEditingIsPreset(true)
        void queryClient.invalidateQueries({ queryKey: ['listings'] })
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        navigate('/cards')
      } catch (err) {
        toast.error(errorMessage(err, '保存商品模板失败'))
      } finally {
        setSaving(false)
      }
    })
  }

  const handleSaveAndPublish = async (dryRun: boolean) => {
    if (saving || isLocked('publish:submit')) return
    await runLocked('publish:submit', async () => {
      const targetId = editingCardId ?? activeDraftId
      const payload = buildPayload(Boolean(targetId && editingIsPreset))
      if (!payload) return
      setSaving(true)
      try {
        const saved = targetId
          ? await apiClient.patchListing(targetId, payload)
          : await apiClient.createListing(payload)
        if (!targetId) {
          setActiveDraftId(saved.id)
        }
        const res = await apiClient.publishListing(saved.id, dryRun)
        setPublishPreview(res)
        void queryClient.invalidateQueries({ queryKey: ['listings'] })
        void queryClient.invalidateQueries({ queryKey: ['items'] })
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        if (dryRun) {
          toast.info(res.message || '预演检查完成（尚未发布到闲鱼）')
        } else if (res.ok) {
          toast.success(res.message || '商品已成功发布至闲鱼')
        } else {
          toast.warning(res.message || '发布返回提示，请查看下方结果详情')
        }
      } catch (err) {
        toast.error(errorMessage(err, dryRun ? '预演检查失败' : '立即发布失败'))
      } finally {
        setSaving(false)
      }
    })
  }

  const isSubmitting = saving || isLocked('publish:submit')

  return (
    <div className="space-y-5">
      {/* Clean Workspace Header */}
      <div className="flex flex-col gap-3 border-b border-border pb-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-center gap-3 min-w-0">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="-ml-2 h-8 px-2.5 text-xs text-muted-foreground hover:text-foreground"
            onClick={() => navigate(editingCardId ? '/cards' : '/items')}
          >
            <ArrowLeft className="size-3.5" />
            返回商品管理
          </Button>
          <span className="h-4 w-px bg-border" aria-hidden="true" />
          <h1 className="truncate text-lg font-semibold tracking-tight text-foreground">
            {editingCardId ? `编辑商品模板 #${editingCardId}` : '发布新商品'}
          </h1>
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-9 px-3 text-xs text-muted-foreground hover:text-foreground"
            disabled={isSubmitting || accounts.length === 0}
            onClick={() => void handleSaveAndPublish(true)}
          >
            预演检查
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-9 px-3.5 text-xs"
            disabled={isSubmitting || accounts.length === 0}
            onClick={() => void handleSaveDraft()}
          >
            {editingCardId ? '保存模板' : '存为草稿/模板'}
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-9 px-4 text-xs font-medium"
            disabled={isSubmitting || accounts.length === 0}
            onClick={() => void handleSaveAndPublish(false)}
          >
            {isSubmitting && <Loader2 className="size-3.5 animate-spin" />}
            {isSubmitting ? '正在发布…' : '立即发布'}
          </Button>
        </div>
      </div>

      {/* Ergonomic 2-Column Desktop Workspace */}
      <div className="grid gap-6 lg:grid-cols-12 items-start">
        <PublishFormCard
          editingCardId={editingCardId}
          accounts={accounts}
          products={products}
          categories={categories}
          isPersonalSeller={isPersonalSeller}
          isSubmitting={isSubmitting}
          accountId={accountId}
          onAccountIdChange={setAccountId}
          productId={productId}
          onProductIdChange={setProductId}
          title={title}
          onTitleChange={setTitle}
          description={description}
          onDescriptionChange={setDescription}
          priceCny={priceCny}
          onPriceCnyChange={setPriceCny}
          quantity={quantity}
          onQuantityChange={setQuantity}
          categoryId={categoryId}
          onCategoryIdChange={setCategoryId}
          imagePaths={imagePaths}
          onImagePathsChange={setImagePaths}
          videoPath={videoPath}
          onVideoPathChange={setVideoPath}
          selectedAddress={selectedAddress}
          onSelectedAddressChange={setSelectedAddress}
          extraMediaOpen={extraMediaOpen}
          onToggleExtraMedia={() => setExtraMediaOpen((v) => !v)}
          marketKeywordRef={marketKeywordRef}
          publishPreview={publishPreview}
          onOpenLightbox={(index) => setLightbox({ open: true, index })}
          onSaveDraft={() => void handleSaveDraft()}
          onSaveAndPublish={(dryRun) => void handleSaveAndPublish(dryRun)}
        />

        {/* RIGHT 5 COLS: Sticky Assistant Sidebar */}
        <aside className="lg:col-span-5 lg:sticky lg:top-16 space-y-4 min-w-0">
          <ComplianceSidebarPanel
            title={title}
            description={description}
            accountId={accountId}
            compliance={compliance}
            scanning={scanning}
            onRescan={() => void runComplianceScan(title, description, false)}
            onApplySingleReplacement={applySingleReplacement}
            onApplyAllSanitized={applyAllSanitized}
            onWhitelistTerm={handleWhitelistTerm}
            onAddRuleTerm={handleAddRuleTerm}
            onOpenInsights={() => setInsightsOpen(true)}
          />

          <PriceSuggestPanel
            defaultKeyword={title.trim()}
            productName={selectedProduct?.name ?? title.trim()}
            productId={selectedProduct?.id}
            costCny={selectedProduct?.upstream_cost_cny ?? null}
            minProfitCny={selectedProduct?.min_profit_cny ?? 0}
            currentPrice={Number(priceCny) || 0}
            onApply={(price) => setPriceCny(String(price))}
          />
        </aside>
      </div>

      <ComplianceInsightsDialog
        open={insightsOpen}
        onOpenChange={setInsightsOpen}
        accountId={accountId}
        onAddRuleTerm={handleAddRuleTerm}
        onWhitelistTerm={handleWhitelistTerm}
        onRescanSilent={() => void runComplianceScan(title, description, true)}
      />

      <ImageLightbox
        open={lightbox.open}
        images={imagePaths}
        initialIndex={lightbox.index}
        title={title || '商品图片预览'}
        onClose={() => setLightbox((prev) => ({ ...prev, open: false }))}
      />
    </div>
  )
}
