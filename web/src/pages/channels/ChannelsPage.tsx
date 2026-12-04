import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import {
  Ban,
  Calculator,
  CheckCircle2,
  Copy,
  ExternalLink,
  Globe,
  KeyRound,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Send,
  Ticket,
  Trash2,
  Webhook,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { copyToClipboard, errorMessage, formatDateTime, formatPercent, formatPrice } from '@/lib/utils'
import type { ChannelConfig, ChannelConfigInput, RedeemCode } from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { PageHeader } from '@/components/common/PageHeader'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ProfitCalculator } from './ProfitCalculator'

interface ChannelPreset {
  kind: 'sellauth' | 'digiseller' | 'inbound'
  code: string
  name: string
  method: string
  endpoint: string
  feeRate: number
  feeCapCny: number | null
  guide: string
}

const CHANNEL_PRESETS: ChannelPreset[] = [
  {
    kind: 'sellauth',
    code: 'sellauth',
    name: 'SellAuth Dynamic Delivery',
    method: 'POST',
    endpoint: '/api/webhooks/sellauth',
    feeRate: 0,
    feeCapCny: null,
    guide:
      '在 SellAuth 商品设置中选择 Dynamic Delivery Webhook，填入下方 URL 并将 Webhook Secret 配置为相同签名密钥；系统会自动校验签名、按 SKU 履约并返回发货内容。',
  },
  {
    kind: 'digiseller',
    code: 'digiseller',
    name: 'GGSel / Digiseller 自动发货',
    method: 'GET / POST',
    endpoint: '/api/webhooks/digiseller',
    feeRate: 0.12,
    feeCapCny: null,
    guide:
      '在 Digiseller 后台配置「通知 URL / 自定义交付接口」，填入下方 URL 并配置 API Key / Secret；买家付款后系统自动核验 unique_code 并交付商品。',
  },
  {
    kind: 'inbound',
    code: 'custom-card',
    name: '通用发卡网入站 Webhook',
    method: 'POST',
    endpoint: '/api/webhooks/inbound/{code}',
    feeRate: 0.006,
    feeCapCny: null,
    guide:
      '适用于独角数卡、异次元发卡、微店中转或自建商城。请求携带 Header `X-Webhook-Secret` 与 JSON `{order_no, sku_code, quantity}` 即可触发自动发卡。',
  },
]

const CHANNEL_LABELS = ['微店', '微信私域', '小红书', 'Telegram', '自建站']

export function ChannelsPage() {
  const qc = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()
  const activeTab = searchParams.get('tab') || 'integrations'

  const baseOrigin =
    typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8080'

  const channelsQuery = useQuery({
    queryKey: ['channels'],
    queryFn: apiClient.listChannels,
  })

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
  })

  const [codeStatusFilter, setCodeStatusFilter] = React.useState<string>('all')
  const [codeProductFilter, setCodeProductFilter] = React.useState<string>('all')

  const codesQuery = useQuery({
    queryKey: ['redeem-codes', codeStatusFilter, codeProductFilter],
    queryFn: () =>
      apiClient.listRedeemCodes({
        status: codeStatusFilter === 'all' ? undefined : codeStatusFilter,
        product_id: codeProductFilter === 'all' ? undefined : Number(codeProductFilter),
        limit: 200,
      }),
  })

  const channels = channelsQuery.data ?? []
  const products = productsQuery.data ?? []
  const codes = codesQuery.data ?? []

  // Channel modal state
  const [chModalOpen, setChModalOpen] = React.useState(false)
  const [editingCh, setEditingCh] = React.useState<ChannelConfig | null>(null)
  const [chCode, setChCode] = React.useState('')
  const [chName, setChName] = React.useState('')
  const [chKind, setChKind] = React.useState<string>('sellauth')
  const [chSecret, setChSecret] = React.useState('')
  const [chApiKey, setChApiKey] = React.useState('')
  const [chFeeRate, setChFeeRate] = React.useState('0')
  const [chFeeCap, setChFeeCap] = React.useState('')
  const [chEnabled, setChEnabled] = React.useState(true)
  const [deleteChTarget, setDeleteChTarget] = React.useState<ChannelConfig | null>(null)
  const [testingCode, setTestingCode] = React.useState<string | null>(null)

  // Redeem code batch generator state
  const [genProductId, setGenProductId] = React.useState<string>('')
  const [genCount, setGenCount] = React.useState('10')
  const [genChannel, setGenChannel] = React.useState('微店')
  const [genPrice, setGenPrice] = React.useState('')
  const [genExpiresDays, setGenExpiresDays] = React.useState('30')
  const [lastBatch, setLastBatch] = React.useState<RedeemCode[]>([])
  const [revokeTarget, setRevokeTarget] = React.useState<RedeemCode | null>(null)

  React.useEffect(() => {
    if (!genProductId && products.length > 0) {
      setGenProductId(String(products[0].id))
      setGenPrice(String(products[0].default_price_cny || ''))
    }
  }, [products, genProductId])

  const openChannelModal = (presetOrExisting?: ChannelPreset | ChannelConfig) => {
    if (presetOrExisting && 'id' in presetOrExisting) {
      setEditingCh(presetOrExisting)
      setChCode(presetOrExisting.code)
      setChName(presetOrExisting.name)
      setChKind(presetOrExisting.kind)
      setChSecret('')
      setChApiKey('')
      setChFeeRate(String((presetOrExisting.fee_rate || 0) * 100))
      setChFeeCap(
        presetOrExisting.fee_cap_cny !== null && presetOrExisting.fee_cap_cny !== undefined
          ? String(presetOrExisting.fee_cap_cny)
          : ''
      )
      setChEnabled(Boolean(presetOrExisting.enabled))
    } else if (presetOrExisting) {
      setEditingCh(null)
      setChCode(presetOrExisting.code)
      setChName(presetOrExisting.name)
      setChKind(presetOrExisting.kind)
      setChSecret('')
      setChApiKey('')
      setChFeeRate(String(presetOrExisting.feeRate * 100))
      setChFeeCap(presetOrExisting.feeCapCny !== null ? String(presetOrExisting.feeCapCny) : '')
      setChEnabled(true)
    } else {
      setEditingCh(null)
      setChCode('')
      setChName('')
      setChKind('inbound')
      setChSecret('')
      setChApiKey('')
      setChFeeRate('0.6')
      setChFeeCap('')
      setChEnabled(true)
    }
    setChModalOpen(true)
  }

  const saveChannelMutation = useMutation({
    mutationFn: () => {
      const payload: ChannelConfigInput = {
        code: chCode.trim(),
        name: chName.trim(),
        kind: chKind,
        enabled: chEnabled,
        fee_rate: (Number(chFeeRate) || 0) / 100,
        fee_cap_cny: chFeeCap.trim() ? Number(chFeeCap) : null,
        ...(chSecret.trim() ? { secret: chSecret.trim() } : {}),
        ...(chApiKey.trim() ? { api_key: chApiKey.trim() } : {}),
      }
      return editingCh
        ? apiClient.patchChannel(editingCh.id, payload)
        : apiClient.createChannel(payload)
    },
    onSuccess: () => {
      toast.success(editingCh ? '渠道配置已更新' : '渠道已创建')
      setChModalOpen(false)
      void qc.invalidateQueries({ queryKey: ['channels'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存渠道配置失败')),
  })

  const deleteChannelMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteChannel(id),
    onSuccess: () => {
      toast.success('渠道已删除')
      setDeleteChTarget(null)
      void qc.invalidateQueries({ queryKey: ['channels'] })
    },
    onError: (err) => toast.error(errorMessage(err, '删除渠道失败')),
  })

  const toggleChannelMutation = useMutation({
    mutationFn: ({ id, enabled }: { id: number; enabled: boolean }) =>
      apiClient.patchChannel(id, { enabled }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['channels'] }),
    onError: (err) => toast.error(errorMessage(err, '切换渠道状态失败')),
  })

  const genCodesMutation = useMutation({
    mutationFn: () =>
      apiClient.createRedeemCodes({
        product_id: Number(genProductId),
        count: Math.min(200, Math.max(1, Math.floor(Number(genCount) || 1))),
        channel: genChannel.trim() || '微店',
        price_cny: genPrice.trim() ? Number(genPrice) : undefined,
        expires_in_days: genExpiresDays.trim() ? Number(genExpiresDays) : null,
      }),
    onSuccess: (res) => {
      setLastBatch(res.codes || [])
      toast.success(`成功生成 ${res.count} 个自助兑换码`)
      void qc.invalidateQueries({ queryKey: ['redeem-codes'] })
    },
    onError: (err) => toast.error(errorMessage(err, '生成兑换码失败')),
  })

  const revokeCodeMutation = useMutation({
    mutationFn: (id: number) => apiClient.revokeRedeemCode(id),
    onSuccess: () => {
      toast.success('兑换码已作废')
      setRevokeTarget(null)
      void qc.invalidateQueries({ queryKey: ['redeem-codes'] })
    },
    onError: (err) => toast.error(errorMessage(err, '作废兑换码失败')),
  })

  const resolveWebhookUrl = (ch: ChannelConfig) => {
    if (ch.webhook_url) {
      return ch.webhook_url.startsWith('http') ? ch.webhook_url : `${baseOrigin}${ch.webhook_url}`
    }
    if (ch.kind === 'sellauth') return `${baseOrigin}/api/webhooks/sellauth`
    if (ch.kind === 'digiseller') return `${baseOrigin}/api/webhooks/digiseller`
    return `${baseOrigin}/api/webhooks/inbound/${encodeURIComponent(ch.code)}`
  }

  const handleTestWebhook = async (url: string, code: string) => {
    setTestingCode(code)
    try {
      const res = await fetch(url, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ dry_run: true, test: true, order_no: `TEST-${Date.now()}` }),
      })
      const text = await res.text()
      if (res.ok) {
        toast.success(`Webhook 连通正常（HTTP ${res.status}）`)
      } else if (res.status === 401 || res.status === 403) {
        toast.info(`端点可达，已触发安全鉴权拦截（HTTP ${res.status}），配置密钥后即可正常接收`)
      } else {
        toast.warning(`端点响应 HTTP ${res.status}：${text.slice(0, 120)}`)
      }
    } catch (err) {
      toast.error(errorMessage(err, 'Webhook 连通测试失败'))
    } finally {
      setTestingCode(null)
    }
  }

  const copyText = async (text: string, msg: string) => {
    const ok = await copyToClipboard(text)
    if (ok) toast.success(msg)
    else toast.error('复制失败，请手动复制')
  }

  const redeemUrl = `${baseOrigin}/redeem`
  const productNameMap = React.useMemo(() => {
    const m = new Map<number, string>()
    for (const p of products) m.set(p.id, p.name)
    return m
  }, [products])

  return (
    <div className="space-y-6">
      <PageHeader
        title="全渠道履约中枢"
        description="统一接入 SellAuth、GGSel/Digiseller、通用发卡网 Webhook，生成微店/私域自助兑换码，并测算全渠道套利利润。"
        actions={
          <Button type="button" variant="outline" size="sm" asChild>
            <a href={redeemUrl} target="_blank" rel="noreferrer">
              <ExternalLink className="size-3.5" />
              打开买家提卡页 (/redeem)
            </a>
          </Button>
        }
      />

      <Tabs
        value={activeTab}
        onValueChange={(next) => {
          const p = new URLSearchParams(searchParams)
          p.set('tab', next)
          setSearchParams(p, { replace: true })
        }}
        className="space-y-4"
      >
        <TabsList className="grid w-full max-w-xl grid-cols-3">
          <TabsTrigger value="integrations" className="gap-1.5">
            <Webhook className="size-3.5" />
            <span>渠道接入</span>
          </TabsTrigger>
          <TabsTrigger value="redeem" className="gap-1.5">
            <Ticket className="size-3.5" />
            <span>兑换码提卡</span>
          </TabsTrigger>
          <TabsTrigger value="calculator" className="gap-1.5">
            <Calculator className="size-3.5" />
            <span>利润计算器</span>
          </TabsTrigger>
        </TabsList>

        {/* TAB 1: Channel Webhook Integrations */}
        <TabsContent value="integrations" className="space-y-5">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <h2 className="text-base font-semibold">Webhook 渠道预设与已配置渠道</h2>
              <p className="text-xs text-muted-foreground">
                一键配置 SellAuth / Digiseller / 通用发卡网入站回调，所有渠道共享同一套库存与上游货源。
              </p>
            </div>
            <Button type="button" size="sm" onClick={() => openChannelModal()}>
              <Plus className="size-4" />
              新增入站渠道
            </Button>
          </div>

          {/* Preset Quick-Setup Guides */}
          <div className="grid gap-4 lg:grid-cols-3">
            {CHANNEL_PRESETS.map((preset) => {
              const existing = channels.find(
                (c) => c.kind === preset.kind || c.code === preset.code
              )
              const fullUrl = existing
                ? resolveWebhookUrl(existing)
                : `${baseOrigin}${preset.endpoint}`

              return (
                <Card key={preset.kind} className="flex flex-col justify-between">
                  <CardHeader className="pb-3">
                    <div className="flex items-start justify-between gap-2">
                      <div className="space-y-1">
                        <CardTitle className="text-sm flex items-center gap-2">
                          <Globe className="size-4 text-primary" />
                          {preset.name}
                        </CardTitle>
                        <div className="flex items-center gap-1.5">
                          <Badge variant="outline" className="text-[10px] font-mono">
                            {preset.method}
                          </Badge>
                          <Badge
                            variant={existing?.enabled ? 'default' : 'secondary'}
                            className="text-[10px]"
                          >
                            {existing
                              ? existing.enabled
                                ? '已启用'
                                : '已停用'
                              : '未配置'}
                          </Badge>
                        </div>
                      </div>
                      {existing && (
                        <Switch
                          checked={Boolean(existing.enabled)}
                          onCheckedChange={(enabled) =>
                            toggleChannelMutation.mutate({ id: existing.id, enabled })
                          }
                        />
                      )}
                    </div>
                  </CardHeader>

                  <CardContent className="space-y-3 pb-3">
                    <div className="space-y-1">
                      <div className="text-[11px] font-medium text-muted-foreground">
                        Webhook 回调地址
                      </div>
                      <div className="flex items-center gap-1.5">
                        <code className="flex-1 truncate rounded-md border bg-muted/50 px-2 py-1.5 text-[11px]">
                          {fullUrl}
                        </code>
                        <Button
                          type="button"
                          variant="outline"
                          size="icon-sm"
                          onClick={() => void copyText(fullUrl, 'Webhook 地址已复制')}
                          title="复制地址"
                        >
                          <Copy className="size-3.5" />
                        </Button>
                      </div>
                    </div>

                    <p className="text-xs leading-relaxed text-muted-foreground">{preset.guide}</p>

                    {existing && (
                      <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                        <span>
                          密钥：
                          <strong className="text-foreground">
                            {existing.has_secret ? '已配置' : '未设'}
                          </strong>
                        </span>
                        <span>·</span>
                        <span>
                          费率：
                          <strong className="text-foreground">
                            {formatPercent((existing.fee_rate || 0) * 100)}
                          </strong>
                        </span>
                      </div>
                    )}
                  </CardContent>

                  <CardFooter className="flex items-center justify-between gap-2 border-t pt-3">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={testingCode === preset.code}
                      onClick={() => void handleTestWebhook(fullUrl, preset.code)}
                    >
                      {testingCode === preset.code ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Send className="size-3.5" />
                      )}
                      测试连通
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant={existing ? 'secondary' : 'default'}
                      onClick={() => openChannelModal(existing ?? preset)}
                    >
                      <KeyRound className="size-3.5" />
                      {existing ? '修改密钥 / 费率' : '立即配置'}
                    </Button>
                  </CardFooter>
                </Card>
              )
            })}
          </div>

          {/* All Configured Channels Table */}
          {channelsQuery.isLoading ? (
            <Skeleton className="h-40 w-full rounded-xl" />
          ) : channels.length > 0 ? (
            <Card>
              <CardHeader className="pb-2">
                <CardTitle className="text-sm">已保存渠道列表 ({channels.length})</CardTitle>
              </CardHeader>
              <CardContent className="p-0">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>渠道名称 / Code</TableHead>
                      <TableHead>类型</TableHead>
                      <TableHead>Webhook 地址</TableHead>
                      <TableHead className="text-right">费率</TableHead>
                      <TableHead className="text-center">启用</TableHead>
                      <TableHead className="text-right">操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {channels.map((ch) => {
                      const url = resolveWebhookUrl(ch)
                      return (
                        <TableRow key={ch.id}>
                          <TableCell>
                            <div className="font-medium">{ch.name}</div>
                            <code className="text-xs text-muted-foreground">{ch.code}</code>
                          </TableCell>
                          <TableCell>
                            <Badge variant="outline" className="text-[11px]">
                              {ch.kind}
                            </Badge>
                          </TableCell>
                          <TableCell className="max-w-[260px]">
                            <div className="flex items-center gap-1">
                              <code className="truncate text-xs text-muted-foreground">{url}</code>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                onClick={() => void copyText(url, 'Webhook 地址已复制')}
                              >
                                <Copy className="size-3" />
                              </Button>
                            </div>
                          </TableCell>
                          <TableCell className="text-right tabular-nums text-xs">
                            {formatPercent((ch.fee_rate || 0) * 100)}
                            {ch.fee_cap_cny ? ` (封顶¥${ch.fee_cap_cny})` : ''}
                          </TableCell>
                          <TableCell className="text-center">
                            <Switch
                              checked={Boolean(ch.enabled)}
                              onCheckedChange={(enabled) =>
                                toggleChannelMutation.mutate({ id: ch.id, enabled })
                              }
                            />
                          </TableCell>
                          <TableCell className="text-right whitespace-nowrap">
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              onClick={() => openChannelModal(ch)}
                            >
                              <Pencil className="size-3.5" />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              className="text-destructive hover:text-destructive"
                              onClick={() => setDeleteChTarget(ch)}
                            >
                              <Trash2 className="size-3.5" />
                            </Button>
                          </TableCell>
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          ) : null}
        </TabsContent>

        {/* TAB 2: Redeem Codes Generator & Manager */}
        <TabsContent value="redeem" className="space-y-5">
          <Card>
            <CardHeader className="pb-3">
              <CardTitle className="flex items-center gap-2 text-base">
                <Ticket className="size-4 text-primary" />
                批量生成自助兑换码 (XY-XXXX-XXXX-XXXX)
              </CardTitle>
              <CardDescription>
                适用于微店、微信私域、小红书等无 API 渠道：买家付款后发送兑换码，买家前往{' '}
                <code className="rounded bg-muted px-1 py-0.5">{redeemUrl}</code> 自助提卡。
              </CardDescription>
            </CardHeader>
            <CardContent className="space-y-4">
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-5">
                <div className="space-y-1.5 lg:col-span-2">
                  <Label htmlFor="gen-product">发货商品规则 *</Label>
                  <Select
                    value={genProductId}
                    onValueChange={(val) => {
                      setGenProductId(val)
                      const p = products.find((x) => String(x.id) === val)
                      if (p) setGenPrice(String(p.default_price_cny || ''))
                    }}
                  >
                    <SelectTrigger id="gen-product">
                      <SelectValue placeholder="选择关联的商品规则" />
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
                  <Label htmlFor="gen-channel">渠道标签</Label>
                  <Select value={genChannel} onValueChange={setGenChannel}>
                    <SelectTrigger id="gen-channel">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {CHANNEL_LABELS.map((c) => (
                        <SelectItem key={c} value={c}>
                          {c}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>

                <div className="space-y-1.5">
                  <Label htmlFor="gen-count">生成数量 (1-200)</Label>
                  <Input
                    id="gen-count"
                    type="number"
                    min="1"
                    max="200"
                    value={genCount}
                    onChange={(e) => setGenCount(e.target.value)}
                  />
                </div>

                <div className="space-y-1.5">
                  <Label htmlFor="gen-price">单价 (CNY)</Label>
                  <Input
                    id="gen-price"
                    type="number"
                    step="0.01"
                    min="0"
                    placeholder="用于利润统计"
                    value={genPrice}
                    onChange={(e) => setGenPrice(e.target.value)}
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                  <span>有效期（天，留空永不过期）：</span>
                  <Input
                    type="number"
                    min="1"
                    value={genExpiresDays}
                    onChange={(e) => setGenExpiresDays(e.target.value)}
                    className="h-7 w-20 text-xs"
                  />
                </div>
                <Button
                  type="button"
                  disabled={!genProductId || genCodesMutation.isPending}
                  onClick={() => genCodesMutation.mutate()}
                >
                  {genCodesMutation.isPending ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Plus className="size-4" />
                  )}
                  立即批量生成
                </Button>
              </div>

              {lastBatch.length > 0 && (
                <Alert className="border-emerald-500/40 bg-emerald-500/10">
                  <CheckCircle2 className="size-4 text-emerald-600" />
                  <AlertTitle className="flex flex-wrap items-center justify-between gap-2 text-emerald-800 dark:text-emerald-300">
                    <span>刚生成 {lastBatch.length} 个兑换码</span>
                    <div className="flex items-center gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          void copyText(
                            lastBatch.map((c) => c.code).join('\n'),
                            '已复制全部兑换码'
                          )
                        }
                      >
                        <Copy className="size-3" />
                        复制全部兑换码
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        onClick={() =>
                          void copyText(
                            lastBatch
                              .map((c) => `兑换码：${c.code}  提卡地址：${redeemUrl}?code=${c.code}`)
                              .join('\n'),
                            '已复制兑换码 + 买家提卡链接'
                          )
                        }
                      >
                        <Copy className="size-3" />
                        复制兑换码 + /redeem 链接
                      </Button>
                    </div>
                  </AlertTitle>
                  <AlertDescription className="mt-2">
                    <pre className="max-h-32 overflow-auto rounded-md border bg-background/80 p-2 font-mono text-xs text-foreground">
                      {lastBatch.map((c) => c.code).join('\n')}
                    </pre>
                  </AlertDescription>
                </Alert>
              )}
            </CardContent>
          </Card>

          {/* Redeem Codes List */}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-2">
              <Select value={codeProductFilter} onValueChange={setCodeProductFilter}>
                <SelectTrigger className="w-52">
                  <SelectValue placeholder="按商品筛选" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部商品</SelectItem>
                  {products.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <Select value={codeStatusFilter} onValueChange={setCodeStatusFilter}>
                <SelectTrigger className="w-36">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="unused">未使用</SelectItem>
                  <SelectItem value="redeemed">已核销</SelectItem>
                  <SelectItem value="revoked">已作废</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => void codesQuery.refetch()}
              disabled={codesQuery.isFetching}
            >
              <RefreshCw className={`size-3.5 ${codesQuery.isFetching ? 'animate-spin' : ''}`} />
              刷新
            </Button>
          </div>

          {codesQuery.isLoading ? (
            <Skeleton className="h-56 w-full rounded-xl" />
          ) : codes.length === 0 ? (
            <EmptyState
              icon={Ticket}
              title="暂无兑换码记录"
              description="在上方选择商品与渠道后即可一键批量生成兑换码。"
            />
          ) : (
            <Card>
              <CardContent className="p-0">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>兑换码</TableHead>
                      <TableHead>关联商品</TableHead>
                      <TableHead>渠道</TableHead>
                      <TableHead className="text-right">售价</TableHead>
                      <TableHead>状态</TableHead>
                      <TableHead>核销 / 创建时间</TableHead>
                      <TableHead className="text-right">操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {codes.map((c) => (
                      <TableRow key={c.id}>
                        <TableCell className="font-mono text-xs font-medium">{c.code}</TableCell>
                        <TableCell className="max-w-[200px] truncate text-sm">
                          {c.product_name || productNameMap.get(c.product_id) || `商品#${c.product_id}`}
                        </TableCell>
                        <TableCell>
                          <Badge variant="outline" className="text-[11px]">
                            {c.channel || 'redeem'}
                          </Badge>
                        </TableCell>
                        <TableCell className="text-right tabular-nums text-xs">
                          {formatPrice(c.price_cny)}
                        </TableCell>
                        <TableCell>
                          {c.status === 'unused' ? (
                            <Badge
                              variant="outline"
                              className="border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400 text-[11px]"
                            >
                              未使用
                            </Badge>
                          ) : c.status === 'redeemed' ? (
                            <Badge variant="secondary" className="text-[11px]">
                              已核销
                            </Badge>
                          ) : (
                            <Badge variant="destructive" className="text-[11px]">
                              已作废
                            </Badge>
                          )}
                        </TableCell>
                        <TableCell className="text-xs text-muted-foreground whitespace-nowrap">
                          {c.status === 'redeemed'
                            ? `核销于 ${formatDateTime(c.redeemed_at)}`
                            : formatDateTime(c.created_at)}
                        </TableCell>
                        <TableCell className="text-right whitespace-nowrap">
                          <div className="flex items-center justify-end gap-1">
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              onClick={() =>
                                void copyText(
                                  `${redeemUrl}?code=${c.code}`,
                                  '已复制买家专属提卡链接'
                                )
                              }
                              title="复制提卡链接"
                            >
                              <Copy className="size-3.5" />
                            </Button>
                            {c.status === 'unused' && (
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                className="text-destructive hover:text-destructive"
                                onClick={() => setRevokeTarget(c)}
                                title="作废此兑换码"
                              >
                                <Ban className="size-3.5" />
                              </Button>
                            )}
                          </div>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          )}
        </TabsContent>

        {/* TAB 3: Profit Calculator */}
        <TabsContent value="calculator">
          <ProfitCalculator />
        </TabsContent>
      </Tabs>

      {/* Channel Create / Edit Dialog */}
      <Dialog open={chModalOpen} onOpenChange={setChModalOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{editingCh ? `编辑渠道：${editingCh.name}` : '配置销售渠道'}</DialogTitle>
            <DialogDescription>
              配置 Webhook 鉴权密钥与渠道费率，系统将自动计入全渠道利润报表。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="ch-code">渠道标识 (Code) *</Label>
                <Input
                  id="ch-code"
                  placeholder="例如：sellauth / weidian"
                  value={chCode}
                  disabled={Boolean(editingCh)}
                  onChange={(e) => setChCode(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="ch-kind">渠道协议</Label>
                <Select value={chKind} onValueChange={setChKind}>
                  <SelectTrigger id="ch-kind">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="sellauth">SellAuth Dynamic Delivery</SelectItem>
                    <SelectItem value="digiseller">GGSel / Digiseller</SelectItem>
                    <SelectItem value="inbound">通用入站 Webhook (inbound)</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="ch-name">渠道显示名称 *</Label>
              <Input
                id="ch-name"
                placeholder="例如：SellAuth 独立站"
                value={chName}
                onChange={(e) => setChName(e.target.value)}
              />
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="ch-secret">
                  Webhook 签名密钥 {editingCh?.has_secret ? '(留空不变)' : ''}
                </Label>
                <Input
                  id="ch-secret"
                  type="password"
                  placeholder={editingCh?.has_secret ? '••••••••' : '输入回调验签 Secret'}
                  value={chSecret}
                  onChange={(e) => setChSecret(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="ch-apikey">
                  API Key (可选) {editingCh?.has_api_key ? '(留空不变)' : ''}
                </Label>
                <Input
                  id="ch-apikey"
                  type="password"
                  placeholder={editingCh?.has_api_key ? '••••••••' : 'Digiseller / 渠道 API Key'}
                  value={chApiKey}
                  onChange={(e) => setChApiKey(e.target.value)}
                />
              </div>
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="ch-fee">平台手续费率 (%)</Label>
                <Input
                  id="ch-fee"
                  type="number"
                  step="0.1"
                  min="0"
                  max="50"
                  value={chFeeRate}
                  onChange={(e) => setChFeeRate(e.target.value)}
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="ch-cap">单笔封顶费用 (CNY，选填)</Label>
                <Input
                  id="ch-cap"
                  type="number"
                  step="1"
                  placeholder="无封顶留空"
                  value={chFeeCap}
                  onChange={(e) => setChFeeCap(e.target.value)}
                />
              </div>
            </div>

            <div className="flex items-center justify-between rounded-lg border px-3 py-2">
              <span className="text-sm font-medium">启用该渠道</span>
              <Switch checked={chEnabled} onCheckedChange={setChEnabled} />
            </div>
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setChModalOpen(false)}>
              取消
            </Button>
            <Button
              type="button"
              disabled={!chCode.trim() || !chName.trim() || saveChannelMutation.isPending}
              onClick={() => saveChannelMutation.mutate()}
            >
              {saveChannelMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              保存渠道
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteChTarget)}
        onOpenChange={(o) => !o && setDeleteChTarget(null)}
        title={`删除渠道「${deleteChTarget?.name || ''}」？`}
        description="删除后该渠道的 Webhook 回调将被拒绝，历史订单记录仍会保留。"
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteChannelMutation.isPending}
        onConfirm={() => {
          if (deleteChTarget) deleteChannelMutation.mutate(deleteChTarget.id)
        }}
      />

      <ConfirmDialog
        open={Boolean(revokeTarget)}
        onOpenChange={(o) => !o && setRevokeTarget(null)}
        title="作废该兑换码？"
        description={`确定作废兑换码 ${revokeTarget?.code || ''} 吗？作废后买家将无法使用该码提取商品。`}
        confirmLabel="确认作废"
        variant="destructive"
        loading={revokeCodeMutation.isPending}
        onConfirm={() => {
          if (revokeTarget) revokeCodeMutation.mutate(revokeTarget.id)
        }}
      />
    </div>
  )
}
