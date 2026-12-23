import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import {
  Ban,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  ExternalLink,
  KeyRound,
  Loader2,
  Pencil,
  Plus,
  RefreshCw,
  Send,
  Ticket,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import {
  copyToClipboard,
  errorMessage,
  formatDateTime,
  formatPercent,
  formatPrice,
} from '@/lib/utils'
import type { ChannelConfig, ChannelConfigInput, RedeemCode } from '@/types/index'
import { Button } from '@/components/ui/button'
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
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
    name: 'SellAuth 海外独立站',
    method: 'POST',
    endpoint: '/api/webhooks/sellauth',
    feeRate: 0,
    feeCapCny: null,
    guide:
      '在 SellAuth 商品设置中选择 Dynamic Delivery Webhook，填入回调地址与签名密钥；买家付款后自动从本地卡密库或代发货源发货。',
  },
  {
    kind: 'digiseller',
    code: 'digiseller',
    name: 'GGSel / Digiseller',
    method: 'GET / POST',
    endpoint: '/api/webhooks/digiseller',
    feeRate: 0.12,
    feeCapCny: null,
    guide:
      '在 Digiseller 后台配置通知 URL / 自定义交付接口，填入回调地址与 API Key / Secret，买家付款后自动核验交付。',
  },
  {
    kind: 'inbound',
    code: 'custom-card',
    name: '通用发卡网 / 自建站对接',
    method: 'POST',
    endpoint: '/api/webhooks/inbound/{code}',
    feeRate: 0.006,
    feeCapCny: null,
    guide:
      '兼容独角数卡、异次元发卡与自建站。携带请求头 X-Webhook-Secret 与 JSON {order_no, sku_code, quantity} 即可触发自动取卡。',
  },
]

const CHANNEL_LABELS = ['微店', '微信私域', '小红书', 'Telegram', '自建站']

type ChannelsTab = 'calculator' | 'redeem' | 'integrations'
const VALID_CHANNEL_TABS: ChannelsTab[] = ['calculator', 'redeem', 'integrations']

function parseChannelsTab(raw: string | null): ChannelsTab {
  if (raw && (VALID_CHANNEL_TABS as string[]).includes(raw)) {
    return raw as ChannelsTab
  }
  return 'calculator'
}

export function ChannelsPage() {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [searchParams] = useSearchParams()
  const activeTab = parseChannelsTab(searchParams.get('tab'))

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
  const [syncLogsChannelId, setSyncLogsChannelId] = React.useState<number | null>(null)

  const syncLogsQuery = useQuery({
    queryKey: ['channel-sync-logs', syncLogsChannelId],
    queryFn: () => apiClient.listChannelSyncLogs(Number(syncLogsChannelId), 50),
    enabled: syncLogsChannelId !== null,
  })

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
      toast.success(editingCh ? '渠道配置已更新' : '新销售渠道已创建')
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

  const syncChannelMutation = useMutation({
    mutationFn: (id: number) => apiClient.syncChannel(id),
    onSuccess: (res, id) => {
      void qc.invalidateQueries({ queryKey: ['channels'] })
      void qc.invalidateQueries({ queryKey: ['channel-sync-logs', id] })
      if (res.failed > 0) {
        toast.warning(`同步完成：成功 ${res.synced} 条，失败 ${res.failed} 条，跳过 ${res.skipped} 条`)
      } else if (res.synced > 0) {
        toast.success(`同步成功：已推送 ${res.synced} 条商品库存与价格`)
      } else {
        toast.info('暂无需要同步的商品映射（请在渠道配置中添加 outbound_map 或 product_map）')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '手动同步渠道库存与价格失败')),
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
      toast.success(`已生成 ${res.count} 个自助提卡兑换码`)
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

  const handleToggleChannel = (id: number, enabled: boolean) => {
    if (isLocked(`channel:toggle:${id}`)) return
    void runLocked(`channel:toggle:${id}`, () =>
      toggleChannelMutation.mutateAsync({ id, enabled })
    )
  }

  const handleTestWebhook = async (url: string, code: string) => {
    if (testingCode === code || isLocked(`channel:test:${code}`)) return
    await runLocked(`channel:test:${code}`, async () => {
      setTestingCode(code)
      const controller = new AbortController()
      const timer = window.setTimeout(() => {
        controller.abort(new DOMException('请求超时', 'TimeoutError'))
      }, 10_000)
      try {
        const res = await fetch(url, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          signal: controller.signal,
          body: JSON.stringify({ dry_run: true, test: true, order_no: `TEST-${Date.now()}` }),
        })
        const text = await res.text()
        if (res.ok) {
          toast.success(`回调地址连通正常（HTTP ${res.status}）`)
        } else if (res.status === 401 || res.status === 403) {
          toast.info(
            `接口可正常访问，已启用签名鉴权保护（HTTP ${res.status}），配置密钥后即可正式收单`
          )
        } else {
          toast.warning(`接口响应 HTTP ${res.status}：${text.slice(0, 120)}`)
        }
      } catch (err) {
        if (err instanceof DOMException && (err.name === 'TimeoutError' || err.name === 'AbortError')) {
          toast.error('连通测试超时（超过 10 秒未响应），请检查回调地址或网络连通性')
        } else {
          toast.error(errorMessage(err, '回调地址连通测试失败'))
        }
      } finally {
        window.clearTimeout(timer)
        setTestingCode(null)
      }
    })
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

  const enabledChannelCount = channels.filter((c) => c.enabled).length

  const navItems = React.useMemo(
    () => [
      {
        to: '/hub?tab=calculator',
        label: '利润测算',
        active: activeTab === 'calculator',
      },
      {
        to: '/hub?tab=redeem',
        label: '自助提卡码',
        active: activeTab === 'redeem',
        badge: codes.length > 0 ? codes.length : undefined,
      },
      {
        to: '/hub?tab=integrations',
        label: '渠道对接',
        active: activeTab === 'integrations',
        badge: enabledChannelCount > 0 ? enabledChannelCount : undefined,
      },
    ],
    [activeTab, codes.length, enabledChannelCount]
  )

  return (
    <div className="space-y-5 min-w-0">
      <h1 className="sr-only">多渠道发卡与利润测算</h1>

      {/* Clean Single Underline Bar */}
      <SectionSubNav
        items={navItems}
        actions={
          <>
            {activeTab === 'integrations' && (
              <Button
                type="button"
                size="sm"
                className="h-8 text-xs font-medium"
                onClick={() => openChannelModal()}
              >
                <Plus className="size-3.5" />
                新增渠道
              </Button>
            )}
            <Button type="button" variant="outline" size="sm" className="h-8 text-xs" asChild>
              <a href={redeemUrl} target="_blank" rel="noreferrer">
                <ExternalLink className="size-3.5" />
                自助提卡页 (/redeem)
              </a>
            </Button>
          </>
        }
      />

      {/* TAB 1: Profit Calculator */}
      {activeTab === 'calculator' && <ProfitCalculator />}

      {/* TAB 2: Redeem Codes Generator & Manager */}
      {activeTab === 'redeem' && (
        <div className="space-y-5 min-w-0">
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="border-b border-border/60 px-5 py-4">
              <h2 className="text-sm font-semibold text-foreground">
                批量生成买家自助提卡码 (XY-XXXX-XXXX-XXXX)
              </h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                适用于微信私域、小红书或微店销售场景；买家访问{' '}
                <code className="rounded bg-muted px-1 py-0.5 font-mono">{redeemUrl}</code>{' '}
                输入兑换码即可免登录自助提取卡密。
              </p>
            </div>

            <div className="space-y-4 p-5">
              <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-5">
                <div className="min-w-0 space-y-1.5 lg:col-span-2">
                  <Label htmlFor="gen-product" className="text-xs">
                    关联发货规则 *
                  </Label>
                  <Select
                    value={genProductId}
                    onValueChange={(val) => {
                      setGenProductId(val)
                      const p = products.find((x) => String(x.id) === val)
                      if (p) setGenPrice(String(p.default_price_cny || ''))
                    }}
                  >
                    <SelectTrigger id="gen-product" className="h-9">
                      <SelectValue placeholder="选择兑换时执行的发货规则" />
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

                <div className="min-w-0 space-y-1.5">
                  <Label htmlFor="gen-channel" className="text-xs">
                    渠道标签
                  </Label>
                  <Select value={genChannel} onValueChange={setGenChannel}>
                    <SelectTrigger id="gen-channel" className="h-9">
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

                <div className="min-w-0 space-y-1.5">
                  <Label htmlFor="gen-count" className="text-xs">
                    生成数量 (1-200)
                  </Label>
                  <Input
                    id="gen-count"
                    type="number"
                    min="1"
                    max="200"
                    className="h-9 tabular-nums"
                    value={genCount}
                    onChange={(e) => setGenCount(e.target.value)}
                  />
                </div>

                <div className="min-w-0 space-y-1.5">
                  <Label htmlFor="gen-price" className="text-xs">
                    记账单价 (¥)
                  </Label>
                  <Input
                    id="gen-price"
                    type="number"
                    step="0.01"
                    min="0"
                    className="h-9 tabular-nums"
                    placeholder="用于统计营收"
                    value={genPrice}
                    onChange={(e) => setGenPrice(e.target.value)}
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border/60 pt-3.5">
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                  <Label htmlFor="gen-expires-days" className="text-xs text-muted-foreground">
                    有效天数（留空长期有效）：
                  </Label>
                  <Input
                    id="gen-expires-days"
                    type="number"
                    min="1"
                    value={genExpiresDays}
                    onChange={(e) => setGenExpiresDays(e.target.value)}
                    className="h-8 w-20 text-xs tabular-nums"
                  />
                </div>
                <ActionLockButton
                  lockKey="redeem:gen"
                  size="sm"
                  className="min-h-9 px-4"
                  externalLoading={genCodesMutation.isPending}
                  loadingText="正在生成…"
                  disabled={!genProductId}
                  onAction={() =>
                    runLocked('redeem:gen', () => genCodesMutation.mutateAsync())
                  }
                >
                  <Plus className="size-3.5" />
                  生成兑换码
                </ActionLockButton>
              </div>

              {lastBatch.length > 0 && (
                <div className="space-y-2.5 rounded-lg border border-border bg-muted/25 p-4">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2 text-xs font-semibold text-foreground">
                      <CheckCircle2 className="size-4 text-emerald-600 dark:text-emerald-400" />
                      <span>已生成 {lastBatch.length} 个兑换码</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        className="h-8 text-xs"
                        onClick={() =>
                          void copyText(
                            lastBatch.map((c) => c.code).join('\n'),
                            '已复制全部兑换码'
                          )
                        }
                      >
                        <Copy className="size-3" />
                        仅复制兑换码
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        className="h-8 text-xs"
                        onClick={() =>
                          void copyText(
                            lastBatch
                              .map(
                                (c) =>
                                  `您的兑换码：${c.code}\n自助提卡链接：${redeemUrl}?code=${c.code}`
                              )
                              .join('\n\n'),
                            '已复制兑换码与专属提卡链接'
                          )
                        }
                      >
                        <Copy className="size-3" />
                        复制兑换码与提卡链接
                      </Button>
                    </div>
                  </div>
                  <pre className="max-h-32 overflow-auto rounded-md border border-border bg-background p-2.5 font-mono text-xs text-foreground">
                    {lastBatch.map((c) => c.code).join('\n')}
                  </pre>
                </div>
              )}
            </div>
          </section>

          {/* Redeem Codes List Filter Bar */}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-2">
              <Select value={codeProductFilter} onValueChange={setCodeProductFilter}>
                <SelectTrigger aria-label="按发货规则筛选兑换码" className="w-52 h-9 text-xs">
                  <SelectValue placeholder="按发货规则筛选" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部发货规则</SelectItem>
                  {products.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>

              <Select value={codeStatusFilter} onValueChange={setCodeStatusFilter}>
                <SelectTrigger aria-label="按使用状态筛选兑换码" className="w-36 h-9 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部状态</SelectItem>
                  <SelectItem value="unused">未使用</SelectItem>
                  <SelectItem value="redeemed">已提卡</SelectItem>
                  <SelectItem value="revoked">已作废</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-9 text-xs"
              onClick={() => void codesQuery.refetch()}
              disabled={codesQuery.isFetching}
            >
              <RefreshCw className={`size-3.5 ${codesQuery.isFetching ? 'animate-spin' : ''}`} />
              刷新
            </Button>
          </div>

          {codesQuery.isLoading ? (
            <Skeleton className="h-56 w-full rounded-lg" />
          ) : codes.length === 0 ? (
            <EmptyState
              icon={Ticket}
              title="暂无提卡兑换码"
              description="在上方选择发货规则并点击「生成兑换码」，即可发给买家自助提取商品。"
            />
          ) : (
            <>
              {/* Mobile Cards */}
              <div className="space-y-2.5 md:hidden">
                {codes.map((c) => (
                  <div
                    key={c.id}
                    className="rounded-lg border border-border bg-card p-3.5 space-y-2.5 text-xs"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <CopyableText
                        value={c.code}
                        label="提卡兑换码"
                        truncateMaxWidth="max-w-[200px]"
                        className="font-semibold text-sm"
                      />
                      {c.status === 'unused' ? (
                        <StatusBadge tone="success" label="未使用" dot />
                      ) : c.status === 'redeemed' ? (
                        <StatusBadge tone="neutral" label="已提卡" />
                      ) : c.status === 'expired' ? (
                        <StatusBadge tone="neutral" label="已过期" />
                      ) : (
                        <StatusBadge tone="danger" label="已作废" />
                      )}
                    </div>
                    <div className="flex items-center justify-between text-muted-foreground">
                      <span className="truncate">
                        {c.product_name || productNameMap.get(c.product_id) || `规则#${c.product_id}`}
                      </span>
                      <span className="font-semibold text-foreground tabular-nums">
                        {formatPrice(c.price_cny)}
                      </span>
                    </div>
                    <div className="flex items-center justify-end gap-2 pt-0.5">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 text-xs"
                        onClick={() =>
                          void copyText(
                            `${redeemUrl}?code=${c.code}`,
                            '已复制买家专属提卡链接'
                          )
                        }
                      >
                        <Copy className="size-3.5" />
                        复制链接
                      </Button>
                      {c.status === 'unused' && (
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-8 text-xs text-destructive hover:text-destructive"
                          disabled={isLocked(`redeem:revoke:${c.id}`)}
                          onClick={() => setRevokeTarget(c)}
                        >
                          <Ban className="size-3.5" />
                          作废
                        </Button>
                      )}
                    </div>
                  </div>
                ))}
              </div>

              {/* Desktop Table */}
              <div className="hidden md:block overflow-hidden rounded-lg border border-border bg-card">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>提卡兑换码</TableHead>
                      <TableHead>关联发货规则</TableHead>
                      <TableHead>渠道</TableHead>
                      <TableHead className="text-right">单价</TableHead>
                      <TableHead>状态</TableHead>
                      <TableHead>时间</TableHead>
                      <TableHead className="text-right">操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {codes.map((c) => (
                      <TableRow key={c.id}>
                        <TableCell className="max-w-[220px]">
                          <CopyableText
                            value={c.code}
                            label="提卡兑换码"
                            truncateMaxWidth="max-w-[190px]"
                            className="text-xs font-medium"
                          />
                        </TableCell>
                        <TableCell className="max-w-[200px] truncate text-sm">
                          {c.product_name || productNameMap.get(c.product_id) || `规则#${c.product_id}`}
                        </TableCell>
                        <TableCell>
                          <StatusBadge
                            tone="neutral"
                            label={c.channel || 'redeem'}
                            className="text-[11px]"
                          />
                        </TableCell>
                        <TableCell className="text-right tabular-nums text-xs">
                          {formatPrice(c.price_cny)}
                        </TableCell>
                        <TableCell>
                          {c.status === 'unused' ? (
                            <StatusBadge tone="success" label="未使用" dot />
                          ) : c.status === 'redeemed' ? (
                            <StatusBadge tone="neutral" label="已提卡" />
                          ) : c.status === 'expired' ? (
                            <StatusBadge tone="neutral" label="已过期" />
                          ) : (
                            <StatusBadge tone="danger" label="已作废" />
                          )}
                        </TableCell>
                        <TableCell className="text-xs text-muted-foreground whitespace-nowrap tabular-nums">
                          {c.status === 'redeemed'
                            ? `提卡于 ${formatDateTime(c.redeemed_at)}`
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
                              title="复制买家一键提卡链接"
                              aria-label={`复制兑换码 ${c.code} 的提卡链接`}
                            >
                              <Copy className="size-3.5" />
                            </Button>
                            {c.status === 'unused' && (
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                className="text-destructive hover:text-destructive"
                                disabled={isLocked(`redeem:revoke:${c.id}`)}
                                onClick={() => setRevokeTarget(c)}
                                title="作废此兑换码"
                                aria-label={`作废兑换码 ${c.code}`}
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
              </div>
            </>
          )}
        </div>
      )}

      {/* TAB 3: Channel Webhook Integrations */}
      {activeTab === 'integrations' && (
        <div className="space-y-5 min-w-0">
          {/* Preset Quick-Setup Cards */}
          <div className="grid gap-4 lg:grid-cols-3">
            {CHANNEL_PRESETS.map((preset) => {
              const existing = channels.find(
                (c) => c.kind === preset.kind || c.code === preset.code
              )
              const fullUrl = existing
                ? resolveWebhookUrl(existing)
                : `${baseOrigin}${preset.endpoint}`

              return (
                <div
                  key={preset.kind}
                  className="flex flex-col justify-between rounded-lg border border-border bg-card"
                >
                  <div className="space-y-3 p-4">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0 space-y-1.5">
                        <h2 className="text-sm font-semibold text-foreground">{preset.name}</h2>
                        <div className="flex items-center gap-1.5">
                          <StatusBadge
                            tone="neutral"
                            label={preset.method}
                            className="font-mono text-[10px]"
                          />
                          <StatusBadge
                            tone={
                              !existing
                                ? 'neutral'
                                : existing.enabled
                                  ? 'success'
                                  : 'neutral'
                            }
                            dot={Boolean(existing?.enabled)}
                            label={
                              existing
                                ? existing.enabled
                                  ? '已启用'
                                  : '已停用'
                                : '未配置'
                            }
                          />
                        </div>
                      </div>
                      {existing && (
                        <Switch
                          checked={Boolean(existing.enabled)}
                          disabled={
                            isLocked(`channel:toggle:${existing.id}`) ||
                            isLocked(`channel:del:${existing.id}`)
                          }
                          aria-label={`启用渠道 ${preset.name}`}
                          onCheckedChange={(enabled) =>
                            handleToggleChannel(existing.id, enabled)
                          }
                        />
                      )}
                    </div>

                    <div className="space-y-1">
                      <div className="text-[11px] font-medium text-muted-foreground">
                        自动发货回调地址
                      </div>
                      <div className="flex min-w-0 items-center gap-1.5">
                        <code className="min-w-0 flex-1 truncate rounded-md border border-border bg-muted/40 px-2.5 py-1.5 font-mono text-[11px]">
                          {fullUrl}
                        </code>
                        <Button
                          type="button"
                          variant="outline"
                          size="icon-sm"
                          className="size-8 shrink-0"
                          onClick={() => void copyText(fullUrl, '回调地址已复制')}
                          title="复制地址"
                          aria-label={`复制 ${preset.name} 的回调地址`}
                        >
                          <Copy className="size-3.5" />
                        </Button>
                      </div>
                    </div>

                    <p className="text-xs leading-relaxed text-muted-foreground">{preset.guide}</p>

                    {existing && (
                      <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                        <span>
                          签名密钥：
                          <strong className="text-foreground">
                            {existing.has_secret ? '已配置' : '未设'}
                          </strong>
                        </span>
                        <span>·</span>
                        <span>
                          费率：
                          <strong className="text-foreground tabular-nums">
                            {formatPercent((existing.fee_rate || 0) * 100)}
                          </strong>
                        </span>
                      </div>
                    )}
                  </div>

                  <div className="flex items-center justify-between gap-2 border-t border-border/60 px-4 py-3">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 text-xs"
                      disabled={
                        testingCode === preset.code ||
                        isLocked(`channel:test:${preset.code}`)
                      }
                      onClick={() => void handleTestWebhook(fullUrl, preset.code)}
                    >
                      {testingCode === preset.code ||
                      isLocked(`channel:test:${preset.code}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Send className="size-3.5" />
                      )}
                      测试连通
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      className="h-8 text-xs"
                      variant={existing ? 'secondary' : 'default'}
                      onClick={() => openChannelModal(existing ?? preset)}
                    >
                      <KeyRound className="size-3.5" />
                      {existing ? '修改配置' : '立即配置'}
                    </Button>
                  </div>
                </div>
              )
            })}
          </div>

          {/* All Configured Channels Table */}
          {channelsQuery.isLoading ? (
            <Skeleton className="h-40 w-full rounded-lg" />
          ) : channels.length > 0 ? (
            <section className="overflow-hidden rounded-lg border border-border bg-card">
              <div className="border-b border-border/60 px-4 py-3">
                <h2 className="text-sm font-semibold text-foreground">
                  已配置渠道 ({channels.length})
                </h2>
              </div>
              <div className="min-w-0 max-w-full overflow-x-auto">
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>渠道名称 / 标识</TableHead>
                      <TableHead>协议类型</TableHead>
                      <TableHead>回调地址</TableHead>
                      <TableHead className="text-right">手续费率</TableHead>
                      <TableHead>出站同步状态</TableHead>
                      <TableHead className="text-center">启用</TableHead>
                      <TableHead className="text-right">操作</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {channels.map((ch) => {
                      const url = resolveWebhookUrl(ch)
                      const syncStatus = (ch.last_sync_status || '').toLowerCase()
                      const logsOpen = syncLogsChannelId === ch.id
                      return (
                        <TableRow key={ch.id}>
                          <TableCell className="max-w-[200px]">
                            <div className="truncate font-medium" title={ch.name}>
                              {ch.name}
                            </div>
                            <CopyableText
                              value={ch.code}
                              label="渠道标识"
                              truncateMaxWidth="max-w-[170px]"
                              className="text-xs text-muted-foreground"
                            />
                          </TableCell>
                          <TableCell>
                            <StatusBadge
                              tone="neutral"
                              label={ch.kind}
                              className="text-[11px]"
                            />
                          </TableCell>
                          <TableCell className="max-w-[260px]">
                            <div className="flex items-center gap-1">
                              <code className="truncate font-mono text-xs text-muted-foreground">
                                {url}
                              </code>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`复制 ${ch.name} 回调地址`}
                                onClick={() => void copyText(url, '回调地址已复制')}
                              >
                                <Copy className="size-3" />
                              </Button>
                            </div>
                          </TableCell>
                          <TableCell className="text-right tabular-nums text-xs">
                            {formatPercent((ch.fee_rate || 0) * 100)}
                            {ch.fee_cap_cny ? ` (封顶¥${ch.fee_cap_cny})` : ''}
                          </TableCell>
                          <TableCell className="max-w-[200px]">
                            <div className="space-y-0.5">
                              {syncStatus === 'ok' ? (
                                <StatusBadge tone="success" label="已同步" dot />
                              ) : syncStatus === 'partial' ? (
                                <StatusBadge tone="warning" label="部分成功" dot />
                              ) : syncStatus === 'error' ? (
                                <StatusBadge tone="danger" label="同步异常" dot />
                              ) : syncStatus === 'skipped' ? (
                                <StatusBadge tone="neutral" label="已跳过" />
                              ) : (
                                <StatusBadge tone="neutral" label="未同步" />
                              )}
                              {ch.last_sync_at && (
                                <div className="text-[11px] text-muted-foreground tabular-nums">
                                  {formatDateTime(ch.last_sync_at)}
                                </div>
                              )}
                              {ch.last_sync_error && (
                                <div
                                  className="truncate text-[11px] text-destructive"
                                  title={ch.last_sync_error}
                                >
                                  {ch.last_sync_error}
                                </div>
                              )}
                            </div>
                          </TableCell>
                          <TableCell className="text-center">
                            <Switch
                              checked={Boolean(ch.enabled)}
                              disabled={
                                isLocked(`channel:toggle:${ch.id}`) ||
                                isLocked(`channel:del:${ch.id}`)
                              }
                              aria-label={`启用渠道 ${ch.name}`}
                              onCheckedChange={(enabled) =>
                                handleToggleChannel(ch.id, enabled)
                              }
                            />
                          </TableCell>
                          <TableCell className="text-right whitespace-nowrap">
                            <div className="inline-flex items-center justify-end gap-1">
                              <ActionLockButton
                                lockKey={`channel:sync:${ch.id}`}
                                variant="outline"
                                size="sm"
                                className="h-8 px-2.5 text-xs"
                                loadingText="同步中…"
                                onAction={() =>
                                  runLocked(`channel:sync:${ch.id}`, () =>
                                    syncChannelMutation.mutateAsync(ch.id)
                                  )
                                }
                              >
                                <RefreshCw className="size-3" />
                                同步库存/价格
                              </ActionLockButton>
                              <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                className="h-8 px-2 text-xs text-muted-foreground"
                                aria-expanded={logsOpen}
                                onClick={() =>
                                  setSyncLogsChannelId((cur) => (cur === ch.id ? null : ch.id))
                                }
                              >
                                {logsOpen ? (
                                  <ChevronDown className="size-3.5" />
                                ) : (
                                  <ChevronRight className="size-3.5" />
                                )}
                                日志
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`编辑渠道 ${ch.name}`}
                                disabled={isLocked(`channel:del:${ch.id}`)}
                                onClick={() => openChannelModal(ch)}
                              >
                                <Pencil className="size-3.5" />
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`删除渠道 ${ch.name}`}
                                className="text-destructive hover:text-destructive"
                                disabled={
                                  isLocked(`channel:del:${ch.id}`) ||
                                  isLocked(`channel:toggle:${ch.id}`)
                                }
                                onClick={() => setDeleteChTarget(ch)}
                              >
                                <Trash2 className="size-3.5" />
                              </Button>
                            </div>
                          </TableCell>
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              </div>
              {syncLogsChannelId !== null && (
                <div className="border-t border-border bg-muted/20 p-4 space-y-2.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="text-xs font-semibold text-foreground">
                      渠道出站同步日志（
                      {channels.find((c) => c.id === syncLogsChannelId)?.name ||
                        `#${syncLogsChannelId}`}
                      ）
                    </div>
                    <div className="flex items-center gap-2">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-7 px-2 text-xs"
                        disabled={syncLogsQuery.isFetching}
                        onClick={() => void syncLogsQuery.refetch()}
                      >
                        <RefreshCw
                          className={`size-3 ${syncLogsQuery.isFetching ? 'animate-spin' : ''}`}
                        />
                        刷新日志
                      </Button>
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-7 px-2 text-xs"
                        onClick={() => setSyncLogsChannelId(null)}
                      >
                        收起
                      </Button>
                    </div>
                  </div>
                  {syncLogsQuery.isLoading ? (
                    <Skeleton className="h-24 w-full rounded-md" />
                  ) : (syncLogsQuery.data ?? []).length === 0 ? (
                    <div className="rounded-md border border-dashed bg-background px-3 py-4 text-center text-xs text-muted-foreground">
                      暂无出站同步日志，点击「同步库存/价格」后将在此记录每次推送结果。
                    </div>
                  ) : (
                    <div className="max-h-64 overflow-auto rounded-md border bg-background">
                      <Table>
                        <TableHeader>
                          <TableRow>
                            <TableHead>时间</TableHead>
                            <TableHead>SKU / 外部商品</TableHead>
                            <TableHead>触发来源</TableHead>
                            <TableHead>状态</TableHead>
                            <TableHead>详情</TableHead>
                            <TableHead className="text-right">耗时</TableHead>
                          </TableRow>
                        </TableHeader>
                        <TableBody>
                          {(syncLogsQuery.data ?? []).map((log) => (
                            <TableRow key={log.id} className="text-xs">
                              <TableCell className="whitespace-nowrap text-muted-foreground tabular-nums">
                                {formatDateTime(log.created_at)}
                              </TableCell>
                              <TableCell className="font-mono">
                                {log.sku_code || '—'}
                                {log.external_item_id ? ` -> ${log.external_item_id}` : ''}
                              </TableCell>
                              <TableCell>{log.reason || 'manual'}</TableCell>
                              <TableCell>
                                {log.status === 'ok' ? (
                                  <StatusBadge tone="success" label="成功" />
                                ) : log.status === 'error' ? (
                                  <StatusBadge tone="danger" label="失败" />
                                ) : (
                                  <StatusBadge tone="neutral" label="跳过" />
                                )}
                              </TableCell>
                              <TableCell className="max-w-[280px] truncate" title={log.detail}>
                                {log.detail || '—'}
                              </TableCell>
                              <TableCell className="text-right tabular-nums text-muted-foreground">
                                {log.duration_ms} ms
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </Table>
                    </div>
                  )}
                </div>
              )}
            </section>
          ) : null}
        </div>
      )}

      {/* Channel Create / Edit Dialog */}
      <Dialog open={chModalOpen} onOpenChange={setChModalOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{editingCh ? `编辑渠道：${editingCh.name}` : '配置销售渠道'}</DialogTitle>
            <DialogDescription>
              配置 Webhook 鉴权密钥与渠道手续费率，成交订单将自动计入利润统计。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="ch-code">渠道标识 (Code) *</Label>
                <Input
                  id="ch-code"
                  spellCheck={false}
                  autoComplete="off"
                  placeholder="例如：sellauth / weidian"
                  value={chCode}
                  disabled={Boolean(editingCh)}
                  onChange={(e) => setChCode(e.target.value)}
                />
              </div>
              <div className="min-w-0 space-y-1.5">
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
                placeholder="例如：SellAuth 海外独立站"
                value={chName}
                onChange={(e) => setChName(e.target.value)}
              />
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="ch-secret">
                  Webhook 签名密钥 {editingCh?.has_secret ? '(留空不变)' : ''}
                </Label>
                <Input
                  id="ch-secret"
                  type="password"
                  spellCheck={false}
                  autoComplete="off"
                  placeholder={editingCh?.has_secret ? '••••••••' : '输入回调验签 Secret'}
                  value={chSecret}
                  onChange={(e) => setChSecret(e.target.value)}
                />
              </div>
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="ch-apikey">
                  API Key (可选) {editingCh?.has_api_key ? '(留空不变)' : ''}
                </Label>
                <Input
                  id="ch-apikey"
                  type="password"
                  spellCheck={false}
                  autoComplete="off"
                  placeholder={editingCh?.has_api_key ? '••••••••' : 'Digiseller / 渠道 API Key'}
                  value={chApiKey}
                  onChange={(e) => setChApiKey(e.target.value)}
                />
              </div>
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="ch-fee">平台手续费率 (%)</Label>
                <Input
                  id="ch-fee"
                  type="number"
                  step="0.1"
                  min="0"
                  max="50"
                  className="tabular-nums"
                  value={chFeeRate}
                  onChange={(e) => setChFeeRate(e.target.value)}
                />
              </div>
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="ch-cap">单笔封顶费用 (¥，选填)</Label>
                <Input
                  id="ch-cap"
                  type="number"
                  step="1"
                  className="tabular-nums"
                  placeholder="无封顶留空"
                  value={chFeeCap}
                  onChange={(e) => setChFeeCap(e.target.value)}
                />
              </div>
            </div>

            <label className="flex items-center justify-between rounded-lg border border-border px-3.5 py-2.5 cursor-pointer">
              <span className="text-sm font-medium">启用该渠道</span>
              <Switch
                checked={chEnabled}
                onCheckedChange={setChEnabled}
                aria-label="启用该渠道"
              />
            </label>
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={saveChannelMutation.isPending || isLocked('channel:save')}
              onClick={() => setChModalOpen(false)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey="channel:save"
              externalLoading={saveChannelMutation.isPending}
              loadingText="正在保存…"
              disabled={!chCode.trim() || !chName.trim()}
              onAction={() =>
                runLocked('channel:save', () => saveChannelMutation.mutateAsync())
              }
            >
              保存渠道
            </ActionLockButton>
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
        loading={
          deleteChannelMutation.isPending ||
          (deleteChTarget ? isLocked(`channel:del:${deleteChTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteChTarget) {
            const id = deleteChTarget.id
            void runLocked(`channel:del:${id}`, () =>
              deleteChannelMutation.mutateAsync(id)
            )
          }
        }}
      />

      <ConfirmDialog
        open={Boolean(revokeTarget)}
        onOpenChange={(o) => !o && setRevokeTarget(null)}
        title="作废该兑换码？"
        description={`确定作废兑换码 ${revokeTarget?.code || ''} 吗？作废后买家将无法使用该码提取商品。`}
        confirmLabel="确认作废"
        variant="destructive"
        loading={
          revokeCodeMutation.isPending ||
          (revokeTarget ? isLocked(`redeem:revoke:${revokeTarget.id}`) : false)
        }
        onConfirm={() => {
          if (revokeTarget) {
            const id = revokeTarget.id
            void runLocked(`redeem:revoke:${id}`, () =>
              revokeCodeMutation.mutateAsync(id)
            )
          }
        }}
      />
    </div>
  )
}
