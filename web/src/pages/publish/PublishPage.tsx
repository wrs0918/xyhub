import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  BookOpen,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Film,
  ImagePlus,
  Loader2,
  MapPin,
  Plus,
  Radar,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  ShieldPlus,
  Trash2,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type {
  ComplianceHit,
  ComplianceRule,
  ComplianceScanResult,
  DeliveryMode,
  KeywordProbeResult,
  ListingInputPayload,
  ListingPublishResponse,
  MarketSearchResponse,
  XianyuAddress,
} from '@/types/index'
import { CopyableText } from '@/components/common/CopyableText'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { StatusBadge } from '@/components/common/StatusBadge'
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
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'

const COMPLIANCE_CATEGORY_META: Record<
  string,
  { label: string; variant: 'destructive' | 'warning' | 'info' | 'secondary' }
> = {
  redline: { label: '闲鱼违禁词', variant: 'destructive' },
  traffic_diversion: { label: '站外引流词', variant: 'destructive' },
  exaggeration: { label: '夸大敏感词', variant: 'warning' },
  ai_search_blocked: { label: '搜索屏蔽词', variant: 'info' },
}

const DELIVERY_MODE_LABEL: Record<DeliveryMode | string, string> = {
  text: '固定内容',
  stock: '卡密库存',
  supplier: '货源代发',
  webhook: 'Webhook',
}

const BEGINNER_DESC_TEMPLATE = `【发货方式】拍下付款后 24 小时系统全自动秒发，无需询问在线状态，直接拍下即可。
【商品说明】正版可用，附完整图文使用步骤，快速上手。
【售后保障】虚拟数字商品发货后不支持无理由退款；使用中遇到问题可随时留言处理。`

function runeLength(str: string): number {
  return Array.from(str).length
}

function getCategoryMeta(cat: string) {
  const key = cat.toLowerCase()
  return (
    COMPLIANCE_CATEGORY_META[key] ?? {
      label: cat || '敏感词提醒',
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
      return { label: '搜索屏蔽', variant: 'info' }
    case 'audit_learned':
      return { label: '易卡审词', variant: 'warning' }
    default:
      return { label: '自定义', variant: 'secondary' }
  }
}

export function PublishPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [searchParams] = useSearchParams()
  const cardIdParam = searchParams.get('cardId')
  const editingCardId = cardIdParam ? Number(cardIdParam) : null

  // Inline collapsible optional helpers
  const [probeOpen, setProbeOpen] = useState(false)
  const [extraMediaOpen, setExtraMediaOpen] = useState(false)
  const [aiPromptOpen, setAiPromptOpen] = useState(false)

  // Peer Market Search
  const [marketKeyword, setMarketKeyword] = useState('')
  const [marketSearching, setMarketSearching] = useState(false)
  const [marketResult, setMarketResult] = useState<MarketSearchResponse | null>(null)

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
  const [activeDraftId, setActiveDraftId] = useState<number | null>(editingCardId)
  const [editingIsPreset, setEditingIsPreset] = useState<boolean>(false)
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
  const selectedAccount = accounts.find((a) => String(a.id) === accountId)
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
            res.safe ? '合规检测通过，未发现违禁词' : `发现 ${res.hits.length} 处敏感词，建议一键替换`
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
  ) => {
    const clean = term.trim()
    if (!clean) return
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
        if (probeResult && probeResult.keyword.toLowerCase() === clean.toLowerCase()) {
          setProbeResult({ ...probeResult, already_in_rules: true })
        }
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        void queryClient.invalidateQueries({ queryKey: ['compliance-audit-insights'] })
        void runComplianceScan(title, description, true)
      } catch (err) {
        toast.error(errorMessage(err, '加入屏蔽词库失败'))
      }
    })
  }

  const handleProbeKeyword = async () => {
    if (probing || isLocked('publish:probe')) return
    const kw = probeKeyword.trim()
    if (!kw) {
      toast.warning('请输入要探测的关键词')
      return
    }
    await runLocked('publish:probe', async () => {
      setProbing(true)
      try {
        const res = await apiClient.probeComplianceKeyword({
          keyword: kw,
          account_id: accountId ? Number(accountId) : undefined,
        })
        setProbeResult(res)
      } catch (err) {
        toast.error(errorMessage(err, '搜索探针检测失败'))
      } finally {
        setProbing(false)
      }
    })
  }

  const handleCreateCustomRule = async () => {
    if (savingRule || isLocked('comp:create')) return
    if (!newRuleTerm.trim()) {
      toast.warning('请输入词条内容')
      return
    }
    await runLocked('comp:create', async () => {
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
    })
  }

  const handleToggleRule = async (rule: ComplianceRule, enabled: boolean) => {
    await runLocked(`comp:toggle:${rule.id}`, async () => {
      try {
        await apiClient.patchComplianceRule(rule.id, { enabled })
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        void runComplianceScan(title, description, true)
      } catch (err) {
        toast.error(errorMessage(err, '更新规则状态失败'))
      }
    })
  }

  const handleDeleteRule = async (rule: ComplianceRule) => {
    await runLocked(`comp:del:${rule.id}`, async () => {
      try {
        await apiClient.deleteComplianceRule(rule.id)
        toast.success(`已删除「${rule.term}」`)
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        void runComplianceScan(title, description, true)
      } catch (err) {
        toast.error(errorMessage(err, '删除规则失败'))
      }
    })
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
    if (marketSearching || isLocked('publish:market')) return
    const kw = (marketKeyword || title).trim()
    if (!kw) {
      toast.warning('请先输入要查询的关键词')
      return
    }
    if (!marketKeyword.trim()) setMarketKeyword(kw)
    await runLocked('publish:market', async () => {
      setMarketSearching(true)
      try {
        const res = await apiClient.searchMarket(
          kw,
          accountId ? Number(accountId) : undefined
        )
        setMarketResult(res)
      } catch (err) {
        toast.error(errorMessage(err, '同行价格查询失败'))
      } finally {
        setMarketSearching(false)
      }
    })
  }

  const handleUseSuggestedPrice = (val: number | null | undefined) => {
    if (val === null || val === undefined) return
    setPriceCny(String(val))
    toast.success(`已填入售价 ${formatPrice(val)}`)
  }

  const handleGenerateAiCopy = async () => {
    if (generatingAi || isLocked('publish:ai')) return
    const kw = (title || aiNotes || marketKeyword).trim()
    if (!kw) {
      setAiPromptOpen(true)
      toast.warning('请先输入商品标题草稿或卖点关键词，再点击 AI 润色标题')
      return
    }
    await runLocked('publish:ai', async () => {
      setGeneratingAi(true)
      try {
        const res = await apiClient.generateAiCopy({
          keyword: kw,
          notes: aiNotes.trim() || undefined,
          price_cny: priceCny ? Number(priceCny) : undefined,
        })
        if (res.title) setTitle(res.title)
        if (res.description) setDescription(res.description)
        toast.success('已生成标题与商品描述')
      } catch (err) {
        toast.error(errorMessage(err, 'AI 润色失败，可点击「套用标准模板」填入描述'))
      } finally {
        setGeneratingAi(false)
      }
    })
  }

  const handleSearchAddress = async () => {
    if (addrSearching || isLocked('publish:addr')) return
    if (!addrKeyword.trim()) return
    await runLocked('publish:addr', async () => {
      setAddrSearching(true)
      try {
        const res = await apiClient.searchAddresses(
          addrKeyword.trim(),
          accountId ? Number(accountId) : undefined
        )
        setAddrOptions(res)
        if (res.length === 0) toast.info('未找到匹配的城市或地址')
      } catch (err) {
        toast.error(errorMessage(err, '地址搜索失败'))
      } finally {
        setAddrSearching(false)
      }
    })
  }

  const handleUploadFiles = async (files: FileList | null, kind: 'image' | 'video') => {
    if (!files || files.length === 0) return
    const selectedFiles = Array.from(files)
    await runLocked('publish:upload', async () => {
      setUploadingMedia(true)
      try {
        for (const file of selectedFiles) {
          const res = await apiClient.uploadMedia(file)
          if (kind === 'video' || res.media_type === 'video') {
            setVideoPath(res.path || res.url)
          } else {
            setImagePaths((prev) => [...prev, res.path || res.url])
          }
        }
        toast.success(kind === 'video' ? '视频上传成功' : `已上传 ${selectedFiles.length} 张商品图片`)
      } catch (err) {
        toast.error(errorMessage(err, '文件上传失败'))
      } finally {
        setUploadingMedia(false)
        if (fileInputRef.current) fileInputRef.current.value = ''
        if (videoInputRef.current) videoInputRef.current.value = ''
      }
    })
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

  const medianPrice = marketResult?.median_price_cny ?? marketResult?.median
  const suggestedPrice = marketResult?.suggested_price_cny ?? marketResult?.suggested
  const titleRunes = runeLength(title)
  const isSubmitting = saving || isLocked('publish:submit')

  const addressSummary = useMemo(() => {
    const name = String(selectedAddress.name ?? '')
    const city = String(selectedAddress.city ?? '')
    const district = String(selectedAddress.district ?? selectedAddress.area ?? '')
    return [city, district, name].filter(Boolean).join(' · ')
  }, [selectedAddress])

  const complianceScore = useMemo(() => {
    if (!compliance) return null
    if (typeof (compliance as ComplianceScanResult & { score?: number }).score === 'number') {
      return (compliance as ComplianceScanResult & { score: number }).score
    }
    if (compliance.safe && compliance.hits.length === 0) return 100
    return Math.max(0, 100 - compliance.hits.length * 15)
  }, [compliance])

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
        {/* LEFT 7 COLS: Cohesive Form Card */}
        <div className="lg:col-span-7 space-y-4 min-w-0">
          <div className="rounded-lg border bg-card divide-y divide-border/70">
            {/* Section 1: Account & Auto-Delivery Rule */}
            <div className="p-4 sm:p-5 space-y-3">
              {accounts.length === 0 ? (
                <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-dashed bg-muted/25 px-4 py-3 text-xs">
                  <span className="text-muted-foreground">
                    尚未绑定闲鱼账号，扫码连接后即可发布商品。
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    className="h-8 text-xs"
                    onClick={() => navigate('/accounts')}
                  >
                    添加闲鱼账号
                  </Button>
                </div>
              ) : (
                <div className="grid gap-4 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="pub-account" className="text-xs font-medium">
                      发布闲鱼账号 *
                    </Label>
                    <Select value={accountId} onValueChange={setAccountId}>
                      <SelectTrigger id="pub-account" className="h-9 text-xs">
                        <SelectValue placeholder="选择发布账号" />
                      </SelectTrigger>
                      <SelectContent>
                        {accounts.map((acc) => (
                          <SelectItem key={acc.id} value={String(acc.id)}>
                            {acc.nickname || acc.account_id}
                            {acc.ws_connected && acc.enabled ? '（在线）' : '（离线）'}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>

                  <div className="min-w-0 space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <Label htmlFor="pub-delivery-rule" className="text-xs font-medium">
                        自动发货规则
                      </Label>
                      <button
                        type="button"
                        onClick={() => navigate('/delivery/rules')}
                        className="text-[11px] text-muted-foreground hover:text-foreground underline-offset-4 hover:underline cursor-pointer"
                      >
                        管理规则
                      </button>
                    </div>
                    <Select value={productId} onValueChange={setProductId}>
                      <SelectTrigger id="pub-delivery-rule" className="h-9 text-xs">
                        <SelectValue placeholder="选择发货规则" />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="none">暂不绑定（手动发货）</SelectItem>
                        {products.map((p) => (
                          <SelectItem key={p.id} value={String(p.id)}>
                            {p.name}（{DELIVERY_MODE_LABEL[p.delivery_mode] ?? p.delivery_mode}）
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                </div>
              )}
            </div>

            {/* Section 2: Title & Description */}
            <div className="p-4 sm:p-5 space-y-4">
              <div className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Label htmlFor="pub-title" className="text-xs font-medium">
                    商品标题 *
                  </Label>
                  <div className="flex items-center gap-2">
                    <span
                      className={cn(
                        'text-xs font-mono tabular-nums',
                        titleRunes > 30
                          ? 'text-destructive font-semibold'
                          : 'text-muted-foreground'
                      )}
                    >
                      {titleRunes}/30
                    </span>
                    <button
                      type="button"
                      onClick={() => setAiPromptOpen((v) => !v)}
                      className="text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                    >
                      {aiPromptOpen ? '收起卖点' : '补充卖点'}
                    </button>
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      className="h-7 px-2.5 text-xs font-medium"
                      disabled={generatingAi || isLocked('publish:ai')}
                      onClick={() => void handleGenerateAiCopy()}
                    >
                      {generatingAi ? (
                        <Loader2 className="size-3 animate-spin" />
                      ) : (
                        <Wand2 className="size-3" />
                      )}
                      {generatingAi ? '润色中…' : 'AI 润色标题'}
                    </Button>
                  </div>
                </div>
                <Input
                  id="pub-title"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="输入核心商品名与发货方式，如：PS零基础修图视频教程 24小时自动秒发"
                  className="h-10 text-sm"
                />
                {aiPromptOpen && (
                  <div className="flex gap-2 pt-1">
                    <Input
                      aria-label="补充 AI 卖点说明"
                      value={aiNotes}
                      onChange={(e) => setAiNotes(e.target.value)}
                      onKeyDown={(e) => e.key === 'Enter' && void handleGenerateAiCopy()}
                      placeholder="补充商品卖点供 AI 生成标题与描述（例如：百度网盘秒发、附安装包与答疑）…"
                      className="h-8 text-xs"
                    />
                  </div>
                )}
              </div>

              <div className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Label htmlFor="pub-desc" className="text-xs font-medium">
                    商品描述
                  </Label>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                    onClick={() => {
                      setDescription((prev) =>
                        prev.trim()
                          ? `${prev.trim()}\n\n${BEGINNER_DESC_TEMPLATE}`
                          : BEGINNER_DESC_TEMPLATE
                      )
                      toast.success('已填入标准商品描述模板')
                    }}
                  >
                    套用标准模板
                  </Button>
                </div>
                <Textarea
                  id="pub-desc"
                  rows={6}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="说明交付内容、自动发货时效与虚拟商品售后须知…"
                  className="text-sm leading-relaxed"
                />
              </div>
            </div>

            {/* Section 3: Images */}
            <div className="p-4 sm:p-5 space-y-2.5">
              <div className="flex items-center justify-between">
                <Label className="text-xs font-medium">
                  商品图片（首张作为列表封面）
                </Label>
                <span className="text-xs text-muted-foreground tabular-nums">
                  已传 {imagePaths.length} 张
                </span>
              </div>

              <input
                ref={fileInputRef}
                type="file"
                aria-label="上传商品图片"
                accept="image/*"
                multiple
                className="hidden"
                onChange={(e) => void handleUploadFiles(e.target.files, 'image')}
              />
              <input
                ref={videoInputRef}
                type="file"
                aria-label="上传商品视频"
                accept="video/mp4,video/*"
                className="hidden"
                onChange={(e) => void handleUploadFiles(e.target.files, 'video')}
              />

              <div className="grid grid-cols-3 gap-2.5 sm:grid-cols-5">
                {imagePaths.map((path, idx) => (
                  <div
                    key={`${path}-${idx}`}
                    className="relative aspect-square overflow-hidden rounded-lg border bg-muted"
                  >
                    <button
                      type="button"
                      aria-label={`预览第 ${idx + 1} 张图片`}
                      className="size-full cursor-pointer"
                      onClick={() => setLightbox({ open: true, index: idx })}
                    >
                      <img
                        src={resolveMediaUrl(path)}
                        alt={`商品图片 ${idx + 1}`}
                        className="size-full object-cover"
                      />
                    </button>
                    {idx === 0 && (
                      <span className="pointer-events-none absolute top-1.5 left-1.5 rounded bg-primary px-1.5 py-0.5 text-[10px] font-medium text-primary-foreground">
                        主图
                      </span>
                    )}
                    <button
                      type="button"
                      aria-label={`删除第 ${idx + 1} 张图片`}
                      onClick={() =>
                        setImagePaths((prev) => prev.filter((_, i) => i !== idx))
                      }
                      className="absolute top-1.5 right-1.5 flex size-6 items-center justify-center rounded-md bg-black/70 text-white hover:bg-destructive cursor-pointer"
                    >
                      <Trash2 className="size-3" />
                    </button>
                  </div>
                ))}

                <button
                  type="button"
                  disabled={uploadingMedia}
                  onClick={() => fileInputRef.current?.click()}
                  className="flex aspect-square min-h-20 flex-col items-center justify-center gap-1.5 rounded-lg border border-dashed bg-muted/15 text-xs text-muted-foreground hover:border-primary/45 hover:text-primary cursor-pointer transition-colors"
                >
                  <ImagePlus className="size-5" />
                  <span>{uploadingMedia ? '上传中…' : '上传图片'}</span>
                </button>
              </div>
            </div>

            {/* Section 4: Price & Region + Optional Fields */}
            <div className="p-4 sm:p-5 space-y-4">
              <div className="grid gap-4 sm:grid-cols-2">
                <div className="min-w-0 space-y-1.5">
                  <Label htmlFor="pub-price" className="text-xs font-medium">
                    售价 (¥) *
                  </Label>
                  <Input
                    id="pub-price"
                    type="number"
                    step="0.01"
                    min="0.01"
                    value={priceCny}
                    onChange={(e) => setPriceCny(e.target.value)}
                    placeholder="9.90"
                    className="h-9 font-semibold tabular-nums"
                  />
                </div>

                <div className="min-w-0 space-y-1.5">
                  <Label htmlFor="pub-addr-kw" className="flex items-center gap-1 text-xs font-medium">
                    <MapPin className="size-3.5 text-muted-foreground" />
                    发货城市 / 地区（选填）
                  </Label>
                  <div className="flex gap-1.5">
                    <Input
                      id="pub-addr-kw"
                      value={addrKeyword}
                      onChange={(e) => setAddrKeyword(e.target.value)}
                      onKeyDown={(e) => e.key === 'Enter' && void handleSearchAddress()}
                      placeholder="如：杭州西湖 / 深圳南山"
                      className="h-9 text-xs"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-9 px-3 text-xs shrink-0"
                      disabled={addrSearching}
                      onClick={() => void handleSearchAddress()}
                    >
                      {addrSearching ? '查询…' : '定位'}
                    </Button>
                  </div>
                </div>
              </div>

              {addressSummary && (
                <div className="flex items-center justify-between rounded-md border bg-muted/30 px-3 py-1.5 text-xs">
                  <span className="text-foreground">已选地区：{addressSummary}</span>
                  <button
                    type="button"
                    onClick={() => setSelectedAddress({})}
                    className="text-muted-foreground hover:text-foreground cursor-pointer"
                  >
                    清除
                  </button>
                </div>
              )}

              {addrOptions.length > 0 && (
                <div className="max-h-36 divide-y overflow-y-auto rounded-md border bg-background">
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
                      <span className="text-muted-foreground">选择</span>
                    </button>
                  ))}
                </div>
              )}

              {/* Quiet Collapsible Optional Fields */}
              <div className="rounded-md border bg-muted/15">
                <button
                  type="button"
                  aria-expanded={extraMediaOpen}
                  onClick={() => setExtraMediaOpen((v) => !v)}
                  className="flex h-9 w-full items-center justify-between px-3 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  <span>更多选填项（库存数量 / 商品类目 / 演示视频）</span>
                  {extraMediaOpen ? (
                    <ChevronDown className="size-3.5" />
                  ) : (
                    <ChevronRight className="size-3.5" />
                  )}
                </button>

                {extraMediaOpen && (
                  <div className="space-y-3 border-t p-3.5">
                    <div className="grid gap-3 sm:grid-cols-2">
                      <div className="min-w-0 space-y-1.5">
                        <Label htmlFor="pub-qty" className="text-xs">
                          库存数量
                        </Label>
                        <Input
                          id="pub-qty"
                          type="number"
                          min="1"
                          value={quantity}
                          onChange={(e) => setQuantity(e.target.value)}
                          className="h-9 bg-background text-xs"
                        />
                        {isPersonalSeller && (
                          <p className="text-[11px] text-muted-foreground">
                            闲鱼个人号仅支持单链接 1 件库存，上架时自动按 1 件提交。
                          </p>
                        )}
                      </div>

                      <div className="min-w-0 space-y-1.5">
                        <Label htmlFor="pub-category" className="text-xs">
                          商品类目（选填）
                        </Label>
                        <Select value={categoryId} onValueChange={setCategoryId}>
                          <SelectTrigger id="pub-category" className="h-9 bg-background text-xs">
                            <SelectValue placeholder="自动匹配默认类目" />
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

                    <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-background px-3 py-2">
                      <div className="flex items-center gap-2 text-xs text-muted-foreground min-w-0">
                        <Film className="size-3.5 shrink-0" />
                        {videoPath ? (
                          <span className="font-mono text-foreground truncate max-w-[240px]">
                            已上传：{videoPath}
                          </span>
                        ) : (
                          <span>选填：上传 MP4 演示视频</span>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5">
                        {videoPath && (
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="h-7 px-2 text-xs"
                            onClick={() => setVideoPath(null)}
                          >
                            移除
                          </Button>
                        )}
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-7 px-2.5 text-xs"
                          disabled={uploadingMedia}
                          onClick={() => videoInputRef.current?.click()}
                        >
                          {videoPath ? '更换视频' : '上传 MP4'}
                        </Button>
                      </div>
                    </div>
                  </div>
                )}
              </div>
            </div>

            {/* Footer Action Strip */}
            <div className="flex flex-wrap items-center justify-between gap-2 bg-muted/15 px-4 py-3 sm:px-5">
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
              <div className="flex flex-wrap items-center gap-2">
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
                  className="h-9 px-5 text-xs font-medium"
                  disabled={isSubmitting || accounts.length === 0}
                  onClick={() => void handleSaveAndPublish(false)}
                >
                  {isSubmitting && <Loader2 className="size-3.5 animate-spin" />}
                  {isSubmitting ? '正在发布…' : '立即发布'}
                </Button>
              </div>
            </div>
          </div>

          {/* Publish / Dry-Run Result Feedback */}
          {publishPreview && (
            <div
              className={cn(
                'rounded-lg border p-4 text-xs space-y-2',
                publishPreview.ok
                  ? 'border-emerald-500/35 bg-emerald-500/10'
                  : 'border-destructive/40 bg-destructive/10'
              )}
            >
              <div className="flex flex-wrap items-center justify-between gap-2 font-semibold">
                <span>
                  {publishPreview.dry_run ? '预演检查结果（尚未发布到闲鱼）' : '商品发布结果'}
                </span>
                <StatusBadge
                  tone={
                    publishPreview.ok
                      ? publishPreview.dry_run
                        ? 'warning'
                        : 'success'
                      : 'danger'
                  }
                  dot
                  label={
                    publishPreview.ok
                      ? publishPreview.dry_run
                        ? '检查通过'
                        : '已成功上架'
                      : '需要处理'
                  }
                />
              </div>
              <p className="text-muted-foreground">{publishPreview.message}</p>
              <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                {publishPreview.platform_item_id ? (
                  <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                    <span>商品编号：</span>
                    <CopyableText
                      value={publishPreview.platform_item_id}
                      label="闲鱼商品编号"
                      className="text-xs"
                    />
                  </span>
                ) : (
                  <span />
                )}
                {!publishPreview.dry_run && publishPreview.ok && (
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    className="h-8 bg-background text-xs"
                    onClick={() => navigate('/items')}
                  >
                    查看在售商品
                  </Button>
                )}
              </div>
            </div>
          )}
        </div>

        {/* RIGHT 5 COLS: Sticky Assistant Sidebar */}
        <aside className="lg:col-span-5 lg:sticky lg:top-16 space-y-4 min-w-0">
          {/* Assistant 1: Live Prohibited-Word Compliance Check */}
          <div className="rounded-lg border bg-card p-4 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                {compliance?.safe ? (
                  <ShieldCheck className="size-4 text-emerald-600 dark:text-emerald-400 shrink-0" />
                ) : compliance ? (
                  <ShieldAlert className="size-4 text-amber-600 dark:text-amber-400 shrink-0" />
                ) : (
                  <ShieldCheck className="size-4 text-muted-foreground shrink-0" />
                )}
                <h2 className="text-sm font-semibold text-foreground">违禁词合规体检</h2>
                {complianceScore !== null && (
                  <span
                    className={cn(
                      'rounded px-1.5 py-0.5 font-mono text-[11px] font-medium tabular-nums',
                      compliance?.safe
                        ? 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300'
                        : 'bg-amber-500/15 text-amber-800 dark:text-amber-300'
                    )}
                  >
                    {complianceScore} 分
                  </span>
                )}
                {scanning && (
                  <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
                )}
              </div>

              <div className="flex items-center gap-1">
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                  onClick={() => setInsightsOpen(true)}
                >
                  <BookOpen className="size-3.5" />
                  词库
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 px-2 text-xs"
                  disabled={scanning || (!title.trim() && !description.trim())}
                  onClick={() => void runComplianceScan(title, description, false)}
                >
                  重检
                </Button>
              </div>
            </div>

            {!compliance ? (
              <p className="text-xs leading-relaxed text-muted-foreground">
                输入商品标题或描述时自动实时扫描站外引流词、官方违禁词与闲鱼搜索屏蔽词。
              </p>
            ) : compliance.safe && compliance.hits.length === 0 ? (
              <div className="flex items-center gap-2 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-800 dark:text-emerald-300">
                <CheckCircle2 className="size-3.5 shrink-0" />
                <span>检测通过，未命中违禁词或搜索屏蔽词。</span>
              </div>
            ) : (
              <div className="space-y-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/12 px-3 py-2 text-xs">
                  <span className="font-medium text-amber-900 dark:text-amber-200">
                    发现 {compliance.hits.length} 处易限流或卡审词条
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    className="h-7 px-2.5 text-xs"
                    onClick={applyAllSanitized}
                  >
                    一键替换全部
                  </Button>
                </div>

                <div className="max-h-64 space-y-2 overflow-y-auto pr-0.5">
                  {compliance.hits.map((hit, idx) => {
                    const meta = getCategoryMeta(hit.category)
                    const evMeta = getEvidenceMeta(hit.evidence_source)
                    const displayWord = hit.matched_text || hit.word
                    return (
                      <div
                        key={`${hit.word}-${idx}`}
                        className="rounded-md border bg-muted/20 p-2.5 space-y-1.5 text-xs"
                      >
                        <div className="flex flex-wrap items-center justify-between gap-1.5">
                          <span className="font-mono font-semibold text-destructive">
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
                        <div className="flex items-center justify-between gap-2 pt-0.5">
                          <span className="text-muted-foreground truncate">
                            建议：
                            <strong className="text-foreground">
                              {hit.replacement ? `改为「${hit.replacement}」` : '移除'}
                            </strong>
                          </span>
                          <div className="flex items-center gap-1 shrink-0">
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              className="h-6 px-1.5 text-[11px]"
                              onClick={() => void handleWhitelistTerm(hit.word)}
                            >
                              加白
                            </Button>
                            <Button
                              type="button"
                              size="sm"
                              variant="secondary"
                              className="h-6 px-2 text-[11px]"
                              onClick={() => applySingleReplacement(hit)}
                            >
                              {hit.replacement ? '替换' : '移除'}
                            </Button>
                          </div>
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>
            )}

            {/* Collapsible Live Keyword Visibility Probe */}
            <div className="border-t pt-2.5">
              <button
                type="button"
                aria-expanded={probeOpen}
                onClick={() => setProbeOpen((v) => !v)}
                className="flex w-full items-center justify-between gap-2 py-0.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
              >
                <span className="flex items-center gap-1.5">
                  <Radar className="size-3.5 shrink-0" />
                  <span>真机搜索屏蔽探针</span>
                </span>
                {probeOpen ? (
                  <ChevronDown className="size-3.5 shrink-0" />
                ) : (
                  <ChevronRight className="size-3.5 shrink-0" />
                )}
              </button>

              {probeOpen && (
                <div className="mt-2.5 space-y-2">
                  <div className="flex gap-1.5">
                    <Input
                      aria-label="真机搜索探针关键词"
                      value={probeKeyword}
                      onChange={(e) => setProbeKeyword(e.target.value)}
                      onKeyDown={(e) => e.key === 'Enter' && void handleProbeKeyword()}
                      placeholder="输入词条实测是否被闲鱼屏蔽…"
                      className="h-8 text-xs"
                    />
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-8 px-2.5 shrink-0 text-xs"
                      disabled={probing}
                      onClick={() => void handleProbeKeyword()}
                    >
                      {probing ? '探测中…' : '实测'}
                    </Button>
                  </div>

                  {probeResult && (
                    <div className="rounded-md border bg-muted/20 p-2.5 space-y-1.5 text-xs">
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
                        >
                          {probeResult.verdict === 'blocked'
                            ? '0结果屏蔽'
                            : probeResult.verdict === 'shadow_filtered'
                              ? '折叠限流'
                              : '正常曝光'}
                        </Badge>
                      </div>
                      <p className="text-[11px] text-muted-foreground">{probeResult.message}</p>
                      {(probeResult.verdict === 'blocked' ||
                        probeResult.verdict === 'shadow_filtered') && (
                        <Button
                          type="button"
                          size="sm"
                          variant={probeResult.already_in_rules ? 'ghost' : 'secondary'}
                          className="h-7 text-[11px]"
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
                          <ShieldPlus className="size-3" />
                          {probeResult.already_in_rules ? '已在屏蔽词库' : '加入屏蔽词库'}
                        </Button>
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>

          {/* Assistant 2: Live Peer Price Reference Panel */}
          <div className="rounded-lg border bg-card p-4 space-y-3">
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-sm font-semibold text-foreground">同行价格参考</h2>
              {marketResult && (
                <span className="text-xs text-muted-foreground tabular-nums">
                  共 {marketResult.count} 家在售
                </span>
              )}
            </div>

            <div className="flex gap-1.5">
              <div className="relative flex-1 min-w-0">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="同行比价搜索关键词"
                  value={marketKeyword}
                  onChange={(e) => setMarketKeyword(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && void handleMarketSearch()}
                  placeholder="输入商品名查闲鱼同行售价…"
                  className="h-8 pl-8 text-xs"
                />
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 px-3 text-xs shrink-0"
                disabled={marketSearching}
                onClick={() => void handleMarketSearch()}
              >
                {marketSearching ? '查询中…' : '查询'}
              </Button>
            </div>

            {!marketResult ? (
              <p className="text-xs leading-relaxed text-muted-foreground">
                输入商品关键词即可实时抓取闲鱼同款中位价与建议售价，点击价格一键填入左侧表单。
              </p>
            ) : (
              <div className="space-y-3">
                <div className="grid grid-cols-2 gap-2">
                  <div className="rounded-md border bg-muted/25 p-2.5 space-y-1">
                    <div className="text-[11px] text-muted-foreground">同行中位价</div>
                    <div className="flex items-center justify-between gap-1.5">
                      <span className="text-base font-semibold tabular-nums">
                        {formatPrice(medianPrice)}
                      </span>
                      {medianPrice != null && (
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="h-6 px-1.5 text-[11px]"
                          onClick={() => handleUseSuggestedPrice(medianPrice)}
                        >
                          填入
                        </Button>
                      )}
                    </div>
                  </div>

                  <div className="rounded-md border bg-muted/25 p-2.5 space-y-1">
                    <div className="text-[11px] text-muted-foreground">建议成交价</div>
                    <div className="flex items-center justify-between gap-1.5">
                      <span className="text-base font-semibold text-foreground tabular-nums">
                        {formatPrice(suggestedPrice)}
                      </span>
                      {suggestedPrice != null && (
                        <Button
                          type="button"
                          size="sm"
                          variant="secondary"
                          className="h-6 px-2 text-[11px]"
                          onClick={() => handleUseSuggestedPrice(suggestedPrice)}
                        >
                          填入
                        </Button>
                      )}
                    </div>
                  </div>
                </div>

                {marketResult.items.length > 0 && (
                  <div className="max-h-72 space-y-2 overflow-y-auto pr-0.5">
                    {marketResult.items.slice(0, 8).map((peer, idx) => {
                      const img = resolveMediaUrl(peer.main_image || peer.pic_url)
                      const p = peer.price_cny ?? peer.price
                      return (
                        <div
                          key={peer.item_id ?? idx}
                          className="flex items-center gap-2.5 rounded-md border bg-muted/15 p-2"
                        >
                          {img && (
                            <img
                              src={img}
                              alt={peer.title}
                              className="size-11 shrink-0 rounded object-cover bg-muted"
                              loading="lazy"
                            />
                          )}
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <div className="line-clamp-1 text-xs font-medium">
                              {peer.title}
                            </div>
                            <div className="flex items-center justify-between text-xs">
                              <span className="font-semibold text-foreground tabular-nums">
                                {formatPrice(p)}
                              </span>
                              <span className="text-[11px] text-muted-foreground tabular-nums">
                                {peer.want_count ?? 0} 人想要
                              </span>
                            </div>
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            )}
          </div>
        </aside>
      </div>

      {/* Compliance Rules & In-Store Audit Insights Dialog */}
      <Dialog open={insightsOpen} onOpenChange={setInsightsOpen}>
        <DialogContent className="sm:max-w-3xl h-[85vh] max-h-[85vh] overflow-hidden flex flex-col">
          <DialogHeader>
            <DialogTitle className="text-base font-semibold">
              违禁词库与店内卡审洞察
            </DialogTitle>
            <DialogDescription className="text-xs">
              对比店内「在售」与「审核中」商品识别易卡审敏感词，并管理自定义替换词库与白名单。
            </DialogDescription>
          </DialogHeader>

          <Tabs
            value={insightsTab}
            onValueChange={(v) => setInsightsTab(v as 'audit' | 'rules')}
            className="flex-1 min-h-0 flex flex-col space-y-3"
          >
            <div className="flex items-center justify-between gap-2">
              <TabsList>
                <TabsTrigger value="audit">店内卡审诊断</TabsTrigger>
                <TabsTrigger value="rules">
                  词库与白名单 ({complianceRulesQuery.data?.length ?? 0})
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
                    <div className="rounded-lg border bg-card p-3">
                      <div className="text-[11px] text-muted-foreground">在售商品</div>
                      <div className="mt-1 text-xl font-semibold text-emerald-700 dark:text-emerald-300 tabular-nums">
                        {auditInsightsQuery.data.online_count}
                      </div>
                    </div>
                    <div className="rounded-lg border bg-card p-3">
                      <div className="text-[11px] text-muted-foreground">审核中</div>
                      <div className="mt-1 text-xl font-semibold text-amber-700 dark:text-amber-300 tabular-nums">
                        {auditInsightsQuery.data.auditing_count}
                      </div>
                    </div>
                    <div className="rounded-lg border bg-card p-3">
                      <div className="text-[11px] text-muted-foreground">已下架</div>
                      <div className="mt-1 text-xl font-semibold tabular-nums">
                        {auditInsightsQuery.data.offline_count}
                      </div>
                    </div>
                  </div>

                  <div className="space-y-2">
                    <div className="text-xs font-semibold">
                      审核中 / 命中敏感词商品 ({auditInsightsQuery.data.diagnosed_items.length})
                    </div>
                    {auditInsightsQuery.data.diagnosed_items.length === 0 ? (
                      <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                        当前没有卡在审核中或命中敏感词的商品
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

                  <div className="space-y-2">
                    <div className="text-xs font-semibold">
                      仅在「审核中」出现的新疑似卡审词 ({auditInsightsQuery.data.candidate_terms.length})
                    </div>
                    {auditInsightsQuery.data.candidate_terms.length === 0 ? (
                      <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                        暂无新增疑似卡审词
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
                                加入屏蔽词库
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
              <div className="rounded-lg border bg-muted/30 p-3 space-y-2">
                <div className="grid gap-2 sm:grid-cols-4 [&>*]:min-w-0">
                  <Select
                    value={newRuleMode}
                    onValueChange={(v) => setNewRuleMode(v as 'rule' | 'whitelist')}
                  >
                    <SelectTrigger aria-label="规则类型" className="h-8 text-xs bg-background">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="rule">屏蔽词规则</SelectItem>
                      <SelectItem value="whitelist">白名单短语</SelectItem>
                    </SelectContent>
                  </Select>
                  <Input
                    aria-label="新增词条"
                    value={newRuleTerm}
                    onChange={(e) => setNewRuleTerm(e.target.value)}
                    placeholder="词条（如 微信号 / 成品号）"
                    className="h-8 text-xs bg-background sm:col-span-2"
                  />
                  {newRuleMode === 'rule' ? (
                    <Select value={newRuleCategory} onValueChange={setNewRuleCategory}>
                      <SelectTrigger aria-label="敏感词分类" className="h-8 text-xs bg-background">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="ai_search_blocked">搜索屏蔽词</SelectItem>
                        <SelectItem value="exaggeration">夸大/卡审词</SelectItem>
                        <SelectItem value="traffic_diversion">站外引流</SelectItem>
                        <SelectItem value="redline">闲鱼违禁</SelectItem>
                      </SelectContent>
                    </Select>
                  ) : (
                    <Button
                      type="button"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={savingRule || isLocked('comp:create')}
                      onClick={() => void handleCreateCustomRule()}
                    >
                      {savingRule || isLocked('comp:create') ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Plus className="size-3.5" />
                      )}
                      添加白名单
                    </Button>
                  )}
                </div>
                {newRuleMode === 'rule' && (
                  <div className="grid gap-2 sm:grid-cols-4 [&>*]:min-w-0">
                    <Input
                      aria-label="安全替换词"
                      value={newRuleReplacement}
                      onChange={(e) => setNewRuleReplacement(e.target.value)}
                      placeholder="安全替换词（留空=直接删除）"
                      className="h-8 text-xs bg-background"
                    />
                    <Input
                      aria-label="原因说明"
                      value={newRuleReason}
                      onChange={(e) => setNewRuleReason(e.target.value)}
                      placeholder="原因说明（可选）"
                      className="h-8 text-xs bg-background sm:col-span-2"
                    />
                    <Button
                      type="button"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={savingRule || isLocked('comp:create')}
                      onClick={() => void handleCreateCustomRule()}
                    >
                      {savingRule || isLocked('comp:create') ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Plus className="size-3.5" />
                      )}
                      添加规则
                    </Button>
                  </div>
                )}
              </div>

              <div className="flex items-center gap-2">
                <Input
                  aria-label="搜索违禁词条"
                  value={ruleSearch}
                  onChange={(e) => setRuleSearch(e.target.value)}
                  placeholder="搜索词条、替换词或原因…"
                  className="h-8 text-xs flex-1"
                />
                <Select
                  value={ruleModeFilter}
                  onValueChange={(v) => setRuleModeFilter(v as 'all' | 'rule' | 'whitelist')}
                >
                  <SelectTrigger aria-label="过滤规则模式" className="h-8 w-28 text-xs">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部</SelectItem>
                    <SelectItem value="rule">屏蔽词</SelectItem>
                    <SelectItem value="whitelist">白名单</SelectItem>
                  </SelectContent>
                </Select>
              </div>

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
                          aria-label={`启用词条 ${rule.term}`}
                          checked={rule.enabled}
                          disabled={
                            isLocked(`comp:toggle:${rule.id}`) || isLocked(`comp:del:${rule.id}`)
                          }
                          onCheckedChange={(checked) => void handleToggleRule(rule, checked)}
                        />
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          aria-label={`删除词条 ${rule.term}`}
                          className="h-7 w-7 p-0 text-muted-foreground hover:text-destructive"
                          disabled={
                            isLocked(`comp:del:${rule.id}`) || isLocked(`comp:toggle:${rule.id}`)
                          }
                          onClick={() => void handleDeleteRule(rule)}
                        >
                          {isLocked(`comp:del:${rule.id}`) ? (
                            <Loader2 className="size-3.5 animate-spin" />
                          ) : (
                            <Trash2 className="size-3.5" />
                          )}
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
