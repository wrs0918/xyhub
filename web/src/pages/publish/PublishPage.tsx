import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowRight,
  BookOpen,
  CheckCircle2,
  Film,
  ImagePlus,
  MapPin,
  Plus,
  Radar,
  RefreshCw,
  Rocket,
  Save,
  Search,
  ShieldAlert,
  ShieldCheck,
  ShieldPlus,
  Sparkles,
  Trash2,
  TrendingUp,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type {
  ComplianceHit,
  ComplianceRule,
  ComplianceScanResult,
  KeywordProbeResult,
  ListingInputPayload,
  ListingPublishResponse,
  MarketSearchResponse,
  XianyuAddress,
} from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Separator } from '@/components/ui/separator'

const COMPLIANCE_CATEGORY_META: Record<
  string,
  { label: string; variant: 'destructive' | 'warning' | 'info' | 'secondary' }
> = {
  redline: { label: '红线违禁词', variant: 'destructive' },
  traffic_diversion: { label: '站外引流风险', variant: 'destructive' },
  exaggeration: { label: '夸大/极限词', variant: 'warning' },
  ai_search_blocked: { label: 'AI/搜索屏蔽词', variant: 'info' },
}

function getCategoryMeta(cat: string) {
  const key = cat.toLowerCase()
  return (
    COMPLIANCE_CATEGORY_META[key] ?? {
      label: cat || '合规提醒',
      variant: 'warning' as const,
    }
  )
}

function getEvidenceMeta(source?: string): {
  label: string
  variant: 'destructive' | 'warning' | 'info' | 'secondary'
} {
  switch ((source || '').toLowerCase()) {
    case 'official_rule':
      return { label: '官方红线', variant: 'destructive' }
    case 'search_verified':
      return { label: '搜0条实证', variant: 'info' }
    case 'audit_learned':
      return { label: '卡审归纳', variant: 'warning' }
    default:
      return { label: '自定义', variant: 'secondary' }
  }
}

export function PublishPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()
  const cardIdParam = searchParams.get('cardId')
  const editingCardId = cardIdParam ? Number(cardIdParam) : null

  const [activeStep, setActiveStep] = useState<'market' | 'editor'>(
    editingCardId ? 'editor' : 'market'
  )

  // Step 1: Market Search
  const [marketKeyword, setMarketKeyword] = useState('')
  const [marketSearching, setMarketSearching] = useState(false)
  const [marketResult, setMarketResult] = useState<MarketSearchResponse | null>(null)

  // Step 2: Editor state
  const [accountId, setAccountId] = useState<string>('')
  const [productId, setProductId] = useState<string>('none')
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [priceCny, setPriceCny] = useState('')
  const [quantity, setQuantity] = useState('1')
  const [categoryId, setCategoryId] = useState('')
  const [imagePaths, setImagePaths] = useState<string[]>([])
  const [videoPath, setVideoPath] = useState<string | null>(null)
  const [uploadingMedia, setUploadingMedia] = useState(false)

  // Address POI search
  const [addrKeyword, setAddrKeyword] = useState('')
  const [addrSearching, setAddrSearching] = useState(false)
  const [addrOptions, setAddrOptions] = useState<XianyuAddress[]>([])
  const [selectedAddress, setSelectedAddress] = useState<Record<string, unknown>>({})

  // AI Copy
  const [aiNotes, setAiNotes] = useState('')
  const [generatingAi, setGeneratingAi] = useState(false)

  // Compliance Scanner
  const [scanning, setScanning] = useState(false)
  const [compliance, setCompliance] = useState<ComplianceScanResult | null>(null)

  // Live Keyword Visibility Probe
  const [probeKeyword, setProbeKeyword] = useState('')
  const [probing, setProbing] = useState(false)
  const [probeResult, setProbeResult] = useState<KeywordProbeResult | null>(null)

  // Compliance Rules & Audit Insights Dialog
  const [insightsOpen, setInsightsOpen] = useState(false)
  const [insightsTab, setInsightsTab] = useState<'audit' | 'rules'>('audit')
  const [ruleSearch, setRuleSearch] = useState('')
  const [ruleModeFilter, setRuleModeFilter] = useState<'all' | 'rule' | 'whitelist'>('all')
  const [newRuleMode, setNewRuleMode] = useState<'rule' | 'whitelist'>('rule')
  const [newRuleTerm, setNewRuleTerm] = useState('')
  const [newRuleCategory, setNewRuleCategory] = useState('ai_search_blocked')
  const [newRuleReplacement, setNewRuleReplacement] = useState('')
  const [newRuleReason, setNewRuleReason] = useState('')
  const [savingRule, setSavingRule] = useState(false)

  // Save & Publish
  const [saving, setSaving] = useState(false)
  const [publishPreview, setPublishPreview] = useState<ListingPublishResponse | null>(null)

  // Lightbox
  const [lightbox, setLightbox] = useState<{ open: boolean; index: number }>({
    open: false,
    index: 0,
  })

  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const videoInputRef = useRef<HTMLInputElement | null>(null)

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
    enabled: Boolean(editingCardId),
  })
  const complianceRulesQuery = useQuery({
    queryKey: ['compliance-rules'],
    queryFn: () => apiClient.listComplianceRules('all'),
    enabled: insightsOpen,
  })
  const auditInsightsQuery = useQuery({
    queryKey: ['compliance-audit-insights', accountId],
    queryFn: () =>
      apiClient.getComplianceAuditInsights(accountId ? Number(accountId) : undefined),
    enabled: insightsOpen,
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const categories = categoriesQuery.data ?? []

  // Default account selection
  useEffect(() => {
    if (!accountId && accounts.length > 0) {
      const online = accounts.find((a) => a.enabled && a.ws_connected) ?? accounts[0]
      setAccountId(String(online.id))
    }
  }, [accountId, accounts])

  // Load editing card if cardId present
  useEffect(() => {
    if (!editingCardId || !listingsQuery.data) return
    const found = listingsQuery.data.find((l) => l.id === editingCardId)
    if (!found) return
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
    setActiveStep('editor')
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
            res.safe ? '合规检测通过，未发现违禁词' : `检测到 ${res.hits.length} 处合规风险`
          )
        }
      } catch (err) {
        if (!silent) toast.error(errorMessage(err, '合规扫描失败'))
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
    }, 550)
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
        : `已删除敏感词「${target}」`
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
    toast.success('已一键应用全部安全替换')
  }

  const handleWhitelistTerm = async (term: string, reason = '手动加白名单') => {
    if (!term.trim()) return
    try {
      await apiClient.upsertComplianceRule({
        term: term.trim(),
        mode: 'whitelist',
        reason,
        evidence_source: 'custom',
      })
      toast.success(`已将「${term.trim()}」加入白名单`)
      void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['compliance-audit-insights'] })
      void runComplianceScan(title, description, true)
    } catch (err) {
      toast.error(errorMessage(err, '加入白名单失败'))
    }
  }

  const handleAddRuleTerm = async (
    term: string,
    opts: {
      category?: string
      replacement?: string
      reason?: string
      evidence_source?: string
    } = {}
  ) => {
    if (!term.trim()) return
    try {
      await apiClient.upsertComplianceRule({
        term: term.trim(),
        mode: 'rule',
        category: opts.category || 'ai_search_blocked',
        replacement: opts.replacement ?? '',
        reason: opts.reason || '自定义屏蔽词',
        evidence_source: opts.evidence_source || 'custom',
      })
      toast.success(`已将「${term.trim()}」加入屏蔽词库`)
      if (probeResult && probeResult.keyword.toLowerCase() === term.trim().toLowerCase()) {
        setProbeResult({ ...probeResult, already_in_rules: true })
      }
      void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
      void queryClient.invalidateQueries({ queryKey: ['compliance-audit-insights'] })
      void runComplianceScan(title, description, true)
    } catch (err) {
      toast.error(errorMessage(err, '加入屏蔽词库失败'))
    }
  }

  const handleProbeKeyword = async () => {
    const kw = probeKeyword.trim()
    if (!kw) {
      toast.warning('请输入要探针实测的关键词')
      return
    }
    setProbing(true)
    try {
      const res = await apiClient.probeComplianceKeyword({
        keyword: kw,
        account_id: accountId ? Number(accountId) : undefined,
      })
      setProbeResult(res)
    } catch (err) {
      toast.error(errorMessage(err, '真机搜索探针失败'))
    } finally {
      setProbing(false)
    }
  }

  const handleCreateCustomRule = async () => {
    if (!newRuleTerm.trim()) {
      toast.warning('请输入词条内容')
      return
    }
    setSavingRule(true)
    try {
      await apiClient.upsertComplianceRule({
        term: newRuleTerm.trim(),
        mode: newRuleMode,
        category: newRuleMode === 'whitelist' ? 'custom' : newRuleCategory,
        replacement: newRuleMode === 'whitelist' ? '' : newRuleReplacement.trim(),
        reason: newRuleReason.trim(),
        evidence_source: 'custom',
      })
      toast.success(newRuleMode === 'whitelist' ? '已添加白名单' : '已添加屏蔽词规则')
      setNewRuleTerm('')
      setNewRuleReplacement('')
      setNewRuleReason('')
      void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
      void runComplianceScan(title, description, true)
    } catch (err) {
      toast.error(errorMessage(err, '保存规则失败'))
    } finally {
      setSavingRule(false)
    }
  }

  const handleToggleRule = async (rule: ComplianceRule, enabled: boolean) => {
    try {
      await apiClient.patchComplianceRule(rule.id, { enabled })
      void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
      void runComplianceScan(title, description, true)
    } catch (err) {
      toast.error(errorMessage(err, '更新规则状态失败'))
    }
  }

  const handleDeleteRule = async (rule: ComplianceRule) => {
    try {
      await apiClient.deleteComplianceRule(rule.id)
      toast.success(`已删除「${rule.term}」`)
      void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
      void runComplianceScan(title, description, true)
    } catch (err) {
      toast.error(errorMessage(err, '删除规则失败'))
    }
  }

  const filteredRules = useMemo(() => {
    const all = complianceRulesQuery.data ?? []
    const q = ruleSearch.trim().toLowerCase()
    return all.filter((r) => {
      if (ruleModeFilter !== 'all' && r.mode !== ruleModeFilter) return false
      if (!q) return true
      return (
        r.term.toLowerCase().includes(q) ||
        r.replacement.toLowerCase().includes(q) ||
        r.reason.toLowerCase().includes(q)
      )
    })
  }, [complianceRulesQuery.data, ruleSearch, ruleModeFilter])

  const handleMarketSearch = async () => {
    if (!marketKeyword.trim()) {
      toast.warning('请输入要查询行情的关键词')
      return
    }
    setMarketSearching(true)
    try {
      const res = await apiClient.searchMarket(
        marketKeyword.trim(),
        accountId ? Number(accountId) : undefined
      )
      setMarketResult(res)
      if (!title.trim()) setTitle(marketKeyword.trim())
    } catch (err) {
      toast.error(errorMessage(err, '市场比价查询失败'))
    } finally {
      setMarketSearching(false)
    }
  }

  const handleUseSuggestedPrice = (val: number | null | undefined) => {
    if (val === null || val === undefined) return
    setPriceCny(String(val))
    setActiveStep('editor')
    toast.success(`已采纳参考价 ${formatPrice(val)}`)
  }

  const handleGenerateAiCopy = async () => {
    const kw = (title || marketKeyword).trim()
    if (!kw) {
      toast.warning('请先填写商品标题或比价关键词')
      return
    }
    setGeneratingAi(true)
    try {
      const res = await apiClient.generateAiCopy({
        keyword: kw,
        notes: aiNotes.trim() || undefined,
        price_cny: priceCny ? Number(priceCny) : undefined,
      })
      if (res.title) setTitle(res.title)
      if (res.description) setDescription(res.description)
      toast.success('AI 文案已生成并填入表单')
    } catch (err) {
      toast.error(errorMessage(err, 'AI 生成文案失败'))
    } finally {
      setGeneratingAi(false)
    }
  }

  const handleSearchAddress = async () => {
    if (!addrKeyword.trim()) return
    setAddrSearching(true)
    try {
      const res = await apiClient.searchAddresses(
        addrKeyword.trim(),
        accountId ? Number(accountId) : undefined
      )
      setAddrOptions(res)
      if (res.length === 0) toast.info('未找到匹配的高德 POI 地址')
    } catch (err) {
      toast.error(errorMessage(err, '地址搜索失败'))
    } finally {
      setAddrSearching(false)
    }
  }

  const handleUploadFiles = async (files: FileList | null, kind: 'image' | 'video') => {
    if (!files || files.length === 0) return
    setUploadingMedia(true)
    try {
      for (const file of Array.from(files)) {
        const res = await apiClient.uploadMedia(file)
        if (kind === 'video' || res.media_type === 'video') {
          setVideoPath(res.path || res.url)
        } else {
          setImagePaths((prev) => [...prev, res.path || res.url])
        }
      }
      toast.success(kind === 'video' ? '视频上传成功' : `已上传 ${files.length} 张图片`)
    } catch (err) {
      toast.error(errorMessage(err, '媒体上传失败'))
    } finally {
      setUploadingMedia(false)
      if (fileInputRef.current) fileInputRef.current.value = ''
      if (videoInputRef.current) videoInputRef.current.value = ''
    }
  }

  const buildPayload = (isPreset: boolean): ListingInputPayload | null => {
    if (!accountId) {
      toast.warning('请选择目标闲鱼账号')
      return null
    }
    if (!title.trim()) {
      toast.warning('请填写商品标题')
      return null
    }
    const price = Number(priceCny)
    if (!price || price <= 0) {
      toast.warning('请填写有效的售价')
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

  const handleSaveCard = async () => {
    const payload = buildPayload(true)
    if (!payload) return
    setSaving(true)
    try {
      if (editingCardId) {
        await apiClient.patchListing(editingCardId, payload)
        toast.success('商品卡片已更新')
      } else {
        await apiClient.createListing(payload)
        toast.success('已保存为商品卡片模板')
      }
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      navigate('/cards')
    } catch (err) {
      toast.error(errorMessage(err, '保存商品卡片失败'))
    } finally {
      setSaving(false)
    }
  }

  const handleSaveAndPublish = async (dryRun: boolean) => {
    const payload = buildPayload(false)
    if (!payload) return
    setSaving(true)
    try {
      const saved = editingCardId
        ? await apiClient.patchListing(editingCardId, payload)
        : await apiClient.createListing(payload)
      const res = await apiClient.publishListing(saved.id, dryRun)
      setPublishPreview(res)
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
      void queryClient.invalidateQueries({ queryKey: ['items'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      if (dryRun) {
        toast.info(res.message || '试运行校验完成')
      } else if (res.ok) {
        toast.success(res.message || '商品已发布到闲鱼')
      } else {
        toast.warning(res.message || '发布返回异常，请检查预览信息')
      }
    } catch (err) {
      toast.error(errorMessage(err, dryRun ? '试运行失败' : '立即发布失败'))
    } finally {
      setSaving(false)
    }
  }

  const medianPrice = marketResult?.median_price_cny ?? marketResult?.median
  const suggestedPrice = marketResult?.suggested_price_cny ?? marketResult?.suggested

  const addressSummary = useMemo(() => {
    const name = String(selectedAddress.name ?? '')
    const city = String(selectedAddress.city ?? '')
    const district = String(selectedAddress.district ?? selectedAddress.area ?? '')
    return [city, district, name].filter(Boolean).join(' · ')
  }, [selectedAddress])

  return (
    <div className="space-y-5">
      <PageHeader
        title={editingCardId ? `编辑商品卡片 #${editingCardId}` : '发品与市场比价'}
        description="Step 1 市场中位数比价 → Step 2 编辑商品与实时合规扫描 → 保存卡片或立即上架"
        actions={
          <Button variant="outline" size="sm" onClick={() => navigate('/cards')}>
            返回卡片库
          </Button>
        }
      />

      <Tabs
        value={activeStep}
        onValueChange={(v) => setActiveStep(v as 'market' | 'editor')}
        className="space-y-5"
      >
        <TabsList>
          <TabsTrigger value="market" className="gap-1.5">
            <TrendingUp className="size-3.5" />
            1. 市场比价分析
          </TabsTrigger>
          <TabsTrigger value="editor" className="gap-1.5">
            <Sparkles className="size-3.5" />
            2. 商品编辑与合规扫描
          </TabsTrigger>
        </TabsList>

        {/* STEP 1: Market Price Search & Median Analyzer */}
        <TabsContent value="market" className="space-y-4">
          <Card>
            <CardHeader>
              <CardTitle className="text-base">闲鱼同行行情检索与中位数定锚</CardTitle>
              <CardDescription>
                输入商品关键词获取在售同行价格分布，自动计算市场中位数与建议定价。
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="flex flex-col gap-2.5 sm:flex-row">
                <div className="relative flex-1">
                  <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    value={marketKeyword}
                    onChange={(e) => setMarketKeyword(e.target.value)}
                    onKeyDown={(e) => e.key === 'Enter' && void handleMarketSearch()}
                    placeholder="例如：Cursor Pro 成品号 / Claude 独享 / 网易云黑胶年卡…"
                    className="pl-9"
                  />
                </div>
                <Button
                  disabled={marketSearching}
                  onClick={() => void handleMarketSearch()}
                >
                  <Search className="size-4" />
                  {marketSearching ? '检索中…' : '查询市场价'}
                </Button>
                <Button variant="outline" onClick={() => setActiveStep('editor')}>
                  跳过比价，直接编辑
                  <ArrowRight className="size-4" />
                </Button>
              </div>

              {marketResult && (
                <div className="space-y-4 pt-2">
                  <div className="grid gap-3 sm:grid-cols-3">
                    <div className="rounded-lg border bg-muted/30 p-3.5">
                      <div className="text-xs text-muted-foreground">检索样本数</div>
                      <div className="mt-1 text-2xl font-bold tabular-nums">
                        {marketResult.count}
                      </div>
                      {marketResult.note && (
                        <div className="mt-0.5 text-xs text-muted-foreground">
                          {marketResult.note}
                        </div>
                      )}
                    </div>
                    <div className="rounded-lg border bg-muted/30 p-3.5">
                      <div className="text-xs text-muted-foreground">市场中位价</div>
                      <div className="mt-1 flex items-center justify-between gap-2">
                        <span className="text-2xl font-bold tabular-nums">
                          {formatPrice(medianPrice)}
                        </span>
                        {medianPrice != null && (
                          <Button
                            size="sm"
                            variant="outline"
                            onClick={() => handleUseSuggestedPrice(medianPrice)}
                          >
                            采纳
                          </Button>
                        )}
                      </div>
                    </div>
                    <div className="rounded-lg border border-primary/30 bg-primary/5 p-3.5">
                      <div className="text-xs text-primary font-medium">建议定价</div>
                      <div className="mt-1 flex items-center justify-between gap-2">
                        <span className="text-2xl font-bold text-primary tabular-nums">
                          {formatPrice(suggestedPrice)}
                        </span>
                        {suggestedPrice != null && (
                          <Button
                            size="sm"
                            onClick={() => handleUseSuggestedPrice(suggestedPrice)}
                          >
                            采纳并去编辑
                          </Button>
                        )}
                      </div>
                    </div>
                  </div>

                  {marketResult.items.length > 0 && (
                    <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                      {marketResult.items.slice(0, 12).map((peer, idx) => {
                        const img = resolveMediaUrl(peer.main_image || peer.pic_url)
                        const p = peer.price_cny ?? peer.price
                        return (
                          <div
                            key={peer.item_id ?? idx}
                            className="flex gap-3 rounded-lg border bg-card p-2.5"
                          >
                            {img && (
                              <img
                                src={img}
                                alt={peer.title}
                                className="size-16 shrink-0 rounded-md object-cover bg-muted"
                                loading="lazy"
                              />
                            )}
                            <div className="min-w-0 flex-1 space-y-1">
                              <div className="line-clamp-2 text-xs font-medium">
                                {peer.title}
                              </div>
                              <div className="flex items-center justify-between text-xs">
                                <span className="font-bold text-primary tabular-nums">
                                  {formatPrice(p)}
                                </span>
                                <span className="text-muted-foreground">
                                  {peer.want_count ?? 0} 人想要
                                </span>
                              </div>
                              <div className="truncate text-[11px] text-muted-foreground">
                                {peer.seller_nick || peer.seller_name || '同行卖家'}
                                {peer.area ? ` · ${peer.area}` : ''}
                              </div>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>
              )}
            </CardContent>
          </Card>
        </TabsContent>

        {/* STEP 2: Listing/Card Editor + Live Compliance Scanner */}
        <TabsContent value="editor">
          <div className="grid gap-6 lg:grid-cols-3">
            {/* Left 2 cols: Main Form */}
            <div className="space-y-5 lg:col-span-2">
              <Card>
                <CardHeader className="pb-3">
                  <div className="flex items-center justify-between gap-2">
                    <div>
                      <CardTitle className="text-base">基础信息与文案</CardTitle>
                      <CardDescription>
                        输入标题和描述时，右侧合规引擎会实时扫描违禁词与搜索屏蔽词
                      </CardDescription>
                    </div>
                  </div>
                </CardHeader>
                <CardContent className="space-y-4">
                  <div className="grid gap-4 sm:grid-cols-2">
                    <div className="space-y-1.5">
                      <Label>发布账号 *</Label>
                      <Select value={accountId} onValueChange={setAccountId}>
                        <SelectTrigger>
                          <SelectValue placeholder="选择闲鱼账号" />
                        </SelectTrigger>
                        <SelectContent>
                          {accounts.map((acc) => (
                            <SelectItem key={acc.id} value={String(acc.id)}>
                              {acc.nickname || acc.account_id}
                              {acc.ws_connected ? ' (在线)' : ' (离线)'}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                    <div className="space-y-1.5">
                      <Label>绑定发货规则</Label>
                      <Select value={productId} onValueChange={setProductId}>
                        <SelectTrigger>
                          <SelectValue placeholder="可选：绑定自动发货规则" />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="none">暂不绑定</SelectItem>
                          {products.map((p) => (
                            <SelectItem key={p.id} value={String(p.id)}>
                              {p.name} ({p.sku_code})
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  </div>

                  {/* AI Copy Helper */}
                  <div className="flex flex-col gap-2 rounded-lg border bg-muted/30 p-3 sm:flex-row sm:items-center">
                    <Input
                      value={aiNotes}
                      onChange={(e) => setAiNotes(e.target.value)}
                      placeholder="AI 生成提示（可选，如：强调自动秒发、仅保首登）"
                      className="h-8 bg-background text-xs"
                    />
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="shrink-0"
                      disabled={generatingAi}
                      onClick={() => void handleGenerateAiCopy()}
                    >
                      <Wand2 className="size-3.5" />
                      {generatingAi ? 'AI 生成中…' : 'AI 一键写文案'}
                    </Button>
                  </div>

                  <div className="space-y-1.5">
                    <Label htmlFor="pub-title">商品标题 *</Label>
                    <Input
                      id="pub-title"
                      value={title}
                      onChange={(e) => setTitle(e.target.value)}
                      placeholder="建议 20-30 字，避免站外引流词与平台屏蔽词"
                    />
                  </div>

                  <div className="space-y-1.5">
                    <Label htmlFor="pub-desc">商品详情描述 *</Label>
                    <Textarea
                      id="pub-desc"
                      rows={6}
                      value={description}
                      onChange={(e) => setDescription(e.target.value)}
                      placeholder="说明交付方式（24h自动发货）、质保范围（如：账号类仅保首登）、注意事项…"
                    />
                  </div>

                  <div className="grid gap-4 sm:grid-cols-3">
                    <div className="space-y-1.5">
                      <Label htmlFor="pub-price">售价 (CNY) *</Label>
                      <Input
                        id="pub-price"
                        type="number"
                        step="0.01"
                        min="0"
                        value={priceCny}
                        onChange={(e) => setPriceCny(e.target.value)}
                        placeholder="0.00"
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label htmlFor="pub-qty">库存数量</Label>
                      <Input
                        id="pub-qty"
                        type="number"
                        min="1"
                        value={quantity}
                        onChange={(e) => setQuantity(e.target.value)}
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label>闲鱼类目</Label>
                      <Select value={categoryId} onValueChange={setCategoryId}>
                        <SelectTrigger>
                          <SelectValue placeholder="选择商品类目" />
                        </SelectTrigger>
                        <SelectContent>
                          {categories.map((cat) => (
                            <SelectItem key={cat.id} value={cat.id}>
                              {cat.group ? `${cat.group} / ` : ''}
                              {cat.name}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  </div>
                </CardContent>
              </Card>

              {/* Media Upload Card */}
              <Card>
                <CardHeader className="pb-3">
                  <CardTitle className="text-base">商品图片与视频</CardTitle>
                  <CardDescription>
                    支持上传多张 1:1 封面/详情图及 1 个 MP4 演示视频，点击缩略图可放大预览
                  </CardDescription>
                </CardHeader>
                <CardContent className="space-y-4">
                  <input
                    ref={fileInputRef}
                    type="file"
                    accept="image/*"
                    multiple
                    className="hidden"
                    onChange={(e) => void handleUploadFiles(e.target.files, 'image')}
                  />
                  <input
                    ref={videoInputRef}
                    type="file"
                    accept="video/mp4,video/*"
                    className="hidden"
                    onChange={(e) => void handleUploadFiles(e.target.files, 'video')}
                  />

                  <div className="grid grid-cols-3 gap-3 sm:grid-cols-5">
                    {imagePaths.map((path, idx) => (
                      <div
                        key={`${path}-${idx}`}
                        className="group relative aspect-square overflow-hidden rounded-lg border bg-muted"
                      >
                        <button
                          type="button"
                          className="size-full cursor-pointer"
                          onClick={() => setLightbox({ open: true, index: idx })}
                        >
                          <img
                            src={resolveMediaUrl(path)}
                            alt={`图片 ${idx + 1}`}
                            className="size-full object-cover"
                          />
                        </button>
                        {idx === 0 && (
                          <span className="pointer-events-none absolute top-1 left-1 rounded bg-primary px-1.5 py-0.5 text-[10px] font-medium text-primary-foreground">
                            封面
                          </span>
                        )}
                        <button
                          type="button"
                          aria-label="移除图片"
                          onClick={() =>
                            setImagePaths((prev) => prev.filter((_, i) => i !== idx))
                          }
                          className="absolute top-1 right-1 flex size-6 items-center justify-center rounded-full bg-black/65 text-white opacity-0 transition-opacity group-hover:opacity-100 cursor-pointer"
                        >
                          <Trash2 className="size-3" />
                        </button>
                      </div>
                    ))}

                    <button
                      type="button"
                      disabled={uploadingMedia}
                      onClick={() => fileInputRef.current?.click()}
                      className="flex aspect-square flex-col items-center justify-center gap-1.5 rounded-lg border border-dashed text-xs text-muted-foreground hover:border-primary hover:text-primary cursor-pointer transition-colors"
                    >
                      <ImagePlus className="size-5" />
                      <span>{uploadingMedia ? '上传中…' : '上传图片'}</span>
                    </button>
                  </div>

                  <Separator />

                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 text-xs text-muted-foreground">
                      <Film className="size-4" />
                      {videoPath ? (
                        <span className="font-mono text-foreground truncate max-w-[260px]">
                          已上传视频：{videoPath}
                        </span>
                      ) : (
                        <span>可选：上传 MP4 演示视频</span>
                      )}
                    </div>
                    <div className="flex items-center gap-2">
                      {videoPath && (
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          onClick={() => setVideoPath(null)}
                        >
                          移除视频
                        </Button>
                      )}
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        disabled={uploadingMedia}
                        onClick={() => videoInputRef.current?.click()}
                      >
                        <Film className="size-3.5" />
                        {videoPath ? '更换 MP4' : '上传 MP4'}
                      </Button>
                    </div>
                  </div>
                </CardContent>
              </Card>

              {/* Amap POI Address Search */}
              <Card>
                <CardHeader className="pb-3">
                  <CardTitle className="flex items-center gap-2 text-base">
                    <MapPin className="size-4 text-primary" />
                    发货地 / 高德 POI 地址
                  </CardTitle>
                </CardHeader>
                <CardContent className="space-y-3">
                  <div className="flex gap-2">
                    <Input
                      value={addrKeyword}
                      onChange={(e) => setAddrKeyword(e.target.value)}
                      onKeyDown={(e) => e.key === 'Enter' && void handleSearchAddress()}
                      placeholder="输入城市或地标关键词搜索高德 POI…"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      disabled={addrSearching}
                      onClick={() => void handleSearchAddress()}
                    >
                      {addrSearching ? '搜索中…' : '搜索 POI'}
                    </Button>
                  </div>
                  {addressSummary && (
                    <div className="flex items-center justify-between rounded-lg border bg-emerald-500/5 px-3 py-2 text-xs">
                      <span className="font-medium text-emerald-700 dark:text-emerald-300">
                        已选地址：{addressSummary}
                      </span>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-6 text-xs"
                        onClick={() => setSelectedAddress({})}
                      >
                        清除
                      </Button>
                    </div>
                  )}
                  {addrOptions.length > 0 && (
                    <div className="max-h-40 divide-y overflow-y-auto rounded-lg border">
                      {addrOptions.map((addr, i) => (
                        <button
                          key={`${addr.adcode}-${i}`}
                          type="button"
                          onClick={() => {
                            setSelectedAddress(addr as unknown as Record<string, unknown>)
                            setAddrOptions([])
                          }}
                          className="flex w-full items-center justify-between px-3 py-2 text-left text-xs hover:bg-muted cursor-pointer"
                        >
                          <div>
                            <div className="font-medium">{addr.name}</div>
                            <div className="text-muted-foreground">
                              {addr.prov} {addr.city} {addr.district || addr.area}
                            </div>
                          </div>
                          <Badge variant="outline">选择</Badge>
                        </button>
                      ))}
                    </div>
                  )}
                </CardContent>
              </Card>
            </div>

            {/* Right Column: Live Compliance Scanner & Action Panel */}
            <div className="space-y-5">
              <Card className="sticky top-4">
                <CardHeader className="pb-3">
                  <div className="flex items-center justify-between gap-2">
                    <CardTitle className="flex items-center gap-2 text-base">
                      {compliance?.safe ? (
                        <ShieldCheck className="size-4 text-emerald-500" />
                      ) : (
                        <ShieldAlert className="size-4 text-amber-500" />
                      )}
                      闲鱼实时合规扫描
                    </CardTitle>
                    <div className="flex items-center gap-1.5">
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-7 px-2 text-xs"
                        onClick={() => setInsightsOpen(true)}
                      >
                        <BookOpen className="size-3.5" />
                        词库与卡审洞察
                      </Button>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-7 px-2 text-xs"
                        disabled={scanning}
                        onClick={() => void runComplianceScan(title, description, false)}
                      >
                        {scanning ? '扫描中…' : '立即扫描'}
                      </Button>
                    </div>
                  </div>
                  <CardDescription>
                    实证合规引擎：ASCII 词边界 + DB 词库/白名单 + 真机搜索探针
                  </CardDescription>
                </CardHeader>
                <CardContent className="space-y-4">
                  {!compliance ? (
                    <div className="rounded-lg border border-dashed py-6 text-center text-xs text-muted-foreground">
                      输入商品标题或描述后自动执行合规扫描
                    </div>
                  ) : compliance.safe && compliance.hits.length === 0 ? (
                    <div className="flex items-center gap-2.5 rounded-lg border border-emerald-500/30 bg-emerald-500/5 p-3 text-xs text-emerald-700 dark:text-emerald-300">
                      <CheckCircle2 className="size-4 shrink-0" />
                      <div>
                        <div className="font-semibold">合规检测通过（评分 {compliance.score}）</div>
                        <div>未检出违禁词、引流词或搜索屏蔽词。</div>
                      </div>
                    </div>
                  ) : (
                    <div className="space-y-3">
                      <div className="flex items-center justify-between rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2">
                        <div className="flex items-center gap-2 text-xs font-medium">
                          <AlertTriangle className="size-4 text-amber-500" />
                          <span>
                            发现 {compliance.hits.length} 处风险 · 风险等级{' '}
                            {compliance.risk_level.toUpperCase()}
                          </span>
                        </div>
                        <Badge variant="outline" className="tabular-nums">
                          {compliance.score} 分
                        </Badge>
                      </div>

                      <div className="max-h-72 space-y-2 overflow-y-auto pr-1">
                        {compliance.hits.map((hit, idx) => {
                          const meta = getCategoryMeta(hit.category)
                          const evMeta = getEvidenceMeta(hit.evidence_source)
                          const displayWord = hit.matched_text || hit.word
                          return (
                            <div
                              key={`${hit.word}-${idx}`}
                              className="rounded-lg border bg-card p-2.5 space-y-1.5"
                            >
                              <div className="flex flex-wrap items-center justify-between gap-1.5">
                                <span className="font-mono text-xs font-semibold text-destructive">
                                  「{displayWord}」
                                </span>
                                <div className="flex items-center gap-1">
                                  <Badge variant={evMeta.variant} className="text-[10px] px-1.5 py-0">
                                    {evMeta.label}
                                  </Badge>
                                  <Badge variant={meta.variant} className="text-[10px] px-1.5 py-0">
                                    {meta.label}
                                  </Badge>
                                </div>
                              </div>
                              {(hit.reason || hit.suggestion) && (
                                <p className="text-[11px] leading-snug text-muted-foreground">
                                  {hit.reason || hit.suggestion}
                                </p>
                              )}
                              <div className="flex items-center justify-between gap-2 pt-0.5 text-xs">
                                <span className="text-muted-foreground truncate">
                                  替换为：
                                  <strong className="text-foreground">
                                    {hit.replacement ? `「${hit.replacement}」` : '直接删除'}
                                  </strong>
                                </span>
                                <div className="flex items-center gap-1 shrink-0">
                                  <Button
                                    type="button"
                                    size="sm"
                                    variant="ghost"
                                    className="h-6 px-1.5 text-[11px] text-muted-foreground hover:text-foreground"
                                    onClick={() => void handleWhitelistTerm(hit.word)}
                                  >
                                    加白名单
                                  </Button>
                                  <Button
                                    type="button"
                                    size="sm"
                                    variant="secondary"
                                    className="h-6 px-2 text-[11px]"
                                    onClick={() => applySingleReplacement(hit)}
                                  >
                                    {hit.replacement ? '一键替换' : '直接删除'}
                                  </Button>
                                </div>
                              </div>
                            </div>
                          )
                        })}
                      </div>

                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="w-full"
                        onClick={applyAllSanitized}
                      >
                        <Sparkles className="size-3.5" />
                        一键应用全部安全替换
                      </Button>
                    </div>
                  )}

                  <Separator />

                  {/* Live Goofish Keyword Search Visibility Probe */}
                  <div className="space-y-2">
                    <div className="flex items-center justify-between text-xs font-medium">
                      <span className="flex items-center gap-1.5">
                        <Radar className="size-3.5 text-primary" />
                        真机搜索探针
                      </span>
                      <span className="text-[11px] font-normal text-muted-foreground">
                        实测闲鱼搜索曝光/折叠
                      </span>
                    </div>
                    <div className="flex gap-1.5">
                      <Input
                        value={probeKeyword}
                        onChange={(e) => setProbeKeyword(e.target.value)}
                        onKeyDown={(e) => e.key === 'Enter' && void handleProbeKeyword()}
                        placeholder="输入关键词测是否被屏蔽…"
                        className="h-8 text-xs"
                      />
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="h-8 shrink-0 text-xs"
                        disabled={probing}
                        onClick={() => void handleProbeKeyword()}
                      >
                        {probing ? '探测中…' : '实测'}
                      </Button>
                    </div>

                    {probeResult && (
                      <div className="rounded-lg border bg-muted/30 p-2.5 space-y-2 text-xs">
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono font-semibold truncate">
                            {probeResult.keyword}
                          </span>
                          <Badge
                            variant={
                              probeResult.verdict === 'blocked'
                                ? 'destructive'
                                : probeResult.verdict === 'shadow_filtered'
                                  ? 'warning'
                                  : 'success'
                            }
                            className="text-[10px]"
                          >
                            {probeResult.verdict === 'blocked'
                              ? '0结果屏蔽'
                              : probeResult.verdict === 'shadow_filtered'
                                ? '仅剩实体书折叠'
                                : '正常曝光'}
                          </Badge>
                        </div>
                        <p className="text-[11px] text-muted-foreground">{probeResult.message}</p>
                        {probeResult.sample_titles.length > 0 && (
                          <ul className="space-y-0.5 text-[11px] text-muted-foreground list-disc pl-4">
                            {probeResult.sample_titles.slice(0, 5).map((st, i) => (
                              <li key={i} className="truncate">
                                {st}
                              </li>
                            ))}
                          </ul>
                        )}
                        {(probeResult.verdict === 'blocked' ||
                          probeResult.verdict === 'shadow_filtered') && (
                          <Button
                            type="button"
                            size="sm"
                            variant={probeResult.already_in_rules ? 'ghost' : 'secondary'}
                            className="h-7 w-full text-[11px]"
                            disabled={probeResult.already_in_rules}
                            onClick={() =>
                              void handleAddRuleTerm(probeResult.keyword, {
                                category: 'ai_search_blocked',
                                replacement: '',
                                reason: probeResult.message,
                                evidence_source: 'search_verified',
                              })
                            }
                          >
                            <ShieldPlus className="size-3.5" />
                            {probeResult.already_in_rules ? '已在屏蔽词库中' : '加入屏蔽词库'}
                          </Button>
                        )}
                      </div>
                    )}
                  </div>

                  <Separator />

                  {/* Save / Publish Action Buttons */}
                  <div className="space-y-2">
                    <Button
                      type="button"
                      variant="outline"
                      className="w-full"
                      disabled={saving}
                      onClick={() => void handleSaveCard()}
                    >
                      <Save className="size-4" />
                      {editingCardId ? '保存卡片修改' : '保存为商品卡片'}
                    </Button>
                    <Button
                      type="button"
                      variant="secondary"
                      className="w-full"
                      disabled={saving}
                      onClick={() => void handleSaveAndPublish(true)}
                    >
                      试运行发布预览 (Dry-Run)
                    </Button>
                    <Button
                      type="button"
                      className="w-full"
                      disabled={saving}
                      onClick={() => void handleSaveAndPublish(false)}
                    >
                      <Rocket className="size-4" />
                      {saving ? '处理中…' : '保存并立即上架'}
                    </Button>
                  </div>

                  {publishPreview && (
                    <div
                      className={cn(
                        'rounded-lg border p-3 text-xs space-y-1.5',
                        publishPreview.ok
                          ? 'border-emerald-500/30 bg-emerald-500/5'
                          : 'border-destructive/30 bg-destructive/5'
                      )}
                    >
                      <div className="flex items-center justify-between font-semibold">
                        <span>{publishPreview.dry_run ? '试运行预览结果' : '上架结果'}</span>
                        <Badge variant={publishPreview.ok ? 'success' : 'destructive'}>
                          {publishPreview.status || (publishPreview.ok ? 'OK' : 'ERROR')}
                        </Badge>
                      </div>
                      <p className="text-muted-foreground">{publishPreview.message}</p>
                      {publishPreview.platform_item_id && (
                        <div className="font-mono text-[11px]">
                          闲鱼商品 ID：{publishPreview.platform_item_id}
                        </div>
                      )}
                    </div>
                  )}
                </CardContent>
              </Card>
            </div>
          </div>
        </TabsContent>
      </Tabs>

      <Dialog open={insightsOpen} onOpenChange={setInsightsOpen}>
        <DialogContent className="max-w-3xl max-h-[85vh] overflow-hidden flex flex-col">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <BookOpen className="size-4 text-primary" />
              合规词库与店内卡审洞察
            </DialogTitle>
            <DialogDescription>
              基于本机商品在售 vs 审核中实证对比反推卡审词，并管理持久化屏蔽词库与白名单。
            </DialogDescription>
          </DialogHeader>

          <Tabs
            value={insightsTab}
            onValueChange={(v) => setInsightsTab(v as 'audit' | 'rules')}
            className="flex-1 min-h-0 flex flex-col space-y-3"
          >
            <div className="flex items-center justify-between gap-2">
              <TabsList>
                <TabsTrigger value="audit">店内卡审反推</TabsTrigger>
                <TabsTrigger value="rules">
                  规则与白名单 ({complianceRulesQuery.data?.length ?? 0})
                </TabsTrigger>
              </TabsList>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 text-xs"
                onClick={() => {
                  void auditInsightsQuery.refetch()
                  void complianceRulesQuery.refetch()
                }}
              >
                <RefreshCw className="size-3.5" />
                刷新
              </Button>
            </div>

            <TabsContent value="audit" className="flex-1 min-h-0 overflow-y-auto space-y-4 pr-1">
              {auditInsightsQuery.isLoading ? (
                <div className="py-10 text-center text-xs text-muted-foreground">
                  正在分析店内在售与审核中商品…
                </div>
              ) : auditInsightsQuery.data ? (
                <>
                  <div className="grid grid-cols-3 gap-3">
                    <div className="rounded-lg border bg-emerald-500/5 p-3">
                      <div className="text-[11px] text-muted-foreground">在售商品 (online)</div>
                      <div className="mt-1 text-xl font-bold text-emerald-600 tabular-nums">
                        {auditInsightsQuery.data.online_count}
                      </div>
                    </div>
                    <div className="rounded-lg border bg-amber-500/5 p-3">
                      <div className="text-[11px] text-muted-foreground">审核中 (auditing)</div>
                      <div className="mt-1 text-xl font-bold text-amber-600 tabular-nums">
                        {auditInsightsQuery.data.auditing_count}
                      </div>
                    </div>
                    <div className="rounded-lg border bg-muted/30 p-3">
                      <div className="text-[11px] text-muted-foreground">已下架 (offline)</div>
                      <div className="mt-1 text-xl font-bold tabular-nums">
                        {auditInsightsQuery.data.offline_count}
                      </div>
                    </div>
                  </div>

                  {/* Diagnosed Auditing/Offline Items */}
                  <div className="space-y-2">
                    <div className="text-xs font-semibold">
                      审核中 / 命中规则商品诊断 ({auditInsightsQuery.data.diagnosed_items.length})
                    </div>
                    {auditInsightsQuery.data.diagnosed_items.length === 0 ? (
                      <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                        当前无审核中或命中规则的商品
                      </div>
                    ) : (
                      <div className="space-y-2">
                        {auditInsightsQuery.data.diagnosed_items.map((item) => (
                          <div
                            key={`${item.account_id}-${item.item_id}`}
                            className="rounded-lg border p-2.5 space-y-1.5 text-xs"
                          >
                            <div className="flex items-center justify-between gap-2">
                              <span className="font-medium truncate">{item.title}</span>
                              <div className="flex items-center gap-1.5 shrink-0">
                                <Badge
                                  variant={item.status === 'auditing' ? 'warning' : 'secondary'}
                                  className="text-[10px]"
                                >
                                  {item.status === 'auditing' ? '审核中' : '已下架'}
                                </Badge>
                                <Badge variant="outline" className="text-[10px] tabular-nums">
                                  {item.score} 分
                                </Badge>
                              </div>
                            </div>
                            {item.hits.length > 0 ? (
                              <div className="flex flex-wrap gap-1">
                                {item.hits.map((h, i) => (
                                  <Badge key={i} variant="destructive" className="text-[10px]">
                                    {h.term || h.word} → {h.replacement || '删除'}
                                  </Badge>
                                ))}
                              </div>
                            ) : (
                              <div className="text-[11px] text-muted-foreground">
                                未命中现有词库，建议结合下方候选词排查。
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  {/* Candidate Auditing-Only Terms */}
                  <div className="space-y-2">
                    <div className="text-xs font-semibold">
                      仅在「审核中」出现的新候选词（在售=0） (
                      {auditInsightsQuery.data.candidate_terms.length})
                    </div>
                    {auditInsightsQuery.data.candidate_terms.length === 0 ? (
                      <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                        暂无新增候选卡审词（请先同步商品列表获取审核中样本）
                      </div>
                    ) : (
                      <div className="space-y-2">
                        {auditInsightsQuery.data.candidate_terms.map((cand) => (
                          <div
                            key={cand.term}
                            className="flex flex-col gap-2 rounded-lg border p-2.5 sm:flex-row sm:items-center sm:justify-between"
                          >
                            <div className="min-w-0 space-y-0.5">
                              <div className="flex items-center gap-2">
                                <span className="font-mono text-xs font-semibold">
                                  {cand.term}
                                </span>
                                <Badge variant="warning" className="text-[10px]">
                                  审核中 {cand.auditing_count} 次 · 在售 0
                                </Badge>
                              </div>
                              {cand.sample_titles.length > 0 && (
                                <div className="truncate text-[11px] text-muted-foreground">
                                  样例：{cand.sample_titles.join(' / ')}
                                </div>
                              )}
                            </div>
                            <div className="flex items-center gap-1.5 shrink-0">
                              <Button
                                type="button"
                                size="sm"
                                variant="secondary"
                                className="h-7 px-2 text-[11px]"
                                onClick={() =>
                                  void handleAddRuleTerm(cand.term, {
                                    category: 'exaggeration',
                                    replacement: '',
                                    reason: `店内卡审反推（审核中出现 ${cand.auditing_count} 次，在售 0 次）`,
                                    evidence_source: 'audit_learned',
                                  })
                                }
                              >
                                加入词库
                              </Button>
                              <Button
                                type="button"
                                size="sm"
                                variant="ghost"
                                className="h-7 px-2 text-[11px]"
                                onClick={() =>
                                  void handleWhitelistTerm(cand.term, '卡审反推确认误报加白')
                                }
                              >
                                加白名单
                              </Button>
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                </>
              ) : null}
            </TabsContent>

            <TabsContent value="rules" className="flex-1 min-h-0 flex flex-col space-y-3">
              {/* Inline Add Form */}
              <div className="rounded-lg border bg-muted/30 p-3 space-y-2">
                <div className="grid gap-2 sm:grid-cols-4">
                  <Select
                    value={newRuleMode}
                    onValueChange={(v) => setNewRuleMode(v as 'rule' | 'whitelist')}
                  >
                    <SelectTrigger className="h-8 text-xs bg-background">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="rule">屏蔽词规则</SelectItem>
                      <SelectItem value="whitelist">白名单短语</SelectItem>
                    </SelectContent>
                  </Select>
                  <Input
                    value={newRuleTerm}
                    onChange={(e) => setNewRuleTerm(e.target.value)}
                    placeholder="词条（如 Perplexity / 成品号）"
                    className="h-8 text-xs bg-background sm:col-span-2"
                  />
                  {newRuleMode === 'rule' ? (
                    <Select value={newRuleCategory} onValueChange={setNewRuleCategory}>
                      <SelectTrigger className="h-8 text-xs bg-background">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="ai_search_blocked">AI/搜索屏蔽词</SelectItem>
                        <SelectItem value="exaggeration">极限/卡审词</SelectItem>
                        <SelectItem value="traffic_diversion">站外引流</SelectItem>
                        <SelectItem value="redline">红线违禁</SelectItem>
                      </SelectContent>
                    </Select>
                  ) : (
                    <Button
                      type="button"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={savingRule}
                      onClick={() => void handleCreateCustomRule()}
                    >
                      <Plus className="size-3.5" />
                      添加白名单
                    </Button>
                  )}
                </div>
                {newRuleMode === 'rule' && (
                  <div className="grid gap-2 sm:grid-cols-4">
                    <Input
                      value={newRuleReplacement}
                      onChange={(e) => setNewRuleReplacement(e.target.value)}
                      placeholder="干净替换词（留空=直接删除）"
                      className="h-8 text-xs bg-background"
                    />
                    <Input
                      value={newRuleReason}
                      onChange={(e) => setNewRuleReason(e.target.value)}
                      placeholder="原因说明（可选）"
                      className="h-8 text-xs bg-background sm:col-span-2"
                    />
                    <Button
                      type="button"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={savingRule}
                      onClick={() => void handleCreateCustomRule()}
                    >
                      <Plus className="size-3.5" />
                      添加规则
                    </Button>
                  </div>
                )}
              </div>

              {/* Search & Filter */}
              <div className="flex items-center gap-2">
                <Input
                  value={ruleSearch}
                  onChange={(e) => setRuleSearch(e.target.value)}
                  placeholder="搜索词条、替换词或原因…"
                  className="h-8 text-xs flex-1"
                />
                <Select
                  value={ruleModeFilter}
                  onValueChange={(v) => setRuleModeFilter(v as 'all' | 'rule' | 'whitelist')}
                >
                  <SelectTrigger className="h-8 w-28 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部</SelectItem>
                    <SelectItem value="rule">屏蔽词</SelectItem>
                    <SelectItem value="whitelist">白名单</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              {/* Rules List */}
              <div className="flex-1 min-h-0 overflow-y-auto space-y-1.5 pr-1">
                {filteredRules.map((rule) => {
                  const evMeta = getEvidenceMeta(rule.evidence_source)
                  const catMeta = getCategoryMeta(rule.category)
                  return (
                    <div
                      key={rule.id}
                      className="flex items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                    >
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-mono font-semibold">{rule.term}</span>
                          {rule.mode === 'whitelist' ? (
                            <Badge variant="success" className="text-[10px]">
                              白名单
                            </Badge>
                          ) : (
                            <>
                              <Badge variant={evMeta.variant} className="text-[10px]">
                                {evMeta.label}
                              </Badge>
                              <Badge variant={catMeta.variant} className="text-[10px]">
                                {catMeta.label}
                              </Badge>
                              <span className="text-[11px] text-muted-foreground">
                                → {rule.replacement || '直接删除'}
                              </span>
                            </>
                          )}
                        </div>
                        {rule.reason && (
                          <div className="truncate text-[11px] text-muted-foreground">
                            {rule.reason}
                          </div>
                        )}
                      </div>
                      <div className="flex items-center gap-2 shrink-0">
                        <Switch
                          checked={rule.enabled}
                          onCheckedChange={(checked) => void handleToggleRule(rule, checked)}
                        />
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          className="h-7 w-7 p-0 text-muted-foreground hover:text-destructive"
                          onClick={() => void handleDeleteRule(rule)}
                        >
                          <Trash2 className="size-3.5" />
                        </Button>
                      </div>
                    </div>
                  )
                })}
                {filteredRules.length === 0 && (
                  <div className="py-8 text-center text-xs text-muted-foreground">
                    未找到匹配的规则或白名单
                  </div>
                )}
              </div>
            </TabsContent>
          </Tabs>
        </DialogContent>
      </Dialog>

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
