import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import {
  AlertCircle,
  Check,
  ChevronDown,
  ChevronRight,
  Cloud,
  Copy,
  Download,
  Edit3,
  ExternalLink,
  Globe,
  HeartPulse,
  KeyRound,
  Loader2,
  MoreHorizontal,
  Plus,
  QrCode,
  RefreshCw,
  ShieldCheck,
  Smartphone,
  Trash2,
  Wand2,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { CopyableText } from '@/components/common/CopyableText'
import { EmptyState } from '@/components/common/EmptyState'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient, type ChatSyncState, type HistorySyncState } from '@/lib/api'
import { getAccountStatusToneMeta } from '@/lib/status-tokens'
import { cn, copyToClipboard, errorMessage, formatDateTime } from '@/lib/utils'
import type {
  Account,
  AccountPatchPayload,
  CookieCloudCredentialsResponse,
  CookieCloudPullResponse,
  ReloginLinkResponse,
} from '@/types/index'
import { buildQrSvgPath, encodeQrMatrix } from '@/utils/qrcode'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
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
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Progress } from '@/components/ui/progress'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { BrowserKeeperDialog } from './BrowserKeeperDialog'
const QrLoginDialog = React.lazy(() =>
  import('./QrLoginDialog').then((m) => ({ default: m.QrLoginDialog }))
)

const INLINE_CAPABILITY_SWITCHES: Array<{
  key: keyof Pick<Account, 'auto_delivery' | 'auto_reply' | 'auto_polish' | 'auto_rate'>
  label: string
  hint: string
}> = [
  { key: 'auto_delivery', label: '自动发货', hint: '买家付款后自动发送卡密或发货内容' },
  { key: 'auto_reply', label: '自动回复', hint: '按回复规则 24 小时自动响应买家咨询' },
  { key: 'auto_polish', label: '自动擦亮', hint: '按设定时段自动擦亮在售商品' },
  { key: 'auto_rate', label: '自动回评', hint: '买家确认收货后自动回评' },
]

function isCookieExpired(status: string): boolean {
  if (!status || status === 'valid' || status === 'ok' || status === 'expiring') {
    return false
  }
  return true
}

function sellerTypeLabel(t: string) {
  if (t === 'fish_shop' || t === 'enterprise' || t === 'pro') return '鱼小铺'
  if (t === 'personal' || t === 'c2c') return '个人卖家'
  if (t === 'channel') return '外部渠道'
  return t || '个人卖家'
}

export function AccountsPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { isLocked, runLocked } = useActionLock()

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: apiClient.listAccounts,
  })

  const browserStatusQuery = useQuery({
    queryKey: ['browser-keeper-status'],
    queryFn: apiClient.getBrowserKeeperStatus,
    retry: 1,
    staleTime: 15000,
  })
  const browserStatus = browserStatusQuery.data

  const syncStatusQuery = useQuery({
    queryKey: ['sync-status-all'],
    queryFn: async () => {
      const [h, c] = await Promise.all([
        apiClient.historySyncStatusAll().catch(() => ({ items: [] as HistorySyncState[] })),
        apiClient.chatSyncStatus().catch(() => ({ items: [] as ChatSyncState[] })),
      ])
      return { history: h.items || [], chat: c.items || [] }
    },
    refetchInterval: (query) => {
      const data = query.state.data
      const anyRunning =
        data?.history.some((x) => x.running || x.status === 'running') ||
        data?.chat.some((x) => x.status === 'running')
      return anyRunning ? 2000 : 15000
    },
  })

  const accounts = accountsQuery.data ?? []

  const [qrOpen, setQrOpen] = React.useState(false)
  const [pasteOpen, setPasteOpen] = React.useState(false)
  const [newNickname, setNewNickname] = React.useState('')
  const [newCookie, setNewCookie] = React.useState('')

  const [replaceTarget, setReplaceTarget] = React.useState<Account | null>(null)
  const [replaceNickname, setReplaceNickname] = React.useState('')
  const [replaceCookie, setReplaceCookie] = React.useState('')

  const [deleteTarget, setDeleteTarget] = React.useState<Account | null>(null)
  const [editingNickId, setEditingNickId] = React.useState<number | null>(null)
  const [editingNickVal, setEditingNickVal] = React.useState('')
  const [verifyingId, setVerifyingId] = React.useState<number | null>(null)
  const [keepaliveId, setKeepaliveId] = React.useState<number | null>(null)
  const [browserRefreshId, setBrowserRefreshId] = React.useState<number | null>(null)
  const [browserDialogTarget, setBrowserDialogTarget] = React.useState<Account | null>(null)
  const [startingSyncId, setStartingSyncId] = React.useState<number | null>(null)
  const [reloginTarget, setReloginTarget] = React.useState<Account | null>(null)
  const [reloginLoading, setReloginLoading] = React.useState(false)
  const [reloginData, setReloginData] = React.useState<ReloginLinkResponse | null>(null)
  const [reloginError, setReloginError] = React.useState('')
  const [reloginCopied, setReloginCopied] = React.useState(false)
  const [advancedOpen, setAdvancedOpen] = React.useState(false)

  // CookieCloud Quick Sync Dialog
  const [cookieCloudOpen, setCookieCloudOpen] = React.useState(false)
  const [ccUrl, setCcUrl] = React.useState('')
  const [ccUuid, setCcUuid] = React.useState('')
  const [ccPassword, setCcPassword] = React.useState('')
  const [ccCreds, setCcCreds] = React.useState<CookieCloudCredentialsResponse | null>(null)
  const [ccPullResult, setCcPullResult] = React.useState<CookieCloudPullResponse | null>(null)

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
    enabled: cookieCloudOpen,
  })

  React.useEffect(() => {
    if (!cookieCloudOpen || !settingsQuery.data) return
    if (!ccUrl && settingsQuery.data.cookiecloud_url) {
      setCcUrl(settingsQuery.data.cookiecloud_url)
    }
    if (!ccUuid && settingsQuery.data.cookiecloud_uuid) {
      setCcUuid(settingsQuery.data.cookiecloud_uuid)
    }
  }, [cookieCloudOpen, settingsQuery.data, ccUrl, ccUuid])

  const ccGenMutation = useMutation({
    mutationFn: () => apiClient.generateCookieCloudCredentials(),
    onSuccess: (res) => {
      setCcCreds(res)
      setCcUuid(res.uuid)
      setCcPassword(res.password)
      toast.success('已生成本地 CookieCloud 接收端凭据')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '生成 CookieCloud 凭据失败')),
  })

  const ccPullMutation = useMutation({
    mutationFn: () =>
      apiClient.pullCookieCloud({
        ...(ccUrl.trim() ? { url: ccUrl.trim() } : {}),
        ...(ccUuid.trim() ? { uuid: ccUuid.trim() } : {}),
        ...(ccPassword.trim() ? { password: ccPassword.trim() } : {}),
      }),
    onSuccess: (res) => {
      setCcPullResult(res)
      if (res.success) {
        toast.success(
          res.message ||
            `已同步 ${res.nickname || res.account_id}（合并 ${res.cookies_merged} 条凭证）`
        )
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
      } else {
        toast.warning(res.message || '未拉取到有效闲鱼登录凭证')
      }
    },
    onError: (err) => toast.error(errorMessage(err, 'CookieCloud 同步失败')),
  })

  const createMutation = useMutation({
    mutationFn: () => apiClient.createAccount(newNickname.trim(), newCookie.trim()),
    onSuccess: () => {
      toast.success('闲鱼账号已添加')
      setNewNickname('')
      setNewCookie('')
      setPasteOpen(false)
      void qc.invalidateQueries({ queryKey: ['accounts'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
    },
    onError: (err) => toast.error(errorMessage(err, '添加账号失败')),
  })

  const patchMutation = useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: AccountPatchPayload }) =>
      apiClient.patchAccount(id, patch),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ['accounts'] }),
    onError: (err) => toast.error(errorMessage(err, '更新账号配置失败')),
  })

  const replaceCookieMutation = useMutation({
    mutationFn: () => {
      if (!replaceTarget) throw new Error('未选择账号')
      return apiClient.replaceCookie(
        replaceTarget.id,
        replaceCookie.trim(),
        replaceNickname.trim() || undefined
      )
    },
    onSuccess: () => {
      toast.success('账号凭证已更新并自动重连')
      setReplaceTarget(null)
      setReplaceCookie('')
      void qc.invalidateQueries({ queryKey: ['accounts'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
    },
    onError: (err) => toast.error(errorMessage(err, '更新 Cookie 失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteAccount(id),
    onSuccess: () => {
      toast.success('已移除该闲鱼账号')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['accounts'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
    },
    onError: (err) => toast.error(errorMessage(err, '移除账号失败')),
  })

  const handleVerify = async (acc: Account) => {
    if (verifyingId === acc.id || isLocked(`acc:verify:${acc.id}`)) return
    await runLocked(`acc:verify:${acc.id}`, async () => {
      setVerifyingId(acc.id)
      try {
        const res = await apiClient.verifyAccount(acc.id)
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        if (res.ok) {
          toast.success(`${acc.nickname || acc.account_id}：在线连接正常 ${res.message || ''}`.trim())
        } else {
          toast.error(
            `${acc.nickname || acc.account_id}：${res.message || '登录已过期，请扫码恢复登录'}`
          )
        }
      } catch (err) {
        toast.error(errorMessage(err, '检测在线状态失败'))
      } finally {
        setVerifyingId(null)
      }
    })
  }

  const handleKeepalive = async (acc: Account) => {
    if (keepaliveId === acc.id || isLocked(`acc:keepalive:${acc.id}`)) return
    await runLocked(`acc:keepalive:${acc.id}`, async () => {
      setKeepaliveId(acc.id)
      try {
        const res = await apiClient.keepaliveAccount(acc.id)
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        const ka = res.keepalive
        if (ka?.success) {
          toast.success(
            `${acc.nickname || acc.account_id}：会话续期成功${ka.cookie_rotated ? '（已刷新登录凭证）' : ''}`
          )
        } else {
          toast.error(
            `${acc.nickname || acc.account_id}：${ka?.message || '续期未通过，请扫码恢复登录'}`
          )
        }
      } catch (err) {
        toast.error(errorMessage(err, '执行续期保活失败'))
      } finally {
        setKeepaliveId(null)
      }
    })
  }

  const handleBrowserRefresh = async (acc: Account) => {
    if (browserRefreshId === acc.id || isLocked(`acc:browser-refresh:${acc.id}`)) return
    await runLocked(`acc:browser-refresh:${acc.id}`, async () => {
      setBrowserRefreshId(acc.id)
      try {
        const res = await apiClient.refreshAccountBrowser(acc.id)
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['browser-keeper-status'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        const rf = res.refresh
        const label = acc.nickname || acc.account_id
        if (rf?.success) {
          if (rf.cookie_rotated) {
            toast.success(
              `${label}：浏览器续期成功，已刷新登录凭证（${rf.cookies_count} 条 Cookie）`
            )
          } else {
            toast.success(
              `${label}：${rf.message || '浏览器会话有效，当前凭证无需轮换'}`
            )
          }
        } else if (rf?.risk_blocked) {
          toast.warning(
            `${label}：${rf.message || '触发安全滑块验证，请点击「长效托管登录 / 过滑块」完成验证'}`
          )
        } else {
          toast.error(
            `${label}：${rf?.message || '浏览器续期未通过，请打开托管浏览器重新扫码登录'}`
          )
        }
      } catch (err) {
        toast.error(errorMessage(err, '执行浏览器续期失败'))
      } finally {
        setBrowserRefreshId(null)
      }
    })
  }

  const handleOpenRelogin = async (acc: Account) => {
    if (reloginLoading || isLocked(`acc:relogin:${acc.id}`)) return
    await runLocked(`acc:relogin:${acc.id}`, async () => {
      setReloginTarget(acc)
      setReloginLoading(true)
      setReloginData(null)
      setReloginError('')
      setReloginCopied(false)
      try {
        const res = await apiClient.createReloginLink(acc.id)
        setReloginData(res)
      } catch (err) {
        setReloginError(errorMessage(err, '生成远程重登链接失败'))
      } finally {
        setReloginLoading(false)
      }
    })
  }

  const reloginUrl = React.useMemo(() => {
    if (!reloginData) return ''
    if (reloginData.url && /^https?:\/\//i.test(reloginData.url)) return reloginData.url
    const origin = typeof window !== 'undefined' ? window.location.origin : ''
    const path = reloginData.path || `/m/relogin?token=${encodeURIComponent(reloginData.token)}`
    return `${origin}${path.startsWith('/') ? path : `/${path}`}`
  }, [reloginData])

  const reloginQrSvg = React.useMemo(() => {
    if (!reloginUrl) return null
    const matrix = encodeQrMatrix(reloginUrl)
    return matrix ? buildQrSvgPath(matrix, 2) : null
  }, [reloginUrl])

  const handleStartSync = async (acc: Account, mode: 'full' | 'incremental') => {
    if (startingSyncId === acc.id || isLocked(`acc:sync:${acc.id}`)) return
    await runLocked(`acc:sync:${acc.id}`, async () => {
      setStartingSyncId(acc.id)
      try {
        await apiClient.startHistorySync(acc.id, { scope: 'all', mode })
        void apiClient
          .startChatSync(acc.id, mode === 'full' ? 'history' : 'incremental')
          .catch(() => null)
        toast.success(
          mode === 'full'
            ? '已开始同步商品与历史订单（历史订单仅归档记录，不会重复发货）'
            : '正在增量同步最新商品与会话'
        )
        void qc.invalidateQueries({ queryKey: ['sync-status-all'] })
      } catch (err) {
        toast.error(errorMessage(err, '启动同步任务失败'))
      } finally {
        setStartingSyncId(null)
      }
    })
  }

  const handleToggleAccountSwitch = (
    id: number,
    switchKey: string,
    checked: boolean
  ) => {
    const lockKey = `acc:switch:${id}:${switchKey}`
    if (isLocked(lockKey)) return
    void runLocked(lockKey, () =>
      patchMutation.mutateAsync({ id, patch: { [switchKey]: checked } })
    )
  }

  const handleSaveNickname = (id: number, nickname: string) => {
    const lockKey = `acc:nick:${id}`
    if (isLocked(lockKey)) return
    setEditingNickId(null)
    void runLocked(lockKey, () =>
      patchMutation.mutateAsync({ id, patch: { nickname: nickname.trim() } })
    )
  }

  const historyMap = React.useMemo(() => {
    const m = new Map<number, HistorySyncState>()
    for (const s of syncStatusQuery.data?.history ?? []) m.set(s.account_id, s)
    return m
  }, [syncStatusQuery.data?.history])

  const chatMap = React.useMemo(() => {
    const m = new Map<number, ChatSyncState>()
    for (const s of syncStatusQuery.data?.chat ?? []) m.set(s.account_id, s)
    return m
  }, [syncStatusQuery.data?.chat])

  const needsAttention = accounts.filter(
    (a) =>
      !a.enabled ||
      !a.ws_connected ||
      isCookieExpired(a.cookie_status) ||
      a.keepalive_status === 'expired' ||
      a.keepalive_status === 'session_expired'
  )

  const workspaceNavItems = React.useMemo(
    () => [
      {
        to: '/accounts',
        label: '闲鱼账号',
        badge: accounts.length > 0 ? accounts.length : undefined,
      },
      { to: '/settings?tab=basic', label: '交易与自动评价' },
      { to: '/settings?tab=notify', label: '消息通知' },
      { to: '/settings?tab=ai', label: 'AI 客服与文案' },
      { to: '/settings?tab=advanced', label: '安全与系统' },
    ],
    [accounts.length]
  )

  return (
    <div className="space-y-5 min-w-0">
      <h1 className="sr-only">闲鱼账号管理</h1>

      {/* Single Unified 5-Tab Workspace Bar + Primary Action */}
      <SectionSubNav
        items={workspaceNavItems}
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 text-xs"
              onClick={() => {
                void accountsQuery.refetch()
                void syncStatusQuery.refetch()
                void browserStatusQuery.refetch()
              }}
              aria-label="刷新闲鱼账号状态"
            >
              <RefreshCw
                className={cn('size-3.5', accountsQuery.isFetching && 'animate-spin')}
              />
              刷新
            </Button>
            <Button
              type="button"
              size="sm"
              className="h-8 text-xs font-medium"
              onClick={() => setQrOpen(true)}
            >
              <Plus className="size-3.5" />
              扫码添加账号
            </Button>
          </>
        }
      />

      {/* Calm Single-Line Attention Strip */}
      {accounts.length > 0 && needsAttention.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-500/30 bg-amber-500/[0.06] px-4 py-2.5 text-xs">
          <div className="flex items-center gap-2 text-foreground">
            <AlertCircle className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
            <span>
              当前有 <strong className="tabular-nums">{needsAttention.length}</strong> 个账号未保持在线或登录已过期，离线期间无法自动接单发货。
            </span>
          </div>
          <Button
            type="button"
            size="sm"
            className="h-8 text-xs font-medium"
            onClick={() => setQrOpen(true)}
          >
            <QrCode className="size-3.5" />
            扫码恢复登录
          </Button>
        </div>
      )}

      {/* Accounts Horizontal Rows */}
      {accountsQuery.isLoading ? (
        <div className="space-y-3">
          <Skeleton className="h-24 w-full rounded-lg" />
          <Skeleton className="h-24 w-full rounded-lg" />
        </div>
      ) : accounts.length === 0 ? (
        <EmptyState
          icon={QrCode}
          title="尚未绑定闲鱼账号"
          description="使用手机闲鱼 App 扫码即可绑定账号，系统将每 25 分钟自动保活续期并实时监听订单与会话。"
          action={
            <Button
              type="button"
              className="min-h-10 px-5 text-sm font-medium"
              onClick={() => setQrOpen(true)}
            >
              <Plus className="size-4" />
              扫码添加账号
            </Button>
          }
        />
      ) : (
        <div className="space-y-3">
          {accounts.map((acc) => {
            const expired =
              isCookieExpired(acc.cookie_status) ||
              acc.keepalive_status === 'expired' ||
              acc.keepalive_status === 'session_expired'
            const riskBlocked = acc.keepalive_status === 'risk_blocked'
            const healthyOnline = acc.enabled && acc.ws_connected && !expired && !riskBlocked

            const accToneMeta = expired
              ? getAccountStatusToneMeta('expired')
              : riskBlocked
                ? getAccountStatusToneMeta('risk_blocked')
                : getAccountStatusToneMeta(acc)

            const statusLabel = !acc.enabled
              ? '已停用'
              : expired
                ? '登录过期'
                : riskBlocked
                  ? '需验证'
                  : healthyOnline
                    ? '在线'
                    : '连接中'

            const hSync = historyMap.get(acc.id)
            const cSync = chatMap.get(acc.id)
            const syncRunning =
              Boolean(hSync?.running || hSync?.status === 'running') ||
              cSync?.status === 'running'
            const syncPercent = (() => {
              const hp = typeof hSync?.percent === 'number' ? hSync.percent : null
              const cp = typeof cSync?.percent === 'number' ? cSync.percent : null
              if (hp !== null && cp !== null) return Math.round((hp + cp) / 2)
              return hp ?? cp ?? (syncRunning ? 25 : 0)
            })()

            const hasFooterInfo =
              syncRunning ||
              Boolean(hSync?.error) ||
              hSync?.status === 'success' ||
              Boolean(acc.keepalive_error || acc.last_error)

            const browserAvailable = Boolean(browserStatus?.available)
            const hasBrowserProfile = Boolean(
              browserStatus?.profiled_accounts?.[String(acc.id)]
            )
            const browserUnavailableTip =
              browserStatus?.error ||
              (browserStatusQuery.isLoading
                ? '正在检测容器托管浏览器环境…'
                : '当前环境未检测到可用 Chromium 浏览器内核')

            return (
              <div
                key={acc.id}
                className="rounded-lg border border-border bg-card transition-colors"
              >
                {/* Main Horizontal Row */}
                <div className="flex flex-col gap-4 p-4 xl:flex-row xl:items-center xl:justify-between">
                  {/* Left: Avatar/Initial + Nickname + Copyable ID + StatusBadge */}
                  <div className="flex items-start gap-3 min-w-0 xl:w-[290px] shrink-0">
                    <div className="flex size-9 shrink-0 items-center justify-center rounded-md border border-border bg-muted/60 text-sm font-semibold text-foreground">
                      {(acc.nickname || acc.account_id || '闲').slice(0, 1).toUpperCase()}
                    </div>

                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        {editingNickId === acc.id ? (
                          <div className="flex items-center gap-1">
                            <Input
                              aria-label="修改账号备注名"
                              value={editingNickVal}
                              onChange={(e) => setEditingNickVal(e.target.value)}
                              className="h-7 w-36 text-xs"
                              placeholder="备注名称"
                              autoFocus
                              onKeyDown={(e) => {
                                if (e.key === 'Enter') {
                                  handleSaveNickname(acc.id, editingNickVal)
                                } else if (e.key === 'Escape') {
                                  setEditingNickId(null)
                                }
                              }}
                            />
                            <Button
                              type="button"
                              size="icon-sm"
                              className="size-7"
                              aria-label="保存备注名"
                              disabled={isLocked(`acc:nick:${acc.id}`)}
                              onClick={() => handleSaveNickname(acc.id, editingNickVal)}
                            >
                              <Check className="size-3.5" />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              className="size-7"
                              aria-label="取消修改备注名"
                              onClick={() => setEditingNickId(null)}
                            >
                              <X className="size-3.5" />
                            </Button>
                          </div>
                        ) : (
                          <>
                            <h2 className="truncate text-sm font-semibold text-foreground">
                              {acc.nickname || `闲鱼账号 ${acc.account_id}`}
                            </h2>
                            <button
                              type="button"
                              onClick={() => {
                                setEditingNickId(acc.id)
                                setEditingNickVal(acc.nickname || '')
                              }}
                              title="修改备注名称"
                              aria-label={`修改 ${acc.nickname || acc.account_id} 的备注名`}
                              className="inline-flex size-6 items-center justify-center rounded text-muted-foreground hover:bg-muted hover:text-foreground cursor-pointer"
                            >
                              <Edit3 className="size-3" />
                            </button>
                          </>
                        )}
                        <StatusBadge
                          tone={accToneMeta.tone}
                          label={statusLabel}
                          dot={accToneMeta.dot}
                          pulse={accToneMeta.pulse}
                        />
                      </div>

                      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
                        <CopyableText
                          value={acc.account_id}
                          label="闲鱼账号ID"
                          truncateMaxWidth="max-w-[140px]"
                          className="text-xs text-muted-foreground"
                        />
                        <span>·</span>
                        <span>{sellerTypeLabel(acc.seller_type)}</span>
                        {(acc.last_keepalive_at || acc.last_seen_at) && (
                          <RelativeTimeTicker
                            value={acc.last_keepalive_at || acc.last_seen_at}
                            prefix="· "
                          />
                        )}
                      </div>

                      <div className="pt-0.5 flex flex-wrap items-center gap-1.5">
                        {hasBrowserProfile ? (
                          <StatusBadge
                            tone="success"
                            icon={<Globe className="size-3" />}
                            label="长效浏览器托管已就绪"
                            title="已保存 30 天持久化浏览器环境，支持自动无感续期"
                          />
                        ) : (
                          <StatusBadge
                            tone="neutral"
                            icon={<Globe className="size-3" />}
                            label="尚未建立浏览器托管"
                            title="建议通过「长效托管登录 / 过滑块」完成一次登录，避免 24 小时过期掉线"
                          />
                        )}
                      </div>
                    </div>
                  </div>

                  {/* Middle: Inline Capability Toggles */}
                  <div className="flex flex-wrap items-center gap-2 xl:flex-1 xl:justify-center">
                    {INLINE_CAPABILITY_SWITCHES.map((sw) => (
                      <div
                        key={sw.key}
                        title={sw.hint}
                        className="inline-flex min-h-9 items-center gap-2 rounded-md border border-border/70 bg-muted/20 px-2.5 py-1"
                      >
                        <span className="text-xs font-medium text-foreground whitespace-nowrap">
                          {sw.label}
                        </span>
                        <Switch
                          checked={Boolean(acc[sw.key])}
                          disabled={
                            isLocked(`acc:switch:${acc.id}:${sw.key}`) ||
                            isLocked(`acc:del:${acc.id}`)
                          }
                          onCheckedChange={(checked) =>
                            handleToggleAccountSwitch(acc.id, sw.key, checked)
                          }
                          aria-label={`${acc.nickname || acc.account_id} ${sw.label}`}
                        />
                      </div>
                    ))}
                  </div>

                  {/* Right: Concise Actions */}
                  <div className="flex flex-wrap items-center gap-1.5 xl:justify-end">
                    {!acc.enabled ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="default"
                        className="h-8 px-2.5 text-xs"
                        disabled={isLocked(`acc:switch:${acc.id}:enabled`)}
                        onClick={() => handleToggleAccountSwitch(acc.id, 'enabled', true)}
                      >
                        {isLocked(`acc:switch:${acc.id}:enabled`) && (
                          <Loader2 className="size-3.5 animate-spin" />
                        )}
                        启用账号
                      </Button>
                    ) : (expired || riskBlocked) ? (
                      <Button
                        type="button"
                        size="sm"
                        variant="default"
                        className="h-8 px-2.5 text-xs"
                        onClick={() => setQrOpen(true)}
                      >
                        <QrCode className="size-3.5" />
                        扫码恢复
                      </Button>
                    ) : null}

                    <span
                      title={
                        browserAvailable
                          ? '打开容器内托管浏览器，完成扫码或滑块验证以保存 30 天长效会话'
                          : browserUnavailableTip
                      }
                      className="inline-flex"
                    >
                      <Button
                        type="button"
                        variant={hasBrowserProfile ? 'outline' : 'secondary'}
                        size="sm"
                        className="h-8 px-2.5 text-xs"
                        disabled={!browserAvailable}
                        onClick={() => setBrowserDialogTarget(acc)}
                      >
                        <Globe className="size-3.5" />
                        长效托管登录 / 过滑块
                      </Button>
                    </span>

                    <span
                      title={
                        browserAvailable
                          ? '使用容器托管浏览器无感续期并轮换最新登录凭证'
                          : browserUnavailableTip
                      }
                      className="inline-flex"
                    >
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 px-2.5 text-xs"
                        disabled={
                          !browserAvailable ||
                          browserRefreshId === acc.id ||
                          isLocked(`acc:browser-refresh:${acc.id}`)
                        }
                        onClick={() => void handleBrowserRefresh(acc)}
                      >
                        {browserRefreshId === acc.id ||
                        isLocked(`acc:browser-refresh:${acc.id}`) ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <RefreshCw className="size-3.5" />
                        )}
                        浏览器续期
                      </Button>
                    </span>

                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={verifyingId === acc.id || isLocked(`acc:verify:${acc.id}`)}
                      onClick={() => void handleVerify(acc)}
                    >
                      {verifyingId === acc.id || isLocked(`acc:verify:${acc.id}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <ShieldCheck className="size-3.5" />
                      )}
                      检测状态
                    </Button>

                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={isLocked(`acc:relogin:${acc.id}`)}
                      onClick={() => void handleOpenRelogin(acc)}
                    >
                      {isLocked(`acc:relogin:${acc.id}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Smartphone className="size-3.5" />
                      )}
                      远程重登链接
                    </Button>

                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={
                        syncRunning ||
                        startingSyncId === acc.id ||
                        isLocked(`acc:sync:${acc.id}`) ||
                        !acc.enabled ||
                        expired
                      }
                      onClick={() => void handleStartSync(acc, 'full')}
                    >
                      {syncRunning ||
                      startingSyncId === acc.id ||
                      isLocked(`acc:sync:${acc.id}`) ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <Download className="size-3.5" />
                      )}
                      同步历史
                    </Button>

                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          className="size-8"
                          aria-label={`${acc.nickname || acc.account_id} 更多操作`}
                        >
                          <MoreHorizontal className="size-4" />
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end" className="w-52">
                        <DropdownMenuLabel className="text-xs">账号操作</DropdownMenuLabel>
                        <DropdownMenuItem
                          onClick={() => {
                            setEditingNickId(acc.id)
                            setEditingNickVal(acc.nickname || '')
                          }}
                        >
                          <Edit3 className="size-3.5" />
                          修改备注名称
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={
                            keepaliveId === acc.id || isLocked(`acc:keepalive:${acc.id}`)
                          }
                          onClick={() => void handleKeepalive(acc)}
                        >
                          <HeartPulse className="size-3.5" />
                          立即续期保活
                        </DropdownMenuItem>
                        <DropdownMenuItem onClick={() => setQrOpen(true)}>
                          <QrCode className="size-3.5" />
                          重新扫码登录
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          disabled={
                            syncRunning ||
                            startingSyncId === acc.id ||
                            isLocked(`acc:sync:${acc.id}`) ||
                            !acc.enabled ||
                            expired
                          }
                          onClick={() => void handleStartSync(acc, 'incremental')}
                        >
                          <RefreshCw className="size-3.5" />
                          快速刷新最新商品与消息
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          onClick={() => {
                            setReplaceTarget(acc)
                            setReplaceNickname(acc.nickname || '')
                            setReplaceCookie('')
                          }}
                        >
                          <KeyRound className="size-3.5" />
                          手动替换 Cookie
                        </DropdownMenuItem>

                        <DropdownMenuSeparator />
                        <DropdownMenuCheckboxItem
                          checked={Boolean(acc.auto_relist)}
                          disabled={isLocked(`acc:switch:${acc.id}:auto_relist`)}
                          onCheckedChange={(checked) =>
                            handleToggleAccountSwitch(acc.id, 'auto_relist', Boolean(checked))
                          }
                        >
                          售出后自动补上架
                        </DropdownMenuCheckboxItem>
                        <DropdownMenuCheckboxItem
                          checked={Boolean(acc.auto_freeship)}
                          disabled={isLocked(`acc:switch:${acc.id}:auto_freeship`)}
                          onCheckedChange={(checked) =>
                            handleToggleAccountSwitch(acc.id, 'auto_freeship', Boolean(checked))
                          }
                        >
                          二人小刀自动免拼
                        </DropdownMenuCheckboxItem>
                        <DropdownMenuCheckboxItem
                          checked={Boolean(acc.auto_flower)}
                          disabled={isLocked(`acc:switch:${acc.id}:auto_flower`)}
                          onCheckedChange={(checked) =>
                            handleToggleAccountSwitch(acc.id, 'auto_flower', Boolean(checked))
                          }
                        >
                          自动求小红花
                        </DropdownMenuCheckboxItem>
                        <DropdownMenuItem
                          onClick={() => {
                            const next = window.prompt(
                              `配置账号「${acc.nickname || acc.account_id}」独立代理（支持 http/https/socks5，留空清除；失败即停不回落本机 IP）`,
                              acc.proxy_url_masked || ''
                            )
                            if (next === null) return
                            void runLocked(`acc:proxy:${acc.id}`, async () => {
                              try {
                                await apiClient.patchAccount(acc.id, { proxy_url: next.trim() })
                                void qc.invalidateQueries({ queryKey: ['accounts'] })
                                if (next.trim()) {
                                  const tRes = await apiClient.testAccountProxy(acc.id)
                                  if (tRes.ok) {
                                    toast.success(`代理已保存并连通：${tRes.message}`)
                                  } else {
                                    toast.warning(`代理已保存但连通测试未通过：${tRes.message}`)
                                  }
                                } else {
                                  toast.success('已清除账号独立代理')
                                }
                              } catch (err) {
                                toast.error(errorMessage(err, '保存账号代理失败'))
                              }
                            })
                          }}
                        >
                          <KeyRound className="size-3.5" />
                          {acc.has_proxy ? '修改/清除独立代理' : '设置独立代理'}
                        </DropdownMenuItem>
                        <DropdownMenuCheckboxItem
                          checked={Boolean(acc.enabled)}
                          disabled={isLocked(`acc:switch:${acc.id}:enabled`)}
                          onCheckedChange={(checked) =>
                            handleToggleAccountSwitch(acc.id, 'enabled', Boolean(checked))
                          }
                        >
                          启用后台连接
                        </DropdownMenuCheckboxItem>

                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          disabled={isLocked(`acc:del:${acc.id}`)}
                          onClick={() => setDeleteTarget(acc)}
                        >
                          <Trash2 className="size-3.5" />
                          移除账号
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </div>
                </div>

                {/* Subtle Conditional Footer Strip for Sync Progress or Error */}
                {hasFooterInfo && (
                  <div className="space-y-1.5 border-t border-border/60 bg-muted/20 px-4 py-2.5 text-xs">
                    {(acc.keepalive_error || acc.last_error) && (
                      <div className="flex items-start gap-1.5 text-destructive break-all">
                        <AlertCircle className="mt-0.5 size-3.5 shrink-0" />
                        <span>{acc.keepalive_error || acc.last_error}</span>
                      </div>
                    )}

                    {syncRunning && (
                      <div className="space-y-1.5">
                        <div className="flex items-center justify-between text-[11px]">
                          <span className="text-muted-foreground">
                            {hSync?.message || '正在同步闲鱼商品、历史订单与聊天记录…'}
                          </span>
                          <span className="font-medium tabular-nums">{syncPercent}%</span>
                        </div>
                        <Progress value={syncPercent} className="h-1.5" />
                      </div>
                    )}

                    {hSync?.error && (
                      <p className="break-all text-[11px] text-destructive">{hSync.error}</p>
                    )}

                    {!syncRunning && hSync?.status === 'success' && (
                      <div className="flex flex-wrap items-center justify-between gap-2 text-muted-foreground">
                        <span>
                          最近同步完成
                          {hSync.counts?.items_synced !== undefined
                            ? ` · 商品 ${hSync.counts.items_synced} 件`
                            : ''}
                          {hSync.counts?.fetched !== undefined
                            ? ` · 订单 ${hSync.counts.fetched} 笔`
                            : ''}
                          {(hSync.last_sync_at || hSync.last_full_sync_at) &&
                            ` · ${formatDateTime(hSync.last_sync_at || hSync.last_full_sync_at)}`}
                        </span>
                        <button
                          type="button"
                          onClick={() => navigate(`/items?account_id=${acc.id}`)}
                          className="font-medium text-foreground hover:underline cursor-pointer"
                        >
                          管理该账号商品
                        </button>
                      </div>
                    )}
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}

      {/* Quiet Collapsible Advanced CookieCloud / Manual Cookie Access */}
      <div className="rounded-lg border border-border bg-card">
        <button
          type="button"
          aria-expanded={advancedOpen}
          onClick={() => setAdvancedOpen((v) => !v)}
          className="flex min-h-11 w-full items-center justify-between gap-3 px-4 py-3 text-left hover:bg-muted/30 transition-colors cursor-pointer rounded-lg"
        >
          <span className="text-xs font-medium text-muted-foreground">
            高级登录方式（浏览器同步 / 手动粘贴登录凭证）
          </span>
          {advancedOpen ? (
            <ChevronDown className="size-4 shrink-0 text-muted-foreground" />
          ) : (
            <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
          )}
        </button>

        {advancedOpen && (
          <div className="space-y-3 border-t border-border/60 px-4 py-3.5">
            <p className="text-xs text-muted-foreground">
              日常推荐使用右上角「扫码添加账号」。如需通过浏览器 CookieCloud 扩展同步登录态或手动导入抓包 Cookie，可使用以下工具：
            </p>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-9 text-xs"
                onClick={() => {
                  setCcPullResult(null)
                  setCookieCloudOpen(true)
                }}
              >
                <Cloud className="size-3.5" />
                浏览器扩展同步登录
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-9 text-xs"
                onClick={() => setPasteOpen(true)}
              >
                <Plus className="size-3.5" />
                手动粘贴 Cookie 添加账号
              </Button>
              {accounts.map((acc) => (
                <Button
                  key={acc.id}
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="min-h-9 text-xs"
                  onClick={() => {
                    setReplaceTarget(acc)
                    setReplaceNickname(acc.nickname || '')
                    setReplaceCookie('')
                  }}
                >
                  <KeyRound className="size-3.5" />
                  替换「{acc.nickname || acc.account_id}」Cookie
                </Button>
              ))}
            </div>
          </div>
        )}
      </div>

      {/* QR Login Dialog */}
      {qrOpen && (
        <React.Suspense fallback={null}>
          <QrLoginDialog
            open={qrOpen}
            onOpenChange={setQrOpen}
            onSuccess={(msg) => {
              toast.success(msg)
              void qc.invalidateQueries({ queryKey: ['accounts'] })
              void qc.invalidateQueries({ queryKey: ['dashboard'] })
            }}
          />
        </React.Suspense>
      )}

      {/* Persistent Chromium Browser Keeper Dialog */}
      <BrowserKeeperDialog
        open={Boolean(browserDialogTarget)}
        account={browserDialogTarget}
        onOpenChange={(open) => {
          if (!open) {
            setBrowserDialogTarget(null)
            void qc.invalidateQueries({ queryKey: ['browser-keeper-status'] })
          }
        }}
        onSuccess={(msg) => {
          toast.success(msg)
          void qc.invalidateQueries({ queryKey: ['accounts'] })
          void qc.invalidateQueries({ queryKey: ['browser-keeper-status'] })
          void qc.invalidateQueries({ queryKey: ['dashboard'] })
        }}
      />

      {/* Paste New Account Dialog */}
      <Dialog open={pasteOpen} onOpenChange={setPasteOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>手动粘贴 Cookie 添加账号</DialogTitle>
            <DialogDescription>
              粘贴浏览器开发者工具中 goofish.com 请求头的完整 Cookie 字符串。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="new-acc-nick">备注名称（选填）</Label>
              <Input
                id="new-acc-nick"
                placeholder="例如：主号-数字商品店"
                value={newNickname}
                onChange={(e) => setNewNickname(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="new-acc-cookie">完整 Cookie 字符串 *</Label>
              <Textarea
                id="new-acc-cookie"
                rows={5}
                spellCheck={false}
                autoComplete="off"
                className="font-mono text-xs"
                placeholder="unb=221...; cookie2=...; _m_h5_tk=...; _tb_token_=..."
                value={newCookie}
                onChange={(e) => setNewCookie(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              className="min-h-9"
              onClick={() => setPasteOpen(false)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey="acc:create"
              className="min-h-9"
              externalLoading={createMutation.isPending}
              loadingText="正在保存…"
              disabled={!newCookie.trim()}
              onAction={() =>
                runLocked('acc:create', () => createMutation.mutateAsync())
              }
            >
              保存账号
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Replace Cookie Dialog */}
      <Dialog open={Boolean(replaceTarget)} onOpenChange={(o) => !o && setReplaceTarget(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>
              替换 Cookie：{replaceTarget?.nickname || replaceTarget?.account_id}
            </DialogTitle>
            <DialogDescription>
              粘贴最新的 goofish.com Cookie 覆盖原凭证并自动重连。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="rep-nick">备注名称</Label>
              <Input
                id="rep-nick"
                value={replaceNickname}
                onChange={(e) => setReplaceNickname(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="rep-cookie">新 Cookie 字符串 *</Label>
              <Textarea
                id="rep-cookie"
                rows={5}
                spellCheck={false}
                autoComplete="off"
                className="font-mono text-xs"
                placeholder="unb=...; cookie2=...; _m_h5_tk=..."
                value={replaceCookie}
                onChange={(e) => setReplaceCookie(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              className="min-h-9"
              onClick={() => setReplaceTarget(null)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey={`acc:replace:${replaceTarget?.id ?? 'none'}`}
              className="min-h-9"
              externalLoading={replaceCookieMutation.isPending}
              loadingText="正在替换…"
              disabled={!replaceCookie.trim() || !replaceTarget}
              onAction={() => {
                if (!replaceTarget) return
                return runLocked(`acc:replace:${replaceTarget.id}`, () =>
                  replaceCookieMutation.mutateAsync()
                )
              }}
            >
              确认替换
            </ActionLockButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Mobile PC-Free Relogin Link Dialog */}
      <Dialog
        open={Boolean(reloginTarget)}
        onOpenChange={(o) => {
          if (!o) {
            setReloginTarget(null)
            setReloginData(null)
            setReloginError('')
          }
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              远程重登链接：{reloginTarget?.nickname || reloginTarget?.account_id}
            </DialogTitle>
            <DialogDescription>
              将下方一次性链接发送到手机打开（或使用手机扫码），无需登录后台即可直接唤起闲鱼 App 恢复连接。
            </DialogDescription>
          </DialogHeader>

          {reloginLoading ? (
            <div className="flex flex-col items-center gap-2 py-8 text-xs text-muted-foreground">
              <Loader2 className="size-6 animate-spin text-foreground" />
              正在生成一次性安全链接…
            </div>
          ) : reloginError ? (
            <Alert variant="destructive">
              <AlertCircle className="size-4" />
              <AlertDescription className="text-xs">{reloginError}</AlertDescription>
            </Alert>
          ) : (
            <div className="space-y-4">
              {reloginQrSvg && (
                <div className="mx-auto flex size-48 items-center justify-center rounded-lg border border-border bg-white p-2.5">
                  <svg
                    viewBox={reloginQrSvg.viewBox}
                    className="size-full"
                    shapeRendering="crispEdges"
                    role="img"
                    aria-label="远程重登链接二维码"
                  >
                    <rect width="100%" height="100%" fill="#ffffff" />
                    <path d={reloginQrSvg.d} fill="#111827" />
                  </svg>
                </div>
              )}

              <div className="flex items-center gap-2">
                <Input
                  readOnly
                  aria-label="远程重登专属链接"
                  value={reloginUrl}
                  className="h-9 font-mono text-xs"
                />
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-9 shrink-0"
                  onClick={async () => {
                    const ok = await copyToClipboard(reloginUrl)
                    if (ok) {
                      setReloginCopied(true)
                      toast.success('重登链接已复制')
                      window.setTimeout(() => setReloginCopied(false), 1800)
                    }
                  }}
                >
                  {reloginCopied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
                  {reloginCopied ? '已复制' : '复制链接'}
                </Button>
              </div>

              <div className="rounded-lg border border-border bg-muted/30 p-3 text-xs space-y-1 text-muted-foreground">
                {reloginData?.expires_at && (
                  <div>
                    有效期至：
                    <span className="font-medium text-foreground tabular-nums">
                      {formatDateTime(reloginData.expires_at)}
                    </span>
                    （单次有效，完成后自动失效）
                  </div>
                )}
                <div>
                  启用消息通知后，当账号登录过期时系统会自动推送此远程重登链接。
                </div>
              </div>
            </div>
          )}

          <DialogFooter className="flex items-center justify-between sm:justify-between">
            {reloginUrl ? (
              <Button asChild type="button" variant="ghost" className="min-h-9">
                <a href={reloginUrl} target="_blank" rel="noreferrer">
                  <ExternalLink className="size-3.5" />
                  预览重登页
                </a>
              </Button>
            ) : (
              <span />
            )}
            <Button
              type="button"
              variant="outline"
              className="min-h-9"
              onClick={() => setReloginTarget(null)}
            >
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* CookieCloud Quick Sync Dialog */}
      <Dialog open={cookieCloudOpen} onOpenChange={setCookieCloudOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>CookieCloud 浏览器凭证同步</DialogTitle>
            <DialogDescription>
              配合桌面浏览器 CookieCloud 扩展加密同步闲鱼登录态与风控验证凭证。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="flex flex-wrap items-center gap-2">
              <ActionLockButton
                lockKey="acc:cc:gen"
                size="sm"
                className="min-h-9"
                externalLoading={ccGenMutation.isPending}
                loadingText="生成中…"
                onAction={() =>
                  runLocked('acc:cc:gen', () => ccGenMutation.mutateAsync())
                }
              >
                <Wand2 className="size-3.5" />
                生成本地接收凭据
              </ActionLockButton>
              <ActionLockButton
                lockKey="acc:cc:pull"
                variant="outline"
                size="sm"
                className="min-h-9"
                externalLoading={ccPullMutation.isPending}
                loadingText="同步中…"
                onAction={() =>
                  runLocked('acc:cc:pull', () => ccPullMutation.mutateAsync())
                }
              >
                <RefreshCw className="size-3.5" />
                立即拉取同步
              </ActionLockButton>
            </div>

            <div className="space-y-2.5 rounded-lg border border-border bg-muted/25 p-3 text-xs">
              <div className="space-y-1">
                <Label htmlFor="acc-cc-push-url" className="text-[11px] text-muted-foreground">
                  本地接收端服务器地址
                </Label>
                <div className="flex items-center gap-1.5">
                  <Input
                    id="acc-cc-push-url"
                    readOnly
                    value={
                      ccCreds?.push_server_url ||
                      `${typeof window !== 'undefined' ? window.location.origin : ''}/api/public/cookiecloud`
                    }
                    className="h-8 font-mono text-xs"
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="icon-sm"
                    aria-label="复制接收端服务器地址"
                    onClick={async () => {
                      const val =
                        ccCreds?.push_server_url ||
                        `${typeof window !== 'undefined' ? window.location.origin : ''}/api/public/cookiecloud`
                      if (await copyToClipboard(val)) toast.success('服务器地址已复制')
                    }}
                  >
                    <Copy className="size-3.5" />
                  </Button>
                </div>
              </div>

              <div className="grid gap-2.5 sm:grid-cols-2">
                <div className="space-y-1">
                  <Label htmlFor="acc-cc-uuid" className="text-[11px] text-muted-foreground">
                    UUID
                  </Label>
                  <div className="flex items-center gap-1.5">
                    <Input
                      id="acc-cc-uuid"
                      spellCheck={false}
                      autoComplete="off"
                      value={ccUuid}
                      onChange={(e) => setCcUuid(e.target.value)}
                      placeholder="UUID"
                      className="h-8 font-mono text-xs"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      size="icon-sm"
                      aria-label="复制 CookieCloud UUID"
                      disabled={!ccUuid.trim()}
                      onClick={async () => {
                        if (await copyToClipboard(ccUuid.trim())) toast.success('UUID 已复制')
                      }}
                    >
                      <Copy className="size-3.5" />
                    </Button>
                  </div>
                </div>
                <div className="space-y-1">
                  <Label htmlFor="acc-cc-pwd" className="text-[11px] text-muted-foreground">
                    端对端加密密码
                  </Label>
                  <div className="flex items-center gap-1.5">
                    <Input
                      id="acc-cc-pwd"
                      type={ccCreds ? 'text' : 'password'}
                      spellCheck={false}
                      autoComplete="off"
                      value={ccPassword}
                      onChange={(e) => setCcPassword(e.target.value)}
                      placeholder={
                        settingsQuery.data?.cookiecloud_password_set
                          ? '•••••••• 已保存，留空沿用'
                          : '端对端加密密码'
                      }
                      className="h-8 font-mono text-xs"
                    />
                    <Button
                      type="button"
                      variant="outline"
                      size="icon-sm"
                      aria-label="复制端对端加密密码"
                      disabled={!ccPassword.trim()}
                      onClick={async () => {
                        if (await copyToClipboard(ccPassword.trim()))
                          toast.success('端对端加密密码已复制')
                      }}
                    >
                      <Copy className="size-3.5" />
                    </Button>
                  </div>
                </div>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="acc-cc-url" className="text-xs">
                外部 CookieCloud URL（选填，留空则从本地接收端读取）
              </Label>
              <Input
                id="acc-cc-url"
                spellCheck={false}
                autoComplete="off"
                placeholder="https://cookiecloud.example.com"
                value={ccUrl}
                onChange={(e) => setCcUrl(e.target.value)}
              />
            </div>

            {ccPullResult && (
              <Alert>
                <Cloud className="size-4" />
                <AlertDescription className="text-xs space-y-1">
                  <div className="font-medium text-foreground">{ccPullResult.message}</div>
                  <div className="text-muted-foreground">
                    账号：{ccPullResult.nickname || ccPullResult.account_id} · 合并{' '}
                    {ccPullResult.cookies_merged} 条 Cookie
                    {ccPullResult.has_x5sec ? ' · 含验证凭证' : ''}
                  </div>
                </AlertDescription>
              </Alert>
            )}
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              className="min-h-9"
              onClick={() => setCookieCloudOpen(false)}
            >
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`移除闲鱼账号「${deleteTarget?.nickname || deleteTarget?.account_id || ''}」？`}
        description="仅解除本后台对该账号的连接与自动化任务，不会影响闲鱼平台上的商品与历史订单。"
        confirmLabel="确认移除"
        variant="destructive"
        loading={
          deleteMutation.isPending ||
          (deleteTarget ? isLocked(`acc:del:${deleteTarget.id}`) : false)
        }
        onConfirm={() => {
          if (deleteTarget) {
            const id = deleteTarget.id
            void runLocked(`acc:del:${id}`, () => deleteMutation.mutateAsync(id))
          }
        }}
      />
    </div>
  )
}
