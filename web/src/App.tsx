import * as React from 'react'
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Activity,
  Bot,
  Check,
  Copy,
  Database,
  ExternalLink,
  Loader2,
  PackageCheck,
  PlusCircle,
  Settings,
  Smartphone,
  Sparkles,
  Waypoints,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient, setCsrf } from '@/lib/api'
import { copyToClipboard, errorMessage, formatDateTime } from '@/lib/utils'
import type { Account, ReloginLinkResponse } from '@/types/index'
import { APP_NAV_GROUPS, AppShell } from '@/layouts/AppShell'
import { useActionLock } from '@/hooks/useActionLock'
import { useOnboarding } from '@/hooks/useOnboarding'
import { useRealtimeEvents } from '@/hooks/useRealtimeEvents'
import { CommandPalette, type CommandNavTarget } from '@/components/common/CommandPalette'
const QrLoginDialog = React.lazy(() =>
  import('@/pages/accounts/QrLoginDialog').then((m) => ({ default: m.QrLoginDialog }))
)
import { buildQrSvgPath, encodeQrMatrix } from '@/utils/qrcode'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

const LoginPage = React.lazy(() =>
  import('@/pages/auth/LoginPage').then((m) => ({ default: m.LoginPage }))
)
const DashboardPage = React.lazy(() =>
  import('@/pages/dashboard/DashboardPage').then((m) => ({ default: m.DashboardPage }))
)
const QuickStartPage = React.lazy(() =>
  import('@/pages/quickstart/QuickStartPage').then((m) => ({ default: m.QuickStartPage }))
)
const ItemsPage = React.lazy(() =>
  import('@/pages/items/ItemsPage').then((m) => ({ default: m.ItemsPage }))
)
const ProductCardsPage = React.lazy(() =>
  import('@/pages/cards/ProductCardsPage').then((m) => ({ default: m.ProductCardsPage }))
)
const PublishPage = React.lazy(() =>
  import('@/pages/publish/PublishPage').then((m) => ({ default: m.PublishPage }))
)
const OrdersPage = React.lazy(() =>
  import('@/pages/orders/OrdersPage').then((m) => ({ default: m.OrdersPage }))
)
const ChatPage = React.lazy(() =>
  import('@/pages/chat/ChatPage').then((m) => ({ default: m.ChatPage }))
)
const AutoReplyPage = React.lazy(() =>
  import('@/pages/chat/AutoReplyPage').then((m) => ({ default: m.AutoReplyPage }))
)
const ChannelsPage = React.lazy(() =>
  import('@/pages/channels/ChannelsPage').then((m) => ({ default: m.ChannelsPage }))
)
const DeliveryPage = React.lazy(() =>
  import('@/pages/delivery/DeliveryPage').then((m) => ({ default: m.DeliveryPage }))
)
const AccountsPage = React.lazy(() =>
  import('@/pages/accounts/AccountsPage').then((m) => ({ default: m.AccountsPage }))
)
const SettingsPage = React.lazy(() =>
  import('@/pages/settings/SettingsPage').then((m) => ({ default: m.SettingsPage }))
)
const RedeemPage = React.lazy(() =>
  import('@/pages/redeem/RedeemPage').then((m) => ({ default: m.RedeemPage }))
)
const MobileReloginPage = React.lazy(() =>
  import('@/pages/relogin/MobileReloginPage').then((m) => ({ default: m.MobileReloginPage }))
)

const SUB_COMMAND_TARGETS: CommandNavTarget[] = [
  {
    to: '/rules',
    label: '客服会话 · 自动回复与 AI 客服',
    hint: '关键词自动回复规则、AI 智能客服与议价防线',
    group: '日常经营',
    icon: Bot,
  },
  {
    to: '/items?tab=exposure',
    label: '商品管理 · 曝光擦亮',
    hint: '定时擦亮时段、低曝光诊断与一键翻新重发',
    group: '商品与履约',
    icon: Sparkles,
  },
  {
    to: '/publish',
    label: '商品管理 · 发布商品',
    hint: '发布新商品、AI 标题润色、违禁词检测与同行价格参考',
    group: '商品与履约',
    icon: PlusCircle,
  },
  {
    to: '/cards',
    label: '商品管理 · 商品模板',
    hint: '常用商品模板库，快速克隆上架',
    group: '商品与履约',
    icon: PackageCheck,
  },
  {
    to: '/delivery/stock',
    label: '自动发货 · 卡密库存',
    hint: '本地卡密批量粘贴导入、去重与核销追踪',
    group: '商品与履约',
    icon: Database,
  },
  {
    to: '/delivery/suppliers',
    label: '自动发货 · 自动货源',
    hint: '上游供应商接口接入、商品目录与余额监控',
    group: '商品与履约',
    icon: Waypoints,
  },
  {
    to: '/delivery/watchdog',
    label: '自动发货 · 缺货保护',
    hint: '上游断货与成本倒挂巡检，自动调价保护',
    group: '商品与履约',
    icon: Activity,
  },
  {
    to: '/settings',
    label: '账号与设置 · 系统设置',
    hint: '交易与自动评价、消息通知、AI 配置与安全设置',
    group: '店铺配置',
    icon: Settings,
  },
]

const COMMAND_NAV_TARGETS: CommandNavTarget[] = [
  ...APP_NAV_GROUPS.flatMap((group) =>
    group.items.map((item) => ({
      to: item.to,
      label: item.label,
      hint: item.hint,
      group: group.label,
      icon: item.icon,
    }))
  ),
  ...SUB_COMMAND_TARGETS,
]

function PageFallback() {
  return (
    <div className="flex min-h-[40vh] w-full items-center justify-center text-muted-foreground">
      <div className="flex items-center gap-2 text-xs">
        <Loader2 className="size-4 animate-spin text-foreground" />
        加载中…
      </div>
    </div>
  )
}

function ProtectedLayout() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()

  const meQuery = useQuery({
    queryKey: ['auth-me'],
    queryFn: async () => {
      const me = await apiClient.me()
      if (me.csrf_token) setCsrf(me.csrf_token)
      return me
    },
    retry: false,
    staleTime: 60_000,
  })

  React.useEffect(() => {
    const onUnauthorized = () => {
      setCsrf('')
      qc.removeQueries({ queryKey: ['auth-me'] })
      navigate('/login', { replace: true, state: { from: location.pathname + location.search } })
    }
    window.addEventListener('unauthorized', onUnauthorized)
    return () => window.removeEventListener('unauthorized', onUnauthorized)
  }, [navigate, location.pathname, location.search, qc])

  const isAuthenticated = Boolean(meQuery.data)
  const realtime = useRealtimeEvents(isAuthenticated)
  const onboarding = useOnboarding({ enabled: isAuthenticated })

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
    enabled: isAuthenticated,
  })

  const dashboardQuery = useQuery({
    queryKey: ['dashboard'],
    queryFn: apiClient.dashboard,
    enabled: isAuthenticated,
    refetchInterval: realtime.connected ? 120_000 : 30_000,
  })

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: apiClient.listAccounts,
    enabled: isAuthenticated,
    refetchInterval: realtime.connected ? 120_000 : 60_000,
  })
  const { isLocked, runLocked } = useActionLock()

  const [cmdOpen, setCmdOpen] = React.useState(false)
  const [qrOpen, setQrOpen] = React.useState(false)
  const keepaliveBusy = isLocked('app:keepalive')
  const [reloginModal, setReloginModal] = React.useState<{
    open: boolean
    account: Account | null
    loading: boolean
    data: ReloginLinkResponse | null
    error: string
  }>({ open: false, account: null, loading: false, data: null, error: '' })
  const [reloginCopied, setReloginCopied] = React.useState(false)

  const offlineAccounts = React.useMemo(
    () =>
      (accountsQuery.data ?? []).filter(
        (acc) => acc.enabled && acc.cookie_status !== 'valid' && acc.cookie_status !== 'ok'
      ),
    [accountsQuery.data]
  )

  const handleQuickKeepalive = async (targets: Account[]) => {
    if (targets.length === 0) return
    await runLocked('app:keepalive', async () => {
      let okCount = 0
      let failCount = 0
      for (const acc of targets) {
        try {
          const res = await apiClient.keepaliveAccount(acc.id)
          if (res.keepalive?.success) okCount += 1
          else failCount += 1
        } catch {
          failCount += 1
        }
      }
      void qc.invalidateQueries({ queryKey: ['accounts'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
      if (okCount > 0 && failCount === 0) {
        toast.success(`已恢复 ${okCount} 个闲鱼账号在线状态`)
      } else if (okCount > 0) {
        toast.warning(`已恢复 ${okCount} 个，另有 ${failCount} 个需扫码重登`)
      } else {
        toast.error('自动续期未通过，登录凭证已过期，请扫码重登')
      }
    })
  }

  const handleOpenMobileRelogin = async (account: Account) => {
    await runLocked(`app:relogin:${account.id}`, async () => {
      setReloginModal({ open: true, account, loading: true, data: null, error: '' })
      setReloginCopied(false)
      try {
        const res = await apiClient.createReloginLink(account.id)
        setReloginModal({ open: true, account, loading: false, data: res, error: '' })
      } catch (err) {
        setReloginModal({
          open: true,
          account,
          loading: false,
          data: null,
          error: errorMessage(err, '生成远程重登链接失败'),
        })
      }
    })
  }

  const reloginUrl = React.useMemo(() => {
    const data = reloginModal.data
    if (!data) return ''
    if (data.url && /^https?:\/\//i.test(data.url)) return data.url
    const origin = typeof window !== 'undefined' ? window.location.origin : ''
    const path = data.path || `/m/relogin?token=${encodeURIComponent(data.token)}`
    return `${origin}${path.startsWith('/') ? path : `/${path}`}`
  }, [reloginModal.data])

  const reloginQrSvg = React.useMemo(() => {
    if (!reloginUrl) return null
    const matrix = encodeQrMatrix(reloginUrl)
    return matrix ? buildQrSvgPath(matrix, 2) : null
  }, [reloginUrl])

  const toggleAutomationMutation = useMutation({
    mutationFn: (next: boolean) => apiClient.patchSettings({ automation_enabled: next }),
    onSuccess: (res) => {
      toast.success(
        res.automation_enabled
          ? '自动值守已开启'
          : '自动值守已暂停'
      )
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换自动值守开关失败')),
  })

  const quickSyncMutation = useMutation({
    mutationFn: apiClient.touchSync,
    onSuccess: (res) => {
      const count = res.triggered?.length ?? 0
      toast.success(
        count > 0 ? `已同步 ${count} 个在线账号数据` : '已触发数据同步'
      )
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
      void qc.invalidateQueries({ queryKey: ['accounts'] })
    },
    onError: (err) => toast.error(errorMessage(err, '同步闲鱼数据失败')),
  })

  const handleLogout = async () => {
    await runLocked('app:logout', async () => {
      try {
        await apiClient.logout()
      } catch {
        // ignore
      } finally {
        setCsrf('')
        qc.clear()
        navigate('/login', { replace: true })
      }
    })
  }

  if (meQuery.isLoading) {
    return (
      <div className="flex h-screen w-full items-center justify-center bg-background text-muted-foreground">
        <div className="flex items-center gap-2 text-xs">
          <Loader2 className="size-4 animate-spin text-foreground" />
          正在加载工作台…
        </div>
      </div>
    )
  }

  if (meQuery.isError || !meQuery.data) {
    return (
      <Navigate
        to="/login"
        replace
        state={{ from: location.pathname + location.search }}
      />
    )
  }

  const badges: Partial<Record<string, number>> = {}
  if (dashboardQuery.data?.orders_pending) {
    badges['/orders'] = dashboardQuery.data.orders_pending
  }

  const automationEnabled = Boolean(settingsQuery.data?.automation_enabled)

  return (
    <>
      <AppShell
        username={meQuery.data.username || 'admin'}
        automationEnabled={automationEnabled}
        automationBusy={toggleAutomationMutation.isPending || isLocked('app:automation')}
        onToggleAutomation={async (next) => {
          await runLocked('app:automation', async () => {
            try {
              await toggleAutomationMutation.mutateAsync(next)
            } catch {
              // handled by onError
            }
          })
        }}
        syncing={quickSyncMutation.isPending || isLocked('app:sync')}
        onQuickSync={async () => {
          await runLocked('app:sync', async () => {
            try {
              await quickSyncMutation.mutateAsync()
            } catch {
              // handled by onError
            }
          })
        }}
        onLogout={handleLogout}
        badges={badges}
        onboarding={onboarding}
        realtimeConnected={realtime.connected}
        onOpenCommandPalette={() => setCmdOpen(true)}
        offlineAccounts={offlineAccounts}
        keepaliveBusy={keepaliveBusy}
        onQuickKeepalive={handleQuickKeepalive}
        onOpenQrRecovery={() => setQrOpen(true)}
        onOpenMobileRelogin={handleOpenMobileRelogin}
      />

      <CommandPalette
        open={cmdOpen}
        onOpenChange={setCmdOpen}
        navTargets={COMMAND_NAV_TARGETS}
        onOpenQrLogin={() => setQrOpen(true)}
      />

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

      <Dialog
        open={reloginModal.open}
        onOpenChange={(open) => setReloginModal((prev) => ({ ...prev, open }))}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base">
              <Smartphone className="size-4 text-muted-foreground" />
              远程重登链接
            </DialogTitle>
            <DialogDescription>
              将下方二维码或链接发送至手机打开，可远程恢复闲鱼账号「
              {reloginModal.account?.nickname || reloginModal.account?.account_id}」
            </DialogDescription>
          </DialogHeader>

          {reloginModal.loading ? (
            <div className="flex flex-col items-center gap-2 py-8 text-xs text-muted-foreground">
              <Loader2 className="size-5 animate-spin text-foreground" />
              正在生成重登链接…
            </div>
          ) : reloginModal.error ? (
            <div className="rounded-md border border-destructive/30 bg-destructive/10 p-3 text-xs text-destructive">
              {reloginModal.error}
            </div>
          ) : (
            <div className="space-y-4">
              {reloginQrSvg && (
                <div className="mx-auto flex size-44 items-center justify-center rounded-lg border bg-white p-2.5">
                  <svg viewBox={reloginQrSvg.viewBox} className="size-full" shapeRendering="crispEdges">
                    <rect width="100%" height="100%" fill="#ffffff" />
                    <path d={reloginQrSvg.d} fill="#18181b" />
                  </svg>
                </div>
              )}
              <div className="flex items-center gap-2">
                <Input
                  readOnly
                  value={reloginUrl}
                  aria-label="远程重登链接地址"
                  className="h-9 font-mono text-xs"
                />
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-9"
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
                  {reloginCopied ? '已复制' : '复制'}
                </Button>
              </div>
              <div className="space-y-1 rounded-md border bg-muted/40 p-2.5 text-xs text-muted-foreground">
                {reloginModal.data?.expires_at && (
                  <div>有效期至：{formatDateTime(reloginModal.data.expires_at)}</div>
                )}
                <div>配置企业微信通知后，发送「重登」也可获取该链接。</div>
              </div>
            </div>
          )}

          <DialogFooter className="flex items-center justify-between sm:justify-between">
            {reloginUrl ? (
              <Button asChild type="button" variant="ghost" size="sm">
                <a href={reloginUrl} target="_blank" rel="noreferrer">
                  <ExternalLink className="size-3.5" />
                  新窗口打开
                </a>
              </Button>
            ) : (
              <span />
            )}
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => setReloginModal((prev) => ({ ...prev, open: false }))}
            >
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

function LoginRoute() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const location = useLocation()
  const from = (location.state as { from?: string } | null)?.from || '/dashboard'

  return (
    <LoginPage
      onSuccess={() => {
        void qc.invalidateQueries({ queryKey: ['auth-me'] })
        navigate(from === '/login' ? '/dashboard' : from, { replace: true })
      }}
    />
  )
}

export default function App() {
  return (
    <BrowserRouter>
      <React.Suspense fallback={<PageFallback />}>
        <Routes>
          {/* Public unauthenticated routes */}
          <Route path="/redeem" element={<RedeemPage />} />
          <Route path="/m/relogin" element={<MobileReloginPage />} />
          <Route path="/login" element={<LoginRoute />} />

          {/* Protected Admin Console */}
          <Route element={<ProtectedLayout />}>
            <Route index element={<Navigate to="/dashboard" replace />} />
            <Route path="/overview" element={<Navigate to="/dashboard" replace />} />
            <Route path="/quickstart" element={<QuickStartPage />} />
            <Route path="/dashboard" element={<DashboardPage />} />
            <Route path="/items" element={<ItemsPage />} />
            <Route path="/cards" element={<ProductCardsPage />} />
            <Route path="/publish" element={<PublishPage />} />
            <Route path="/orders" element={<OrdersPage />} />
            <Route path="/chat" element={<ChatPage />} />
            <Route path="/autoreply" element={<AutoReplyPage />} />
            <Route path="/rules" element={<AutoReplyPage />} />
            <Route path="/channels" element={<ChannelsPage />} />
            <Route path="/hub" element={<ChannelsPage />} />
            <Route path="/delivery" element={<DeliveryPage />} />
            <Route path="/delivery/:tab" element={<DeliveryPage />} />
            <Route path="/accounts" element={<AccountsPage />} />
            <Route path="/settings" element={<SettingsPage />} />
            <Route path="*" element={<Navigate to="/dashboard" replace />} />
          </Route>
        </Routes>
      </React.Suspense>
    </BrowserRouter>
  )
}
