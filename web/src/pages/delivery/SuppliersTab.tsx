import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  AlertCircle,
  BookOpen,
  CheckCircle2,
  Eye,
  EyeOff,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Sparkles,
  Trash2,
  Wallet,
  Waypoints,
} from 'lucide-react'
import { toast } from 'sonner'
import { api, apiClient, buildQuery } from '@/lib/api'
import { errorMessage, formatCurrency, formatDateTime } from '@/lib/utils'
import type { SupplierInput, SupplierRecord } from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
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
import { ScrollArea } from '@/components/ui/scroll-area'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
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
}

interface CatalogResponse {
  ok: boolean
  supported?: boolean
  items: CatalogItem[]
  total?: number
  fetched_at?: string | null
  error?: string | null
}

interface SupplierTestResult {
  ok?: boolean
  status_code?: number | null
  latency_ms?: number | null
  balance?: { amount: number; currency: string } | null
  message?: string
  error?: string | null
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
  const [catalogSupplier, setCatalogSupplier] = React.useState<SupplierRecord | null>(null)
  const [catalogSearch, setCatalogSearch] = React.useState('')
  const [catalogRefreshNonce, setCatalogRefreshNonce] = React.useState(0)

  const catalogQuery = useQuery({
    queryKey: ['supplier-catalog', catalogSupplier?.id, catalogRefreshNonce],
    enabled: Boolean(catalogSupplier),
    queryFn: async () => {
      if (!catalogSupplier) return { ok: true, items: [] } as CatalogResponse
      return api<CatalogResponse>(
        `/suppliers/${catalogSupplier.id}/catalog${buildQuery({
          limit: 200,
          refresh: catalogRefreshNonce > 0 ? 'true' : undefined,
        })}`
      )
    },
  })

  const filteredCatalog = React.useMemo(() => {
    const items = catalogQuery.data?.items ?? []
    const q = catalogSearch.trim().toLowerCase()
    if (!q) return items
    return items.filter(
      (item) =>
        item.name.toLowerCase().includes(q) ||
        item.sku.toLowerCase().includes(q) ||
        (item.delivery_type || '').toLowerCase().includes(q)
    )
  }, [catalogQuery.data?.items, catalogSearch])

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
    setTestingId(sup.id)
    try {
      const res = (await apiClient.testSupplier(sup.id)) as unknown as SupplierTestResult
      setTestResults((prev) => ({ ...prev, [sup.id]: res }))
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
      if (res.ok === false) {
        toast.error(res.error || res.message || '货源连通性测试失败')
      } else {
        const balStr =
          res.balance && res.balance.amount !== undefined
            ? `余额 ${formatCurrency(res.balance.amount, res.balance.currency)}`
            : '连接正常'
        const latStr = res.latency_ms ? `（${res.latency_ms}ms）` : ''
        toast.success(`${sup.name}：${balStr}${latStr}`)
      }
    } catch (err) {
      toast.error(errorMessage(err, '测试货源连接失败'))
    } finally {
      setTestingId(null)
    }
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
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">上游货源管理</h2>
          <p className="text-xs text-muted-foreground">
            配置通用 HTTP 供货商，支持一键查余额、浏览实时目录与自动代发。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => void suppliersQuery.refetch()}
            disabled={suppliersQuery.isFetching}
          >
            <RefreshCw className={`size-3.5 ${suppliersQuery.isFetching ? 'animate-spin' : ''}`} />
            刷新
          </Button>
          <Button type="button" size="sm" onClick={openCreate}>
            <Plus className="size-4" />
            新增货源
          </Button>
        </div>
      </div>

      {suppliers.length === 0 ? (
        <EmptyState
          icon={Waypoints}
          title="尚未配置任何上游货源"
          description="添加通用 HTTP 货源后，发货规则即可启用自动代发、实时查价与倒挂熔断保护。"
          action={
            <Button type="button" onClick={openCreate}>
              <Plus className="size-4" />
              添加第一个货源
            </Button>
          }
        />
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {suppliers.map((sup) => {
            const testRes = testResults[sup.id]
            const isTesting = testingId === sup.id
            const statusTone =
              sup.last_status === 'ok'
                ? 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-400 border-emerald-500/30'
                : sup.last_status === 'error'
                  ? 'bg-destructive/12 text-destructive border-destructive/30'
                  : 'bg-muted text-muted-foreground'

            return (
              <Card key={sup.id} className="flex flex-col justify-between">
                <CardHeader className="pb-3">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center gap-2 flex-wrap">
                        <CardTitle className="text-base truncate">{sup.name}</CardTitle>
                        <Badge variant="outline" className="text-[11px]">
                          {sup.adapter_label || sup.adapter}
                        </Badge>
                        <Badge variant="outline" className={`text-[11px] ${statusTone}`}>
                          {sup.last_status === 'ok'
                            ? '状态正常'
                            : sup.last_status === 'error'
                              ? '连接异常'
                              : '未检测'}
                        </Badge>
                      </div>
                      <CardDescription className="truncate font-mono text-xs">
                        {sup.base_url}
                      </CardDescription>
                    </div>
                    <Switch
                      checked={Boolean(sup.enabled)}
                      onCheckedChange={(next) => toggleEnabledMutation.mutate({ id: sup.id, next })}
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
                          <span className="text-emerald-600 dark:text-emerald-400">已配置</span>
                        ) : (
                          <span className="text-amber-600 dark:text-amber-400">未配置</span>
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

                  {testRes && testRes.ok !== false && (
                    <div className="flex items-center gap-1.5 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1.5 text-xs text-emerald-700 dark:text-emerald-400">
                      <CheckCircle2 className="size-3.5 shrink-0" />
                      <span>
                        测试通过
                        {testRes.balance
                          ? ` · 余额 ${formatCurrency(testRes.balance.amount, testRes.balance.currency)}`
                          : ''}
                        {testRes.latency_ms ? ` · ${testRes.latency_ms}ms` : ''}
                      </span>
                    </div>
                  )}
                </CardContent>

                <CardFooter className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={isTesting}
                      onClick={() => void handleTestBalance(sup)}
                    >
                      {isTesting ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Activity className="size-3.5" />
                      )}
                      测余额
                    </Button>
                    {sup.capabilities?.catalog && (
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        onClick={() => {
                          setCatalogSupplier(sup)
                          setCatalogSearch('')
                          setCatalogRefreshNonce(0)
                        }}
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
                      onClick={() => openEdit(sup)}
                      title="编辑货源"
                    >
                      <Pencil className="size-3.5" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      className="text-destructive hover:text-destructive"
                      onClick={() => setDeleteTarget(sup)}
                      title="删除货源"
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
              <div className="space-y-1.5">
                <Label htmlFor="sup-name">货源名称 *</Label>
                <Input
                  id="sup-name"
                  placeholder="例如：主力 HTTP 货源"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </div>

              <div className="space-y-1.5">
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
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
              />
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <Label htmlFor="sup-key">API Key / Token</Label>
                {editing?.has_key && (
                  <Badge variant="outline" className="text-[11px] text-emerald-600">
                    已保存密钥（留空则保持不变）
                  </Badge>
                )}
              </div>
              <div className="relative">
                <Input
                  id="sup-key"
                  type={showKey ? 'text' : 'password'}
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
              <Switch checked={enabled} onCheckedChange={setEnabled} />
            </div>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setModalOpen(false)}>
              取消
            </Button>
            <Button
              type="button"
              disabled={!name.trim() || !baseUrl.trim() || saveMutation.isPending}
              onClick={() => saveMutation.mutate()}
            >
              {saveMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              {editing ? '保存修改' : '创建货源'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Live Upstream Catalog Browser Dialog */}
      <Dialog open={Boolean(catalogSupplier)} onOpenChange={(o) => !o && setCatalogSupplier(null)}>
        <DialogContent className="sm:max-w-4xl max-h-[85vh] flex flex-col">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <BookOpen className="size-4 text-primary" />
              实时上游商品目录 — {catalogSupplier?.name}
            </DialogTitle>
            <DialogDescription>
              实时查询上游 SKU 价格与库存；点击「建发货规则」可直接预填 SKU 并开启利润保护。
            </DialogDescription>
          </DialogHeader>

          <div className="flex flex-wrap items-center gap-2">
            <div className="relative flex-1 min-w-[200px]">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder="按商品名称、SKU 关键字搜索…"
                value={catalogSearch}
                onChange={(e) => setCatalogSearch(e.target.value)}
                className="pl-8"
              />
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={catalogQuery.isFetching}
              onClick={() => setCatalogRefreshNonce((n) => n + 1)}
            >
              <RefreshCw className={`size-3.5 ${catalogQuery.isFetching ? 'animate-spin' : ''}`} />
              强制刷新上游
            </Button>
          </div>

          <ScrollArea className="flex-1 min-h-[320px] max-h-[55vh] rounded-md border">
            {catalogQuery.isLoading ? (
              <div className="space-y-2 p-4">
                <Skeleton className="h-10 w-full" />
                <Skeleton className="h-10 w-full" />
                <Skeleton className="h-10 w-full" />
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
              <div className="p-8 text-center text-sm text-muted-foreground">
                未找到匹配的上游商品
              </div>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>商品名称 / SKU</TableHead>
                    <TableHead className="text-right">上游成本</TableHead>
                    <TableHead className="text-center">库存状态</TableHead>
                    <TableHead className="text-right">操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {filteredCatalog.map((item) => {
                    const outOfStock = item.in_stock === false || item.stock === 0
                    return (
                      <TableRow key={item.sku}>
                        <TableCell className="max-w-[360px]">
                          <div className="font-medium leading-snug">{item.name}</div>
                          <div className="mt-0.5 flex items-center gap-2 text-xs text-muted-foreground">
                            <code className="rounded bg-muted px-1 py-0.5">{item.sku}</code>
                            {item.requires_email && (
                              <Badge variant="outline" className="text-[10px]">
                                需买家邮箱
                              </Badge>
                            )}
                          </div>
                        </TableCell>
                        <TableCell className="text-right tabular-nums whitespace-nowrap">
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
                        </TableCell>
                        <TableCell className="text-center whitespace-nowrap">
                          {outOfStock ? (
                            <Badge variant="destructive" className="text-[11px]">
                              缺货
                            </Badge>
                          ) : item.stock !== null && item.stock !== undefined ? (
                            <Badge variant="outline" className="text-[11px] text-emerald-600">
                              库存 {item.stock}
                            </Badge>
                          ) : (
                            <Badge variant="outline" className="text-[11px] text-emerald-600">
                              有货
                            </Badge>
                          )}
                        </TableCell>
                        <TableCell className="text-right whitespace-nowrap">
                          {onQuickCreateRule && catalogSupplier && (
                            <Button
                              type="button"
                              size="sm"
                              variant="outline"
                              onClick={() => {
                                onQuickCreateRule(catalogSupplier, item)
                                setCatalogSupplier(null)
                              }}
                            >
                              <Sparkles className="size-3.5" />
                              建发货规则
                            </Button>
                          )}
                        </TableCell>
                      </TableRow>
                    )
                  })}
                </TableBody>
              </Table>
            )}
          </ScrollArea>

          <DialogFooter className="flex items-center justify-between sm:justify-between">
            <span className="text-xs text-muted-foreground">
              共 {filteredCatalog.length} 条商品
              {catalogQuery.data?.fetched_at
                ? ` · 更新于 ${formatDateTime(catalogQuery.data.fetched_at)}`
                : ''}
            </span>
            <Button type="button" variant="outline" onClick={() => setCatalogSupplier(null)}>
              关闭
            </Button>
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
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deleteTarget) deleteMutation.mutate(deleteTarget)
        }}
      />
    </div>
  )
}
