import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  ArrowLeft,
  BookOpen,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  FileText,
  Info,
  Loader2,
  Mail,
  Package,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  Trash2,
  Truck,
  Wallet,
  Waypoints,
  X,
  Zap,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { useActionLock } from '@/hooks/useActionLock'
import { api, apiClient, buildQuery } from '@/lib/api'
import { cn, copyToClipboard, errorMessage, formatCurrency, formatDateTime, formatPrice } from '@/lib/utils'
import type {
  SupplierDeliveryProfile,
  SupplierInput,
  SupplierRecord,
  SyncOrdersCostResponse,
} from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

export interface CatalogItem {
  sku: string
  name: string
  price?: number | null
  currency?: string | null
  price_cny?: number | null
  stock?: number | null
  in_stock?: boolean | null
  requires_email?: boolean
  delivery_type?: string | null
  image_url?: string | null
  description?: string | null
  delivery_instructions?: string | null
  category?: string | null
  duration?: string | null
  region?: string | null
  warranty?: string | null
  required_params?: string[] | null
  auto_delivery?: boolean | null
  raw?: Record<string, unknown> | null
  supplier_id?: number
  supplier_name?: string
  delivery_profile?: SupplierDeliveryProfile
}

interface CatalogResponse {
  ok: boolean
  supported?: boolean
  items?: CatalogItem[]
  products?: CatalogItem[]
  total?: number
  total_all?: number
  supplier_count?: number
  errors?: string[]
  fetched_at?: string | null
  error?: string | null
}

interface SupplierTestResult {
  ok?: boolean
  status_code?: number | null
  latency_ms?: number | null
  amount?: number | null
  currency?: string | null
  balance?: { amount: number; currency: string } | null
  message?: string
  error?: string | null
}

function resolveTestBalance(res?: SupplierTestResult | null): { amount: number; currency: string } | null {
  if (!res) return null
  if (res.balance && res.balance.amount !== undefined && res.balance.amount !== null) {
    return res.balance
  }
  if (res.amount !== undefined && res.amount !== null) {
    return { amount: res.amount, currency: res.currency || 'USD' }
  }
  return null
}

function translateDeliveryType(raw?: string | null): { label: string; detail: string } | null {
  const s = (raw || '').trim()
  if (!s) return null
  const lower = s.toLowerCase()
  if (lower.includes('email') || lower.includes('invite')) {
    return { label: '邮箱激活 / 邀请开通', detail: '需要提供买家邮箱，上游通过邮件邀请或绑定邮箱开通权益' }
  }
  if (lower.includes('manual') || lower.includes('人工')) {
    return { label: '人工发货 / 异步处理', detail: '上游下单后可能需要人工或异步队列处理，建议配合订单回查' }
  }
  if (lower.includes('account') || lower.includes('账号')) {
    return { label: '独享/成品账号直发', detail: '上游直接返回账号与密码（或带 2FA/邮箱凭证），站内自动发送给买家' }
  }
  if (lower.includes('key') || lower.includes('code') || lower.includes('cdk') || lower.includes('redeem') || lower.includes('voucher') || lower.includes('卡密')) {
    return { label: '激活码 / 卡密秒发', detail: '上游直接返回兑换码或序列号，买家按教程自助兑换激活' }
  }
  if (lower.includes('link') || lower.includes('url')) {
    return { label: '激活链接直发', detail: '上游返回专属兑换/激活链接，发送给买家点击即可完成开通' }
  }
  if (lower.includes('topup') || lower.includes('recharge') || lower.includes('direct') || lower.includes('直充')) {
    return { label: 'API 直充 / 代充', detail: '上游按目标账号/参数直接充值到账' }
  }
  if (lower.includes('instant') || lower.includes('auto') || lower.includes('api') || lower.includes('自动')) {
    return { label: 'API 自动秒发', detail: '下单后上游接口实时返回发货凭证，全程自动化交付' }
  }
  return { label: s, detail: `上游标注发货类型：${s}` }
}

function analyzeDeliveryMode(
  item: CatalogItem,
  profile?: SupplierDeliveryProfile
): {
  tone: 'auto' | 'warning' | 'manual'
  badge: string
  headline: string
  summary: string
} {
  const delLower = (item.delivery_type || '').toLowerCase()
  const hasOrderApi = profile ? profile.has_order_api !== false : true
  const hasExtraParams = Boolean(item.required_params && item.required_params.length > 0)

  if (item.requires_email) {
    return {
      tone: 'warning',
      badge: '需买家邮箱 · 自动下单拦截',
      headline: '需要买家邮箱参数激活（Fail-Closed 保护）',
      summary:
        '该上游商品标记为需要买家邮箱。为防止盲目扣款，自动发货前会拦截未提供邮箱的订单；需向买家收集邮箱后通过参数下单或改为半自动协助开通。',
    }
  }
  if (!hasOrderApi) {
    return {
      tone: 'manual',
      badge: '仅查目录 / 未配下单接口',
      headline: '当前货源未配置自动下单接口 (order.path)',
      summary:
        '该货源当前仅配置了目录查询接口。如需全自动代发，请在编辑货源时补充 order 配置；或手动采购后导入「本地卡密库」实现秒发。',
    }
  }
  if (item.auto_delivery === false || delLower.includes('manual') || delLower.includes('人工')) {
    return {
      tone: 'manual',
      badge: '异步 / 人工发货',
      headline: '上游标注为人工或异步处理商品',
      summary:
        '系统自动提交采购订单后，上游可能返回 pending 状态，待上游处理完成后通过订单回查接口拉取结果并交付给买家。',
    }
  }
  if (hasExtraParams) {
    return {
      tone: 'warning',
      badge: '需附加参数',
      headline: `上游下单需附加参数（${item.required_params?.join(' / ')}）`,
      summary:
        '创建发货规则时请在规则扩展参数中确认所需字段，确保上游下单参数完整。',
    }
  }
  return {
    tone: 'auto',
    badge: '全自动 API 秒发',
    headline: '买家付款后全自动采购并秒发给买家',
    summary:
      '闲鱼买家付款后，系统自动执行查价/库存/毛利熔断校验，调用上游 API 幂等下单并提取卡密或账号，自动通过闲鱼聊天发送给买家并确认平台发货。',
  }
}

function resolveCostCny(item: CatalogItem, profile?: SupplierDeliveryProfile): number | null {
  if (item.price_cny !== null && item.price_cny !== undefined) {
    return item.price_cny
  }
  if (item.price !== null && item.price !== undefined) {
    const curr = (item.currency || profile?.currency || 'USD').trim().toUpperCase()
    const fx = curr === 'CNY' ? 1 : profile?.fx && profile.fx > 0 ? profile.fx : 7.25
    return Math.round(item.price * fx * 100) / 100
  }
  return null
}

function isAutoDeliverable(item: CatalogItem, profile?: SupplierDeliveryProfile): boolean {
  if (item.requires_email) return false
  if (item.auto_delivery === false) return false
  if (profile && profile.has_order_api === false) return false
  const delLower = (item.delivery_type || '').toLowerCase()
  if (delLower.includes('manual') || delLower.includes('人工')) return false
  return true
}

function formatRawValue(val: unknown): string {
  if (val === null || val === undefined) return '—'
  if (typeof val === 'boolean') return val ? '是 (true)' : '否 (false)'
  if (typeof val === 'string') return val
  if (typeof val === 'number') return String(val)
  try {
    return JSON.stringify(val, null, 2)
  } catch {
    return String(val)
  }
}

interface AdapterPreset {
  key: string
  label: string
  description?: string
  default_base_url?: string
  key_label?: string
  config_example?: Record<string, unknown>
}

export interface SuppliersTabProps {
  onQuickCreateRule?: (supplier: SupplierRecord, item: CatalogItem) => void
}

const CATALOG_PAGE_SIZE = 50

const DEFAULT_ADAPTERS: AdapterPreset[] = [
  {
    key: 'generic_http',
    label: '通用 HTTP 货源 (generic_http)',
    description: '通过自定义 JSON 配置对接任意支持 REST API 的上游发卡/代发平台。',
    default_base_url: 'https://api.example.com/v1',
    key_label: 'API Key / Bearer Token',
    config_example: {
      currency: 'CNY',
      fx: 1,
      auth: { type: 'bearer' },
      balance: { path: '/balance', balance_path: 'data.balance' },
    },
  },
]

export function SuppliersTab({ onQuickCreateRule }: SuppliersTabProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const suppliersQuery = useQuery({
    queryKey: ['suppliers'],
    queryFn: apiClient.listSuppliers,
  })

  const adaptersQuery = useQuery({
    queryKey: ['supplier-adapters'],
    queryFn: async () => {
      try {
        const raw = await apiClient.listSupplierAdapters()
        if (Array.isArray(raw) && raw.length > 0) {
          return raw as unknown as AdapterPreset[]
        }
      } catch {
        // fall back to built-in presets
      }
      return DEFAULT_ADAPTERS
    },
  })

  const adapters = adaptersQuery.data ?? DEFAULT_ADAPTERS
  const suppliers = suppliersQuery.data ?? []

  // Toolbar search & status filter
  const [supplierSearch, setSupplierSearch] = React.useState('')
  const [supplierStatusFilter, setSupplierStatusFilter] = React.useState<
    'all' | 'enabled' | 'disabled'
  >('all')

  const supplierCounts = React.useMemo(() => {
    let enabledCount = 0
    let disabledCount = 0
    for (const s of suppliers) {
      if (s.enabled) enabledCount++
      else disabledCount++
    }
    return { all: suppliers.length, enabled: enabledCount, disabled: disabledCount }
  }, [suppliers])

  const filteredSuppliers = React.useMemo(() => {
    const q = supplierSearch.trim().toLowerCase()
    return suppliers.filter((s) => {
      if (supplierStatusFilter === 'enabled' && !s.enabled) return false
      if (supplierStatusFilter === 'disabled' && s.enabled) return false
      if (q) {
        const hay = `${s.name} ${s.adapter} ${s.adapter_label ?? ''} ${s.base_url ?? ''}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [suppliers, supplierSearch, supplierStatusFilter])

  // Create/Edit Dialog state
  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<SupplierRecord | null>(null)
  const [name, setName] = React.useState('')
  const [adapter, setAdapter] = React.useState('generic_http')
  const [baseUrl, setBaseUrl] = React.useState('https://api.example.com/v1')
  const [apiKey, setApiKey] = React.useState('')
  const [showKey, setShowKey] = React.useState(false)
  const [enabled, setEnabled] = React.useState(true)
  const [configText, setConfigText] = React.useState('{}')
  const [configErr, setConfigErr] = React.useState('')

  // Testing state
  const [testingId, setTestingId] = React.useState<number | null>(null)
  const [testResults, setTestResults] = React.useState<Record<number, SupplierTestResult>>({})

  // Delete state
  const [deleteTarget, setDeleteTarget] = React.useState<SupplierRecord | null>(null)

  // Catalog browser state
  const [catalogMode, setCatalogMode] = React.useState<'closed' | 'single' | 'all'>('closed')
  const [catalogSupplier, setCatalogSupplier] = React.useState<SupplierRecord | null>(null)
  const [catalogSearch, setCatalogSearch] = React.useState('')
  const [catalogFilter, setCatalogFilter] = React.useState<
    'all' | 'in_stock' | 'auto_only' | 'out_of_stock' | 'unmapped'
  >('all')
  const [catalogSort, setCatalogSort] = React.useState<'default' | 'price_asc' | 'price_desc' | 'stock_desc'>('default')
  const [catalogSupplierFilter, setCatalogSupplierFilter] = React.useState<string>('all')
  const [catalogPage, setCatalogPage] = React.useState(0)
  const [catalogRefreshNonce, setCatalogRefreshNonce] = React.useState(0)
  const [selectedCatalogItem, setSelectedCatalogItem] = React.useState<CatalogItem | null>(null)
  const [detailSellPrice, setDetailSellPrice] = React.useState<string>('')
  const [showRawFields, setShowRawFields] = React.useState(false)

  const catalogOpen = catalogMode !== 'closed'

  const selectedSupplier = React.useMemo(() => {
    if (!selectedCatalogItem) return null
    return (
      catalogSupplier ??
      suppliers.find((s) => s.id === selectedCatalogItem.supplier_id) ??
      null
    )
  }, [selectedCatalogItem, catalogSupplier, suppliers])

  const liveDetailQuery = useQuery({
    queryKey: ['supplier-product-detail', selectedSupplier?.id, selectedCatalogItem?.sku],
    enabled: Boolean(
      catalogOpen &&
        selectedCatalogItem &&
        selectedSupplier?.id &&
        selectedSupplier?.capabilities?.price_lookup
    ),
    staleTime: 30_000,
    retry: false,
    queryFn: async () => {
      if (!selectedSupplier || !selectedCatalogItem) return null
      const res = await apiClient.getSupplierProduct(selectedSupplier.id, selectedCatalogItem.sku)
      return res as unknown as CatalogItem
    },
  })

  const activeDetailItem = React.useMemo<CatalogItem | null>(() => {
    if (!selectedCatalogItem) return null
    const live = liveDetailQuery.data
    if (!live) return selectedCatalogItem
    return {
      ...selectedCatalogItem,
      ...live,
      description: live.description || selectedCatalogItem.description,
      delivery_instructions:
        live.delivery_instructions || selectedCatalogItem.delivery_instructions,
      delivery_type: live.delivery_type || selectedCatalogItem.delivery_type,
      category: live.category || selectedCatalogItem.category,
      duration: live.duration || selectedCatalogItem.duration,
      region: live.region || selectedCatalogItem.region,
      warranty: live.warranty || selectedCatalogItem.warranty,
      required_params:
        live.required_params && live.required_params.length > 0
          ? live.required_params
          : selectedCatalogItem.required_params,
      raw:
        live.raw && Object.keys(live.raw).length > 0
          ? { ...(selectedCatalogItem.raw || {}), ...live.raw }
          : selectedCatalogItem.raw,
    }
  }, [selectedCatalogItem, liveDetailQuery.data])

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
    enabled: catalogOpen,
  })

  const mappedSkuMap = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const p of productsQuery.data ?? []) {
      const uSku = (p.upstream_sku || '').trim()
      if (!uSku) continue
      if (p.supplier_id) {
        map.set(`${p.supplier_id}::${uSku}`, p.sku_code || p.name)
      }
      if (!map.has(`::${uSku}`)) {
        map.set(`::${uSku}`, p.sku_code || p.name)
      }
    }
    return map
  }, [productsQuery.data])

  const catalogQuery = useQuery({
    queryKey: ['supplier-catalog', catalogMode, catalogSupplier?.id ?? 'all', catalogRefreshNonce],
    enabled: catalogOpen,
    queryFn: async () => {
      const qs = buildQuery({
        refresh: catalogRefreshNonce > 0 ? 'true' : undefined,
      })
      if (catalogMode === 'all') {
        return api<CatalogResponse>(`/suppliers/catalog${qs}`)
      }
      if (!catalogSupplier) return { ok: true, items: [] } as CatalogResponse
      return api<CatalogResponse>(`/suppliers/${catalogSupplier.id}/catalog${qs}`)
    },
  })

  const rawCatalogItems = React.useMemo(() => {
    return catalogQuery.data?.items ?? catalogQuery.data?.products ?? []
  }, [catalogQuery.data])

  const supplierById = React.useMemo(() => {
    const map = new Map<number, SupplierRecord>()
    for (const s of suppliers) map.set(s.id, s)
    return map
  }, [suppliers])

  const catalogStats = React.useMemo(() => {
    let inStock = 0
    let autoDeliverable = 0
    let outOfStock = 0
    let unmapped = 0
    for (const item of rawCatalogItems) {
      const oos = item.in_stock === false || item.stock === 0
      if (oos) outOfStock++
      else inStock++
      const supId = item.supplier_id ?? catalogSupplier?.id
      const sup = supId ? supplierById.get(supId) : catalogSupplier ?? undefined
      if (!oos && isAutoDeliverable(item, item.delivery_profile ?? sup?.delivery_profile)) {
        autoDeliverable++
      }
      const isMapped = Boolean(
        (supId ? mappedSkuMap.get(`${supId}::${item.sku}`) : undefined) ??
          mappedSkuMap.get(`::${item.sku}`)
      )
      if (!isMapped) unmapped++
    }
    return { total: rawCatalogItems.length, inStock, autoDeliverable, outOfStock, unmapped }
  }, [rawCatalogItems, catalogSupplier, supplierById, mappedSkuMap])

  const catalogSuppliersInList = React.useMemo(() => {
    const seen = new Map<number, string>()
    for (const item of rawCatalogItems) {
      if (item.supplier_id && !seen.has(item.supplier_id)) {
        seen.set(item.supplier_id, item.supplier_name || `货源 #${item.supplier_id}`)
      }
    }
    return Array.from(seen.entries())
  }, [rawCatalogItems])

  const filteredCatalog = React.useMemo(() => {
    const q = catalogSearch.trim().toLowerCase()
    const list = rawCatalogItems.filter((item) => {
      if (catalogMode === 'all' && catalogSupplierFilter !== 'all') {
        if (String(item.supplier_id ?? '') !== catalogSupplierFilter) return false
      }
      const oos = item.in_stock === false || item.stock === 0
      const supId = item.supplier_id ?? catalogSupplier?.id
      const sup = supId ? supplierById.get(supId) : catalogSupplier ?? undefined
      if (catalogFilter === 'in_stock' && oos) return false
      if (catalogFilter === 'auto_only') {
        if (oos || !isAutoDeliverable(item, item.delivery_profile ?? sup?.delivery_profile)) {
          return false
        }
      }
      if (catalogFilter === 'out_of_stock' && !oos) return false
      if (catalogFilter === 'unmapped') {
        const isMapped = Boolean(
          (supId ? mappedSkuMap.get(`${supId}::${item.sku}`) : undefined) ??
            mappedSkuMap.get(`::${item.sku}`)
        )
        if (isMapped) return false
      }
      if (!q) return true
      return (
        item.name.toLowerCase().includes(q) ||
        item.sku.toLowerCase().includes(q) ||
        (item.delivery_type || '').toLowerCase().includes(q) ||
        (item.description || '').toLowerCase().includes(q) ||
        (item.category || '').toLowerCase().includes(q) ||
        (item.supplier_name || '').toLowerCase().includes(q)
      )
    })
    if (catalogSort === 'default') return list
    const sorted = [...list]
    sorted.sort((a, b) => {
      const supA = (a.supplier_id ? supplierById.get(a.supplier_id) : catalogSupplier) ?? undefined
      const supB = (b.supplier_id ? supplierById.get(b.supplier_id) : catalogSupplier) ?? undefined
      if (catalogSort === 'price_asc' || catalogSort === 'price_desc') {
        const pa = resolveCostCny(a, a.delivery_profile ?? supA?.delivery_profile) ?? Number.POSITIVE_INFINITY
        const pb = resolveCostCny(b, b.delivery_profile ?? supB?.delivery_profile) ?? Number.POSITIVE_INFINITY
        return catalogSort === 'price_asc' ? pa - pb : pb - pa
      }
      const sa = a.in_stock === false ? -1 : (a.stock ?? 0)
      const sb = b.in_stock === false ? -1 : (b.stock ?? 0)
      return sb - sa
    })
    return sorted
  }, [
    rawCatalogItems,
    catalogSearch,
    catalogFilter,
    catalogSort,
    catalogMode,
    catalogSupplierFilter,
    catalogSupplier,
    supplierById,
    mappedSkuMap,
  ])

  React.useEffect(() => {
    setCatalogPage(0)
  }, [
    catalogSearch,
    catalogFilter,
    catalogSort,
    catalogMode,
    catalogSupplierFilter,
    catalogSupplier?.id,
  ])

  const catalogTotalPages = Math.max(
    1,
    Math.ceil(filteredCatalog.length / CATALOG_PAGE_SIZE)
  )
  const safeCatalogPage = Math.min(catalogPage, catalogTotalPages - 1)
  const pagedCatalog = React.useMemo(
    () =>
      filteredCatalog.slice(
        safeCatalogPage * CATALOG_PAGE_SIZE,
        (safeCatalogPage + 1) * CATALOG_PAGE_SIZE
      ),
    [filteredCatalog, safeCatalogPage]
  )

  const hasCatalogSupplier = suppliers.some((s) => s.enabled && s.capabilities?.catalog)

  const selectCatalogItem = (item: CatalogItem) => {
    setSelectedCatalogItem(item)
    setShowRawFields(false)
    const sup =
      catalogSupplier ??
      (item.supplier_id ? supplierById.get(item.supplier_id) : undefined) ??
      undefined
    const costCny = resolveCostCny(item, item.delivery_profile ?? sup?.delivery_profile)
    const suggested = costCny !== null ? Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10) : null
    setDetailSellPrice(suggested !== null ? String(suggested) : '')
  }

  const openSingleCatalog = (sup: SupplierRecord) => {
    setCatalogSupplier(sup)
    setCatalogMode('single')
    setCatalogSearch('')
    setCatalogFilter('all')
    setCatalogSort('default')
    setCatalogSupplierFilter('all')
    setCatalogRefreshNonce(0)
    setSelectedCatalogItem(null)
    setDetailSellPrice('')
    setShowRawFields(false)
  }

  const openAllCatalog = () => {
    setCatalogSupplier(null)
    setCatalogMode('all')
    setCatalogSearch('')
    setCatalogFilter('all')
    setCatalogSort('default')
    setCatalogSupplierFilter('all')
    setCatalogRefreshNonce(0)
    setSelectedCatalogItem(null)
    setDetailSellPrice('')
    setShowRawFields(false)
  }

  const closeCatalog = () => {
    setCatalogMode('closed')
    setCatalogSupplier(null)
    setSelectedCatalogItem(null)
    setDetailSellPrice('')
    setShowRawFields(false)
  }

  const openCreate = () => {
    const preset = adapters.find((a) => a.key === 'generic_http') ?? adapters[0]
    setEditing(null)
    setName('')
    setAdapter(preset?.key || 'generic_http')
    setBaseUrl(preset?.default_base_url || 'https://api.example.com/v1')
    setApiKey('')
    setShowKey(false)
    setEnabled(true)
    setConfigText(
      preset?.config_example ? JSON.stringify(preset.config_example, null, 2) : '{}'
    )
    setConfigErr('')
    setModalOpen(true)
  }

  const openEdit = (sup: SupplierRecord) => {
    setEditing(sup)
    setName(sup.name)
    setAdapter(sup.adapter)
    setBaseUrl(sup.base_url || '')
    setApiKey('')
    setShowKey(false)
    setEnabled(Boolean(sup.enabled))
    setConfigText(
      sup.config && Object.keys(sup.config).length > 0 ? JSON.stringify(sup.config, null, 2) : '{}'
    )
    setConfigErr('')
    setModalOpen(true)
  }

  const handleAdapterChange = (nextKey: string) => {
    setAdapter(nextKey)
    if (!editing) {
      const preset = adapters.find((a) => a.key === nextKey)
      if (preset?.default_base_url) setBaseUrl(preset.default_base_url)
      if (preset?.config_example) {
        setConfigText(JSON.stringify(preset.config_example, null, 2))
      } else {
        setConfigText('{}')
      }
    }
  }

  const saveMutation = useMutation({
    mutationFn: async () => {
      let parsedConfig: Record<string, unknown> = {}
      if (configText.trim()) {
        try {
          const obj = JSON.parse(configText)
          if (!obj || typeof obj !== 'object' || Array.isArray(obj)) {
            throw new Error('配置必须是 JSON 对象')
          }
          parsedConfig = obj as Record<string, unknown>
        } catch (err) {
          setConfigErr(errorMessage(err, 'JSON 格式无效'))
          throw err
        }
      }
      setConfigErr('')

      const payload: SupplierInput = {
        name: name.trim(),
        adapter,
        base_url: baseUrl.trim(),
        enabled,
        config: parsedConfig,
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
      }

      if (editing) {
        return apiClient.patchSupplier(editing.id, payload)
      }
      return apiClient.createSupplier(payload)
    },
    onSuccess: () => {
      toast.success(editing ? '货源配置已更新' : '货源已创建')
      setModalOpen(false)
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
    },
    onError: (err) => {
      toast.error(errorMessage(err, '保存货源失败'))
    },
  })

  const deleteMutation = useMutation({
    mutationFn: async (sup: SupplierRecord) => {
      try {
        return await apiClient.deleteSupplier(sup.id, false)
      } catch (err) {
        if ((sup.product_count ?? 0) > 0) {
          return await apiClient.deleteSupplier(sup.id, true)
        }
        throw err
      }
    },
    onSuccess: () => {
      toast.success('货源已删除')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
      void qc.invalidateQueries({ queryKey: ['products'] })
    },
    onError: (err) => {
      toast.error(errorMessage(err, '删除货源失败'))
    },
  })

  const handleTestBalance = async (sup: SupplierRecord) => {
    if (testingId === sup.id || isLocked(`sup:test:${sup.id}`)) return
    await runLocked(`sup:test:${sup.id}`, async () => {
      setTestingId(sup.id)
      try {
        const res = (await apiClient.testSupplier(sup.id)) as unknown as SupplierTestResult
        setTestResults((prev) => ({ ...prev, [sup.id]: res }))
        void qc.invalidateQueries({ queryKey: ['suppliers'] })
        if (res.ok === false) {
          toast.error(res.error || res.message || '货源连通性测试失败')
        } else {
          const bal = resolveTestBalance(res)
          const balStr = bal ? `余额 ${formatCurrency(bal.amount, bal.currency)}` : '连接正常'
          const latStr = res.latency_ms ? `（${res.latency_ms}ms）` : ''
          toast.success(`${sup.name}：${balStr}${latStr}`)
        }
      } catch (err) {
        toast.error(errorMessage(err, '测试货源连接失败'))
      } finally {
        setTestingId(null)
      }
    })
  }

  const handleReconcileSupplier = async (sup: SupplierRecord) => {
    if (isLocked(`sup:reconcile:${sup.id}`)) return
    await runLocked(`sup:reconcile:${sup.id}`, async () => {
      try {
        const res = (await apiClient.reconcileSupplierOrders(
          sup.id
        )) as unknown as SyncOrdersCostResponse
        void qc.invalidateQueries({ queryKey: ['suppliers'] })
        void qc.invalidateQueries({ queryKey: ['products'] })
        void qc.invalidateQueries({ queryKey: ['orders'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        toast.success(
          res.message ||
            `${sup.name}：已对账 ${res.orders_reconciled ?? 0} 笔订单成本，更新 ${res.products_updated ?? 0} 个商品进价`
        )
      } catch (err) {
        toast.error(errorMessage(err, '货源成本对账失败'))
      }
    })
  }

  const handleQuickRule = (sup: SupplierRecord, item: CatalogItem) => {
    if (!onQuickCreateRule) return
    const key = `sup:quickrule:${sup.id}:${item.sku}`
    if (isLocked(key)) return
    void runLocked(key, async () => {
      onQuickCreateRule(sup, item)
      closeCatalog()
    })
  }

  const toggleEnabledMutation = useMutation({
    mutationFn: ({ id, next }: { id: number; next: boolean }) =>
      apiClient.patchSupplier(id, { enabled: next }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换状态失败')),
  })

  if (suppliersQuery.isLoading) {
    return (
      <div className="grid gap-4 md:grid-cols-2">
        <Skeleton className="h-52 rounded-xl" />
        <Skeleton className="h-52 rounded-xl" />
      </div>
    )
  }

  return (
    <div className="space-y-4">
      {/* Compact 1-Line Toolbar */}
      <div className="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-full sm:w-[220px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索上游货源"
              spellCheck={false}
              autoComplete="off"
              value={supplierSearch}
              onChange={(e) => setSupplierSearch(e.target.value)}
              placeholder="搜索货源名称或接口地址…"
              className="h-9 pl-8 text-xs"
            />
          </div>

          <div
            role="tablist"
            aria-label="货源状态筛选"
            className="inline-flex flex-wrap items-center gap-1 rounded-lg border bg-muted/40 p-1 text-xs"
          >
            {(
              [
                { key: 'all', label: '全部', count: supplierCounts.all },
                { key: 'enabled', label: '已启用', count: supplierCounts.enabled },
                { key: 'disabled', label: '已停用', count: supplierCounts.disabled },
              ] as const
            ).map((tab) => {
              const active = supplierStatusFilter === tab.key
              return (
                <button
                  key={tab.key}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setSupplierStatusFilter(tab.key)}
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
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          {hasCatalogSupplier && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-3 text-xs"
              onClick={openAllCatalog}
            >
              <BookOpen className="size-3.5" />
              浏览上游目录
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            onClick={() => void suppliersQuery.refetch()}
            disabled={suppliersQuery.isFetching}
          >
            <RefreshCw className={cn('size-3.5', suppliersQuery.isFetching && 'animate-spin')} />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            onClick={openCreate}
          >
            <Plus className="size-3.5" />
            新增货源
          </Button>
        </div>
      </div>

      {suppliers.length === 0 ? (
        <EmptyState
          icon={Waypoints}
          title="尚未配置上游货源"
          description="添加 HTTP 上游供货商后，发货规则即可启用自动代发、实时查价与成本倒挂熔断保护。"
          action={
            <Button type="button" size="sm" onClick={openCreate}>
              <Plus className="size-3.5" />
              新增货源
            </Button>
          }
        />
      ) : filteredSuppliers.length === 0 ? (
        <EmptyState
          icon={Waypoints}
          title="未找到匹配的货源"
          description="可尝试切换状态筛选或清空搜索关键词。"
          action={
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setSupplierSearch('')
                setSupplierStatusFilter('all')
              }}
            >
              查看全部货源
            </Button>
          }
        />
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {filteredSuppliers.map((sup) => {
            const testRes = testResults[sup.id]
            const isTesting = testingId === sup.id
            const supTone = !sup.enabled
              ? ('neutral' as const)
              : sup.last_status === 'ok'
                ? ('success' as const)
                : sup.last_status === 'error'
                  ? ('danger' as const)
                  : ('neutral' as const)
            const supLabel = !sup.enabled
              ? '已停用'
              : sup.last_status === 'ok'
                ? '状态正常'
                : sup.last_status === 'error'
                  ? '连接异常'
                  : '未检测'

            return (
              <Card key={sup.id} className="flex flex-col justify-between">
                <CardHeader className="pb-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center gap-2 flex-wrap">
                        <CardTitle className="text-base truncate">{sup.name}</CardTitle>
                        <StatusBadge
                          tone="neutral"
                          label={sup.adapter_label || sup.adapter}
                          className="text-[11px]"
                        />
                        <StatusBadge
                          tone={supTone}
                          dot={supTone === 'success' || supTone === 'danger'}
                          label={supLabel}
                          className="text-[11px]"
                        />
                      </div>
                      <CardDescription className="truncate font-mono text-xs">
                        {sup.base_url}
                      </CardDescription>
                    </div>
                    <Switch
                      checked={Boolean(sup.enabled)}
                      disabled={
                        isLocked(`sup:toggle:${sup.id}`) || isLocked(`sup:del:${sup.id}`)
                      }
                      onCheckedChange={(next) =>
                        void runLocked(`sup:toggle:${sup.id}`, () =>
                          toggleEnabledMutation.mutateAsync({ id: sup.id, next })
                        )
                      }
                      aria-label={`启用货源 ${sup.name}`}
                    />
                  </div>
                </CardHeader>

                <CardContent className="space-y-3 pb-3">
                  <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-xs">
                    <div>
                      <div className="text-muted-foreground flex items-center gap-1">
                        <Wallet className="size-3" /> 账户余额
                      </div>
                      <div className="mt-1 text-sm font-semibold tabular-nums">
                        {sup.balance
                          ? formatCurrency(sup.balance.amount, sup.balance.currency)
                          : '—'}
                      </div>
                    </div>
                    <div>
                      <div className="text-muted-foreground">密钥状态</div>
                      <div className="mt-1 font-medium">
                        {sup.has_key ? (
                          <span className="text-emerald-700 dark:text-emerald-400">已配置</span>
                        ) : (
                          <span className="text-amber-700 dark:text-amber-400">未配置</span>
                        )}
                      </div>
                    </div>
                    <div>
                      <div className="text-muted-foreground">关联规则</div>
                      <div className="mt-1 text-sm font-semibold tabular-nums">
                        {sup.product_count ?? 0} 条
                      </div>
                    </div>
                  </div>

                  {sup.balance?.checked_at && (
                    <div className="text-[11px] text-muted-foreground">
                      上次查询余额：{formatDateTime(sup.balance.checked_at)}
                    </div>
                  )}

                  {sup.last_error && (
                    <Alert variant="destructive" className="py-2">
                      <AlertCircle className="size-4" />
                      <AlertDescription className="text-xs break-all">
                        {sup.last_error}
                      </AlertDescription>
                    </Alert>
                  )}

                  {testRes && testRes.ok !== false && (() => {
                    const bal = resolveTestBalance(testRes)
                    return (
                      <div className="flex items-center gap-1.5 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1.5 text-xs text-emerald-700 dark:text-emerald-400">
                        <CheckCircle2 className="size-3.5 shrink-0" />
                        <span>
                          测试通过
                          {bal ? ` · 余额 ${formatCurrency(bal.amount, bal.currency)}` : ''}
                          {testRes.latency_ms ? ` · ${testRes.latency_ms}ms` : ''}
                        </span>
                      </div>
                    )
                  })()}
                </CardContent>

                <CardFooter className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={isTesting || isLocked(`sup:test:${sup.id}`)}
                      onClick={() => void handleTestBalance(sup)}
                    >
                      {isTesting || isLocked(`sup:test:${sup.id}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Activity className="size-3.5" />
                      )}
                      测余额
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={isLocked(`sup:reconcile:${sup.id}`)}
                      onClick={() => void handleReconcileSupplier(sup)}
                      title="同步核对上游历史采购订单真实成本与进货价"
                    >
                      {isLocked(`sup:reconcile:${sup.id}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <RefreshCw className="size-3.5" />
                      )}
                      对账成本
                    </Button>
                    {sup.capabilities?.catalog && (
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        onClick={() => openSingleCatalog(sup)}
                      >
                        <BookOpen className="size-3.5" />
                        浏览目录
                      </Button>
                    )}
                  </div>
                  <div className="flex items-center gap-1">
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      disabled={isLocked(`sup:del:${sup.id}`)}
                      onClick={() => openEdit(sup)}
                      title="编辑货源"
                      aria-label={`编辑货源 ${sup.name}`}
                    >
                      <Pencil className="size-3.5" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      className="text-destructive hover:text-destructive"
                      disabled={
                        isLocked(`sup:del:${sup.id}`) || isLocked(`sup:toggle:${sup.id}`)
                      }
                      onClick={() => setDeleteTarget(sup)}
                      title="删除货源"
                      aria-label={`删除货源 ${sup.name}`}
                    >
                      <Trash2 className="size-3.5" />
                    </Button>
                  </div>
                </CardFooter>
              </Card>
            )
          })}
        </div>
      )}

      {/* Create / Edit Supplier Dialog */}
      <Dialog open={modalOpen} onOpenChange={setModalOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{editing ? `编辑货源：${editing.name}` : '新增上游货源'}</DialogTitle>
            <DialogDescription>
              通过通用 HTTP 货源适配器对接上游 API，密钥加密存储且不在前端回显。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="sup-name">货源名称 *</Label>
                <Input
                  id="sup-name"
                  placeholder="例如：主力 HTTP 货源"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </div>

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="sup-adapter">适配器类型</Label>
                <Select value={adapter} onValueChange={handleAdapterChange}>
                  <SelectTrigger id="sup-adapter">
                    <SelectValue placeholder="选择适配器" />
                  </SelectTrigger>
                  <SelectContent>
                    {adapters.map((a) => (
                      <SelectItem key={a.key} value={a.key}>
                        {a.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="sup-base-url">接口地址 (Base URL) *</Label>
              <Input
                id="sup-base-url"
                placeholder="https://api.example.com/v1"
                spellCheck={false}
                autoComplete="off"
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
              />
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <Label htmlFor="sup-key">API Key / Token</Label>
                {editing?.has_key && (
                  <Badge variant="outline" className="text-[11px] text-emerald-700 dark:text-emerald-400">
                    已保存密钥（留空则保持不变）
                  </Badge>
                )}
              </div>
              <div className="relative">
                <Input
                  id="sup-key"
                  type={showKey ? 'text' : 'password'}
                  spellCheck={false}
                  autoComplete="off"
                  placeholder={editing?.has_key ? '•••••••• 留空保持不变' : '输入上游 API Key'}
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  className="pr-9"
                />
                <button
                  type="button"
                  onClick={() => setShowKey((v) => !v)}
                  className="absolute top-1/2 right-2.5 -translate-y-1/2 text-muted-foreground hover:text-foreground cursor-pointer"
                  aria-label={showKey ? '隐藏密钥' : '显示密钥'}
                >
                  {showKey ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
                </button>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="sup-config">
                扩展配置 (JSON{adapter === 'generic_http' ? '，用于定义请求路径与字段提取' : '，可选'})
              </Label>
              <Textarea
                id="sup-config"
                rows={adapter === 'generic_http' ? 6 : 3}
                spellCheck={false}
                autoComplete="off"
                className="font-mono text-xs"
                value={configText}
                onChange={(e) => {
                  setConfigText(e.target.value)
                  setConfigErr('')
                }}
              />
              {configErr && <p className="text-xs text-destructive">{configErr}</p>}
            </div>

            <div className="flex items-center justify-between rounded-lg border px-3 py-2.5">
              <div>
                <div className="text-sm font-medium">启用此货源</div>
                <div className="text-xs text-muted-foreground">停用后所有关联规则将暂停自动代发</div>
              </div>
              <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="启用此货源" />
            </div>
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={saveMutation.isPending || isLocked('sup:save')}
              onClick={() => setModalOpen(false)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey="sup:save"
              externalLoading={saveMutation.isPending}
              loadingText="正在保存…"
              disabled={!name.trim() || !baseUrl.trim()}
              onAction={() => runLocked('sup:save', () => saveMutation.mutateAsync())}
            >
              {editing ? '保存修改' : '创建货源'}
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Live Upstream Catalog Browser Dialog (Fixed-height flex shell for reliable scrolling + click-to-inspect delivery details) */}
      <Dialog open={catalogOpen} onOpenChange={(o) => !o && closeCatalog()}>
        <DialogContent className="sm:max-w-6xl w-[calc(100%-2rem)] h-[88vh] max-h-[88vh] flex flex-col overflow-hidden p-0 gap-0">
          {/* Fixed Header */}
          <DialogHeader className="shrink-0 border-b px-6 pt-5 pb-3.5 pr-12">
            <DialogTitle className="flex items-center gap-2">
              <BookOpen className="size-4 text-primary shrink-0" />
              <span className="truncate">
                {catalogMode === 'all'
                  ? '实时上游商品目录 — 全部已启用货源'
                  : `实时上游商品目录 — ${catalogSupplier?.name}`}
              </span>
            </DialogTitle>
            <DialogDescription>
              点击任意商品行可查看完整详情、发货方式与自动履约链路；点击「建发货规则」可直接预填 SKU 并开启毛利保护。
            </DialogDescription>
          </DialogHeader>

          {/* Fixed Filter Toolbar */}
          <div className="shrink-0 space-y-2 border-b bg-muted/20 px-6 py-3">
            <div className="flex flex-wrap items-center gap-2">
              <div className="relative flex-1 min-w-[200px]">
                <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
                <Input
                  aria-label="搜索上游商品名称或 SKU"
                  placeholder="按商品名称、SKU、分类或发货方式关键字搜索…"
                  spellCheck={false}
                  autoComplete="off"
                  value={catalogSearch}
                  onChange={(e) => setCatalogSearch(e.target.value)}
                  className="bg-background pl-8"
                />
              </div>
              {catalogMode === 'all' && catalogSuppliersInList.length > 1 && (
                <div className="w-[180px] shrink-0">
                  <Select value={catalogSupplierFilter} onValueChange={setCatalogSupplierFilter}>
                    <SelectTrigger className="h-9 bg-background">
                      <SelectValue placeholder="全部货源" />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="all">全部货源</SelectItem>
                      {catalogSuppliersInList.map(([id, label]) => (
                        <SelectItem key={id} value={String(id)}>
                          {label}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              )}
              <div className="w-[150px] shrink-0">
                <Select
                  value={catalogSort}
                  onValueChange={(v) => setCatalogSort(v as typeof catalogSort)}
                >
                  <SelectTrigger className="h-9 bg-background text-xs">
                    <SelectValue placeholder="排序方式" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="default">默认排序</SelectItem>
                    <SelectItem value="price_asc">成本从低到高</SelectItem>
                    <SelectItem value="price_desc">成本从高到低</SelectItem>
                    <SelectItem value="stock_desc">库存从高到低</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="bg-background"
                disabled={catalogQuery.isFetching}
                onClick={() => setCatalogRefreshNonce((n) => n + 1)}
              >
                <RefreshCw className={`size-3.5 ${catalogQuery.isFetching ? 'animate-spin' : ''}`} />
                强制刷新上游
              </Button>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                {(
                  [
                    { key: 'all', label: `全部 (${catalogStats.total})` },
                    { key: 'in_stock', label: `有货 (${catalogStats.inStock})` },
                    { key: 'auto_only', label: `可自动秒发 (${catalogStats.autoDeliverable})` },
                    { key: 'out_of_stock', label: `缺货 (${catalogStats.outOfStock})` },
                    { key: 'unmapped', label: `未建规则 (${catalogStats.unmapped})` },
                  ] as const
                ).map((tab) => (
                  <Button
                    key={tab.key}
                    type="button"
                    size="sm"
                    variant={catalogFilter === tab.key ? 'default' : 'outline'}
                    className="h-7 px-2.5 text-xs"
                    onClick={() => setCatalogFilter(tab.key)}
                  >
                    {tab.label}
                  </Button>
                ))}
              </div>
              <span className="hidden sm:inline text-[11px] text-muted-foreground">
                提示：点击商品行可查看「如何发货」与上游完整参数
              </span>
            </div>

            {catalogQuery.data?.errors && catalogQuery.data.errors.length > 0 && (
              <Alert variant="destructive" className="py-2">
                <AlertCircle className="size-4" />
                <AlertDescription className="text-xs break-all">
                  部分货源拉取异常：{catalogQuery.data.errors.join('；')}
                </AlertDescription>
              </Alert>
            )}
          </div>

          {/* Scrollable Split Main Area */}
          <div className="flex flex-1 min-h-0 overflow-hidden">
            {/* Left: Independently Scrollable Catalog List */}
            <div
              className={cn(
                'flex-1 min-w-0 min-h-0 overflow-y-auto overflow-x-auto',
                activeDetailItem && 'hidden lg:block'
              )}
            >
              {catalogQuery.isLoading ? (
                <div className="space-y-2.5 p-5">
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                  <Skeleton className="h-12 w-full" />
                </div>
              ) : catalogQuery.isError || catalogQuery.data?.ok === false ? (
                <div className="p-6">
                  <Alert variant="destructive">
                    <AlertCircle className="size-4" />
                    <AlertDescription>
                      {catalogQuery.data?.error ||
                        errorMessage(catalogQuery.error, '拉取上游目录失败，请检查 API Key 与网络')}
                    </AlertDescription>
                  </Alert>
                </div>
              ) : filteredCatalog.length === 0 ? (
                <div className="p-10 text-center text-sm text-muted-foreground">
                  未找到匹配的上游商品
                </div>
              ) : (
                <table className="w-full caption-bottom text-sm">
                  <thead className="sticky top-0 z-10 bg-background/95 backdrop-blur-xs shadow-2xs [&_tr]:border-b">
                    <tr className="border-b">
                      <th className="text-muted-foreground h-10 px-4 text-left align-middle text-xs font-medium whitespace-nowrap">
                        商品名称 / SKU / 发货方式
                      </th>
                      <th className="text-muted-foreground h-10 px-3 text-right align-middle text-xs font-medium whitespace-nowrap">
                        上游成本
                      </th>
                      <th className="text-muted-foreground h-10 px-3 text-center align-middle text-xs font-medium whitespace-nowrap">
                        库存状态
                      </th>
                      <th className="text-muted-foreground h-10 px-4 text-right align-middle text-xs font-medium whitespace-nowrap">
                        操作
                      </th>
                    </tr>
                  </thead>
                  <tbody className="[&_tr:last-child]:border-0">
                    {pagedCatalog.map((item) => {
                      const outOfStock = item.in_stock === false || item.stock === 0
                      const resolvedSupplier =
                        catalogSupplier ??
                        suppliers.find((s) => s.id === item.supplier_id) ??
                        null
                      const mappedLocalSku =
                        (resolvedSupplier
                          ? mappedSkuMap.get(`${resolvedSupplier.id}::${item.sku}`)
                          : undefined) ?? mappedSkuMap.get(`::${item.sku}`)
                      const rowKey = `${item.supplier_id ?? resolvedSupplier?.id ?? 's'}-${item.sku}`
                      const isSelected =
                        selectedCatalogItem?.sku === item.sku &&
                        (selectedCatalogItem?.supplier_id ?? catalogSupplier?.id) ===
                          (item.supplier_id ?? resolvedSupplier?.id)
                      const delInfo = translateDeliveryType(item.delivery_type)

                      return (
                        <tr
                          key={rowKey}
                          onClick={() => selectCatalogItem(item)}
                          className={cn(
                            'border-b transition-colors cursor-pointer',
                            isSelected
                              ? 'bg-primary/10 hover:bg-primary/12'
                              : 'hover:bg-muted/50'
                          )}
                        >
                          <td className="px-4 py-2.5 align-middle max-w-[400px]">
                            <div className="flex items-start gap-2.5 min-w-0">
                              {item.image_url && (
                                <img
                                  src={item.image_url}
                                  alt=""
                                  loading="lazy"
                                  className="mt-0.5 size-8 shrink-0 rounded-md border bg-muted object-cover"
                                  onError={(e) => {
                                    e.currentTarget.style.display = 'none'
                                  }}
                                />
                              )}
                              <div className="min-w-0 flex-1">
                                <div className="truncate font-medium leading-snug" title={item.name}>
                                  {item.name}
                                </div>
                                <div className="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                                  <code
                                    className="max-w-[180px] truncate rounded bg-muted px-1 py-0.5 font-mono text-[11px]"
                                    title={item.sku}
                                  >
                                    {item.sku}
                                  </code>
                                  {catalogMode === 'all' && item.supplier_name && (
                                    <StatusBadge
                                      tone="neutral"
                                      label={item.supplier_name}
                                      className="text-[10px]"
                                    />
                                  )}
                                  {item.requires_email ? (
                                    <StatusBadge
                                      tone="warning"
                                      label="需买家邮箱"
                                      className="text-[10px]"
                                    />
                                  ) : delInfo ? (
                                    <StatusBadge
                                      tone="neutral"
                                      label={delInfo.label}
                                      className="text-[10px]"
                                    />
                                  ) : null}
                                  {mappedLocalSku && (
                                    <StatusBadge
                                      tone="success"
                                      dot
                                      label={`已建规则 · ${mappedLocalSku}`}
                                      className="text-[10px]"
                                    />
                                  )}
                                </div>
                              </div>
                            </div>
                          </td>
                          <td className="px-3 py-2.5 align-middle text-right tabular-nums whitespace-nowrap">
                            <div className="font-medium">
                              {item.price_cny !== null && item.price_cny !== undefined
                                ? formatCurrency(item.price_cny, 'CNY')
                                : item.price !== null && item.price !== undefined
                                  ? formatCurrency(item.price, item.currency || 'USD')
                                  : '—'}
                            </div>
                            {item.price !== null &&
                              item.price !== undefined &&
                              item.currency &&
                              item.currency !== 'CNY' && (
                                <div className="text-[11px] text-muted-foreground">
                                  {formatCurrency(item.price, item.currency)}
                                </div>
                              )}
                          </td>
                          <td className="px-3 py-2.5 align-middle text-center whitespace-nowrap">
                            {outOfStock ? (
                              <StatusBadge tone="danger" label="缺货" dot className="text-[11px]" />
                            ) : item.stock !== null && item.stock !== undefined ? (
                              <StatusBadge
                                tone="success"
                                label={`库存 ${item.stock}`}
                                dot
                                className="text-[11px]"
                              />
                            ) : (
                              <StatusBadge tone="success" label="有货" dot className="text-[11px]" />
                            )}
                          </td>
                          <td
                            className="px-4 py-2.5 align-middle text-right whitespace-nowrap"
                            onClick={(e) => e.stopPropagation()}
                          >
                            <div className="flex items-center justify-end gap-1">
                              <Button
                                type="button"
                                size="sm"
                                variant={isSelected ? 'secondary' : 'ghost'}
                                className="h-7 px-2 text-xs"
                                onClick={() => selectCatalogItem(item)}
                              >
                                <Info className="size-3.5" />
                                详情
                              </Button>
                              {onQuickCreateRule && resolvedSupplier && (
                                <Button
                                  type="button"
                                  size="sm"
                                  variant={mappedLocalSku ? 'ghost' : 'outline'}
                                  className="h-7 px-2 text-xs"
                                  disabled={isLocked(
                                    `sup:quickrule:${resolvedSupplier.id}:${item.sku}`
                                  )}
                                  onClick={() => handleQuickRule(resolvedSupplier, item)}
                                >
                                  <Plus className="size-3.5" />
                                  {mappedLocalSku ? '再建' : '建规则'}
                                </Button>
                              )}
                            </div>
                          </td>
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              )}
            </div>

            {/* Right: Independently Scrollable Product Detail & Delivery Explanation Panel */}
            {activeDetailItem && (() => {
              const detailSup = selectedSupplier
              const profile =
                activeDetailItem.delivery_profile ?? detailSup?.delivery_profile
              const deliveryAnalysis = analyzeDeliveryMode(activeDetailItem, profile)
              const delTypeMeta = translateDeliveryType(activeDetailItem.delivery_type)
              const outOfStock =
                activeDetailItem.in_stock === false || activeDetailItem.stock === 0
              const mappedLocalSku =
                (detailSup
                  ? mappedSkuMap.get(`${detailSup.id}::${activeDetailItem.sku}`)
                  : undefined) ?? mappedSkuMap.get(`::${activeDetailItem.sku}`)
              const costCny = resolveCostCny(activeDetailItem, profile)
              const suggestedPrice =
                costCny !== null ? Math.max(9.9, Math.ceil((costCny * 1.45 + 5) * 10) / 10) : null
              const simSellPrice =
                detailSellPrice.trim() !== '' && Number.isFinite(Number(detailSellPrice))
                  ? Math.max(0, Number(detailSellPrice))
                  : suggestedPrice
              const xianyuFee =
                simSellPrice !== null ? Math.min(60, Math.round(simSellPrice * 0.006 * 100) / 100) : null
              const estProfit =
                costCny !== null && simSellPrice !== null && xianyuFee !== null
                  ? Math.round((simSellPrice - xianyuFee - costCny) * 100) / 100
                  : null
              const estMarginPct =
                estProfit !== null && simSellPrice !== null && simSellPrice > 0
                  ? Math.round((estProfit / simSellPrice) * 1000) / 10
                  : null
              const rawEntries = activeDetailItem.raw
                ? Object.entries(activeDetailItem.raw).filter(
                    ([, v]) => v !== null && v !== undefined && String(v).trim() !== ''
                  )
                : []

              return (
                <aside className="flex flex-1 lg:flex-none lg:w-[430px] xl:w-[460px] shrink-0 flex-col min-h-0 border-l bg-muted/10 overflow-hidden">
                  {/* Detail Header */}
                  <div className="shrink-0 border-b bg-background px-4 py-3 space-y-2">
                    <div className="flex items-center justify-between gap-2">
                      <button
                        type="button"
                        onClick={() => setSelectedCatalogItem(null)}
                        className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground lg:hidden cursor-pointer"
                      >
                        <ArrowLeft className="size-3.5" />
                        返回商品列表
                      </button>
                      <span className="hidden lg:inline-flex items-center gap-1.5 text-xs font-semibold text-muted-foreground">
                        <Package className="size-3.5 text-primary" />
                        商品详情与发货说明
                      </span>
                      <div className="flex items-center gap-1">
                        {detailSup?.capabilities?.price_lookup && (
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            title="刷新上游单品实时详情"
                            disabled={liveDetailQuery.isFetching}
                            onClick={() => void liveDetailQuery.refetch()}
                          >
                            <RefreshCw
                              className={cn(
                                'size-3.5',
                                liveDetailQuery.isFetching && 'animate-spin'
                              )}
                            />
                          </Button>
                        )}
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          title="关闭详情面板"
                          onClick={() => setSelectedCatalogItem(null)}
                        >
                          <X className="size-3.5" />
                        </Button>
                      </div>
                    </div>

                    <div className="flex items-start gap-2.5 min-w-0">
                      {activeDetailItem.image_url && (
                        <img
                          src={activeDetailItem.image_url}
                          alt=""
                          className="size-11 shrink-0 rounded-lg border bg-muted object-cover"
                          onError={(e) => {
                            e.currentTarget.style.display = 'none'
                          }}
                        />
                      )}
                      <div className="min-w-0 flex-1 space-y-1">
                        <h3 className="text-sm font-semibold leading-snug break-words">
                          {activeDetailItem.name}
                        </h3>
                        <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                          <CopyableText
                            value={activeDetailItem.sku}
                            label="上游商品编号"
                            truncateMaxWidth="max-w-[190px]"
                            className="text-[11px] text-foreground"
                          />
                          {detailSup && (
                            <Badge variant="secondary" className="text-[10px]">
                              {detailSup.name}
                            </Badge>
                          )}
                          {liveDetailQuery.isFetching ? (
                            <span className="inline-flex items-center gap-1 text-muted-foreground">
                              <Loader2 className="size-3 animate-spin" />
                              同步实时详情…
                            </span>
                          ) : liveDetailQuery.isError ? (
                            <span
                              className="text-[10px] text-muted-foreground"
                              title={errorMessage(liveDetailQuery.error, '单品接口暂不可用，已展示目录快照')}
                            >
                              目录快照
                            </span>
                          ) : null}
                        </div>
                      </div>
                    </div>
                  </div>

                  {/* Detail Scrollable Body */}
                  <div className="flex-1 min-h-0 overflow-y-auto p-4 space-y-4">
                    {/* 1. Core Delivery Mechanism Card ("是怎么发货的") */}
                    <div
                      className={cn(
                        'rounded-xl border p-3.5 space-y-2.5',
                        deliveryAnalysis.tone === 'auto'
                          ? 'border-emerald-500/35 bg-emerald-500/[0.06]'
                          : deliveryAnalysis.tone === 'warning'
                            ? 'border-amber-500/40 bg-amber-500/[0.07]'
                            : 'border-border bg-card'
                      )}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5 text-xs font-semibold">
                          {deliveryAnalysis.tone === 'auto' ? (
                            <Zap className="size-3.5 text-emerald-600 dark:text-emerald-400" />
                          ) : deliveryAnalysis.tone === 'warning' ? (
                            <AlertTriangle className="size-3.5 text-amber-600 dark:text-amber-400" />
                          ) : (
                            <Truck className="size-3.5 text-primary" />
                          )}
                          <span>发货方式</span>
                        </div>
                        <StatusBadge
                          tone={
                            deliveryAnalysis.tone === 'auto'
                              ? 'success'
                              : deliveryAnalysis.tone === 'warning'
                                ? 'warning'
                                : 'neutral'
                          }
                          dot={deliveryAnalysis.tone !== 'manual'}
                          label={deliveryAnalysis.badge}
                          className="text-[10px]"
                        />
                      </div>

                      <div className="text-xs font-medium text-foreground">
                        {deliveryAnalysis.headline}
                      </div>
                      <p className="text-[11px] leading-relaxed text-muted-foreground">
                        {deliveryAnalysis.summary}
                      </p>

                      {delTypeMeta && (
                        <div className="rounded-lg border bg-background/80 px-2.5 py-2 text-[11px] space-y-0.5">
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-medium text-foreground">
                              上游发货类型：{delTypeMeta.label}
                            </span>
                            {activeDetailItem.delivery_type && (
                              <code className="rounded bg-muted px-1 py-0.5 font-mono text-[10px] text-muted-foreground">
                                {activeDetailItem.delivery_type}
                              </code>
                            )}
                          </div>
                          <div className="text-muted-foreground">{delTypeMeta.detail}</div>
                        </div>
                      )}

                      {(activeDetailItem.requires_email ||
                        (activeDetailItem.required_params &&
                          activeDetailItem.required_params.length > 0)) && (
                        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                          <span className="inline-flex items-center gap-1 text-[11px] font-medium text-amber-700 dark:text-amber-400">
                            <Mail className="size-3" />
                            所需买家参数：
                          </span>
                          {activeDetailItem.requires_email && (
                            <Badge variant="warning" className="text-[10px]">
                              买家邮箱 (email)
                            </Badge>
                          )}
                          {(activeDetailItem.required_params ?? []).map((param) => (
                            <Badge key={param} variant="outline" className="text-[10px] font-mono">
                              {param}
                            </Badge>
                          ))}
                        </div>
                      )}
                    </div>

                    {/* 2. Price, Stock & Interactive Margin Simulator */}
                    <div className="rounded-xl border bg-background p-3 space-y-2.5 text-xs">
                      <div className="grid grid-cols-3 gap-2">
                        <div>
                          <div className="text-[11px] text-muted-foreground">上游成本</div>
                          <div className="mt-1 font-semibold tabular-nums">
                            {costCny !== null ? formatPrice(costCny) : '—'}
                          </div>
                          {activeDetailItem.price !== null &&
                            activeDetailItem.price !== undefined &&
                            activeDetailItem.currency &&
                            activeDetailItem.currency !== 'CNY' && (
                              <div className="text-[10px] text-muted-foreground tabular-nums">
                                {formatCurrency(activeDetailItem.price, activeDetailItem.currency)}
                              </div>
                            )}
                        </div>
                        <div>
                          <div className="text-[11px] text-muted-foreground">上游库存</div>
                          <div className="mt-1">
                            {outOfStock ? (
                              <StatusBadge tone="danger" label="缺货" dot className="text-[10px]" />
                            ) : activeDetailItem.stock !== null &&
                              activeDetailItem.stock !== undefined ? (
                              <span className="font-semibold text-emerald-700 dark:text-emerald-400 tabular-nums">
                                {activeDetailItem.stock} 件
                              </span>
                            ) : (
                              <span className="font-semibold text-emerald-700 dark:text-emerald-400">
                                有货
                              </span>
                            )}
                          </div>
                        </div>
                        <div>
                          <div className="text-[11px] text-muted-foreground">预计单笔净利</div>
                          <div
                            className={cn(
                              'mt-1 font-semibold tabular-nums',
                              estProfit !== null && estProfit < 0
                                ? 'text-destructive'
                                : 'text-emerald-700 dark:text-emerald-400'
                            )}
                          >
                            {estProfit !== null
                              ? `${estProfit >= 0 ? '+' : ''}${formatPrice(estProfit)}`
                              : '—'}
                          </div>
                          {estMarginPct !== null && (
                            <div className="text-[10px] text-muted-foreground tabular-nums">
                              净利率 {estMarginPct}%
                            </div>
                          )}
                        </div>
                      </div>
                      {costCny !== null && (
                        <div className="flex items-center justify-between gap-2 border-t pt-2">
                          <label
                            htmlFor="detail-sim-price"
                            className="text-[11px] text-muted-foreground shrink-0"
                          >
                            试算闲鱼售价 ¥
                          </label>
                          <div className="flex items-center gap-1.5">
                            <Input
                              id="detail-sim-price"
                              type="number"
                              step="0.5"
                              min="0"
                              value={detailSellPrice}
                              onChange={(e) => setDetailSellPrice(e.target.value)}
                              className="h-7 w-24 text-right font-mono text-xs"
                            />
                            {xianyuFee !== null && (
                              <span className="text-[10px] text-muted-foreground tabular-nums shrink-0">
                                服务费 {formatPrice(xianyuFee)}
                              </span>
                            )}
                          </div>
                        </div>
                      )}
                    </div>

                    {/* 3. xyhub Automated Fulfillment Flow Breakdown */}
                    <div className="rounded-xl border bg-background p-3.5 space-y-2.5">
                      <div className="flex items-center gap-1.5 text-xs font-semibold">
                        <ShieldCheck className="size-3.5 text-primary" />
                        <span>本系统履约执行流程</span>
                      </div>
                      <ol className="space-y-2 text-[11px]">
                        <li className="flex items-start gap-2">
                          <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                            1
                          </span>
                          <div className="min-w-0">
                            <span className="font-medium text-foreground">买家付款命中规则：</span>
                            <span className="text-muted-foreground">
                              {mappedLocalSku
                                ? `已绑定本地发货规则「${mappedLocalSku}」`
                                : '尚未绑定本地规则，点击下方「一键建发货规则」即可启用'}
                            </span>
                          </div>
                        </li>
                        <li className="flex items-start gap-2">
                          <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                            2
                          </span>
                          <div className="min-w-0">
                            <span className="font-medium text-foreground">下单前风控熔断：</span>
                            <span className="text-muted-foreground">
                              {profile?.supports_price_lookup
                                ? '实时查价与库存校验（缺货/涨价倒挂自动拦截，不扣余额）'
                                : '当前货源未配置单品实时查价，按规则成本上限保护'}
                            </span>
                          </div>
                        </li>
                        <li className="flex items-start gap-2">
                          <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                            3
                          </span>
                          <div className="min-w-0">
                            <span className="font-medium text-foreground">上游 API 下单取货：</span>
                            <span className="text-muted-foreground">
                              {profile?.has_order_api ? (
                                <>
                                  调用{' '}
                                  <code className="rounded bg-muted px-1 font-mono text-[10px]">
                                    {profile.order_method || 'POST'} {profile.order_path}
                                  </code>
                                  {profile.content_path ? (
                                    <>
                                      ，提取字段{' '}
                                      <code className="rounded bg-muted px-1 font-mono text-[10px]">
                                        {profile.content_path}
                                      </code>
                                    </>
                                  ) : null}
                                  {profile.content_multi_path ? (
                                    <>
                                      （多件提取{' '}
                                      <code className="rounded bg-muted px-1 font-mono text-[10px]">
                                        {profile.content_multi_path}
                                      </code>
                                      ）
                                    </>
                                  ) : null}
                                  {profile.supports_order_lookup ? '，支持订单回查防丢单' : ''}
                                </>
                              ) : (
                                '未配置上游下单路径，需手动发货或配置 order.path'
                              )}
                            </span>
                          </div>
                        </li>
                        <li className="flex items-start gap-2">
                          <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full bg-primary/15 text-[10px] font-bold text-primary">
                            4
                          </span>
                          <div className="min-w-0">
                            <span className="font-medium text-foreground">自动交付买家：</span>
                            <span className="text-muted-foreground">
                              按话术模板将卡密/账号发送至闲鱼站内聊天，并自动触发虚拟发货确认。
                            </span>
                          </div>
                        </li>
                      </ol>
                    </div>

                    {/* 4. Upstream Delivery Instructions & Description */}
                    {activeDetailItem.delivery_instructions && (
                      <div className="rounded-xl border border-sky-500/30 bg-sky-500/[0.05] p-3.5 space-y-1.5">
                        <div className="flex items-center gap-1.5 text-xs font-semibold text-sky-800 dark:text-sky-300">
                          <FileText className="size-3.5" />
                          <span>上游发货 / 激活说明</span>
                        </div>
                        <div className="whitespace-pre-wrap break-words text-xs leading-relaxed text-foreground/90">
                          {activeDetailItem.delivery_instructions}
                        </div>
                      </div>
                    )}

                    {activeDetailItem.description && (
                      <div className="rounded-xl border bg-background p-3.5 space-y-1.5">
                        <div className="text-xs font-semibold">上游商品描述</div>
                        <div className="whitespace-pre-wrap break-words text-xs leading-relaxed text-muted-foreground">
                          {activeDetailItem.description}
                        </div>
                      </div>
                    )}

                    {/* 5. Structured Attributes */}
                    {(activeDetailItem.category ||
                      activeDetailItem.duration ||
                      activeDetailItem.region ||
                      activeDetailItem.warranty) && (
                      <div className="flex flex-wrap gap-1.5">
                        {activeDetailItem.category && (
                          <Badge variant="outline" className="text-[11px]">
                            分类：{activeDetailItem.category}
                          </Badge>
                        )}
                        {activeDetailItem.duration && (
                          <Badge variant="outline" className="text-[11px]">
                            时长：{activeDetailItem.duration}
                          </Badge>
                        )}
                        {activeDetailItem.region && (
                          <Badge variant="outline" className="text-[11px]">
                            区域：{activeDetailItem.region}
                          </Badge>
                        )}
                        {activeDetailItem.warranty && (
                          <Badge variant="outline" className="text-[11px]">
                            质保：{activeDetailItem.warranty}
                          </Badge>
                        )}
                      </div>
                    )}

                    {/* 6. Collapsible Raw Upstream Fields */}
                    {rawEntries.length > 0 && (
                      <div className="rounded-xl border bg-background overflow-hidden">
                        <button
                          type="button"
                          onClick={() => setShowRawFields((v) => !v)}
                          className="flex w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/40 cursor-pointer"
                        >
                          <span>上游接口返回全部字段 ({rawEntries.length})</span>
                          {showRawFields ? (
                            <ChevronDown className="size-3.5 text-muted-foreground" />
                          ) : (
                            <ChevronRight className="size-3.5 text-muted-foreground" />
                          )}
                        </button>
                        {showRawFields && (
                          <>
                            <Separator />
                            <div className="divide-y text-[11px]">
                              {rawEntries.map(([k, v]) => (
                                <div key={k} className="grid grid-cols-3 gap-2 px-3.5 py-2">
                                  <span className="truncate font-mono text-muted-foreground" title={k}>
                                    {k}
                                  </span>
                                  <span className="col-span-2 whitespace-pre-wrap break-all font-mono text-foreground">
                                    {formatRawValue(v)}
                                  </span>
                                </div>
                              ))}
                            </div>
                          </>
                        )}
                      </div>
                    )}
                  </div>

                  {/* Detail Sticky Footer */}
                  <div className="shrink-0 flex items-center gap-2 border-t bg-background px-4 py-3">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        void copyToClipboard(activeDetailItem.sku).then((ok) => {
                          if (ok) toast.success(`已复制 SKU：${activeDetailItem.sku}`)
                          else toast.error('复制失败')
                        })
                      }}
                    >
                      <Copy className="size-3.5" />
                      复制 SKU
                    </Button>
                    {onQuickCreateRule && detailSup && (
                      <Button
                        type="button"
                        size="sm"
                        className="flex-1"
                        disabled={isLocked(
                          `sup:quickrule:${detailSup.id}:${activeDetailItem.sku}`
                        )}
                        onClick={() => handleQuickRule(detailSup, activeDetailItem)}
                      >
                        <Plus className="size-3.5" />
                        {mappedLocalSku ? '再建一条发货规则' : '一键建发货规则'}
                      </Button>
                    )}
                  </div>
                </aside>
              )
            })()}
          </div>

          {/* Fixed Bottom Footer with 50-row Client Pagination */}
          <DialogFooter className="shrink-0 flex flex-wrap flex-row items-center justify-between gap-2 sm:justify-between border-t bg-background px-6 py-3">
            <span className="text-xs text-muted-foreground tabular-nums">
              {filteredCatalog.length > 0
                ? `显示第 ${safeCatalogPage * CATALOG_PAGE_SIZE + 1}-${Math.min(
                    (safeCatalogPage + 1) * CATALOG_PAGE_SIZE,
                    filteredCatalog.length
                  )} 条，共 ${filteredCatalog.length} / ${rawCatalogItems.length} 条上游商品`
                : `共 0 / ${rawCatalogItems.length} 条上游商品`}
              {catalogQuery.data?.fetched_at
                ? ` · 更新于 ${formatDateTime(catalogQuery.data.fetched_at)}`
                : ''}
            </span>
            <div className="flex flex-wrap items-center gap-2">
              {filteredCatalog.length > CATALOG_PAGE_SIZE && (
                <div className="flex items-center gap-1.5">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="min-h-8 px-2.5 text-xs"
                    disabled={safeCatalogPage <= 0}
                    onClick={() => setCatalogPage((p) => Math.max(0, p - 1))}
                  >
                    <ChevronLeft className="size-3.5" />
                    上一页
                  </Button>
                  <span className="px-1.5 text-xs font-medium text-muted-foreground tabular-nums">
                    {safeCatalogPage + 1} / {catalogTotalPages}
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="min-h-8 px-2.5 text-xs"
                    disabled={safeCatalogPage >= catalogTotalPages - 1}
                    onClick={() =>
                      setCatalogPage((p) => Math.min(catalogTotalPages - 1, p + 1))
                    }
                  >
                    下一页
                    <ChevronRight className="size-3.5" />
                  </Button>
                </div>
              )}
              <Button type="button" variant="outline" size="sm" onClick={closeCatalog}>
                关闭
              </Button>
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`删除货源「${deleteTarget?.name || ''}」？`}
        description={
          (deleteTarget?.product_count ?? 0) > 0
            ? `该货源当前关联了 ${deleteTarget?.product_count} 条发货规则。删除后这些规则将失去上游连接，确定继续吗？`
            : '删除后无法恢复，确定移除此上游货源吗？'
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`sup:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const target = deleteTarget
            void runLocked(`sup:del:${target.id}`, () =>
              deleteMutation.mutateAsync(target)
            )
          }
        }}
      />
    </div>
  )
}
