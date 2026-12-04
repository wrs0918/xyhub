import * as React from 'react'
import { BrowserRouter, Navigate, Route, Routes, useLocation, useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { toast } from 'sonner'
import { apiClient, setCsrf } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import { AppShell } from '@/layouts/AppShell'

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

function PageFallback() {
  return (
    <div className="flex min-h-[40vh] w-full items-center justify-center text-muted-foreground">
      <div className="flex items-center gap-2 text-sm">
        <Loader2 className="size-4 animate-spin text-primary" />
        页面加载中…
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

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
    enabled: Boolean(meQuery.data),
  })

  const dashboardQuery = useQuery({
    queryKey: ['dashboard'],
    queryFn: apiClient.dashboard,
    enabled: Boolean(meQuery.data),
    refetchInterval: 30_000,
  })

  const toggleAutomationMutation = useMutation({
    mutationFn: (next: boolean) => apiClient.patchSettings({ automation_enabled: next }),
    onSuccess: (res) => {
      toast.success(res.automation_enabled ? '全局自动化已开启' : '全局自动化已暂停')
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换全局自动化失败')),
  })

  const quickSyncMutation = useMutation({
    mutationFn: apiClient.touchSync,
    onSuccess: (res) => {
      const count = res.triggered?.length ?? 0
      toast.success(count > 0 ? `已触发 ${count} 个在线账号即时同步` : '已触发即时同步')
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
      void qc.invalidateQueries({ queryKey: ['accounts'] })
    },
    onError: (err) => toast.error(errorMessage(err, '触发同步失败')),
  })

  const handleLogout = async () => {
    try {
      await apiClient.logout()
    } catch {
      // ignore
    } finally {
      setCsrf('')
      qc.clear()
      navigate('/login', { replace: true })
    }
  }

  if (meQuery.isLoading) {
    return (
      <div className="flex h-screen w-full items-center justify-center bg-background text-muted-foreground">
        <div className="flex items-center gap-2 text-sm">
          <Loader2 className="size-4 animate-spin text-primary" />
          正在加载控制台…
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

  return (
    <AppShell
      username={meQuery.data.username || 'admin'}
      automationEnabled={Boolean(settingsQuery.data?.automation_enabled)}
      automationBusy={toggleAutomationMutation.isPending}
      onToggleAutomation={(next) => toggleAutomationMutation.mutate(next)}
      syncing={quickSyncMutation.isPending}
      onQuickSync={() => quickSyncMutation.mutate()}
      onLogout={handleLogout}
      badges={badges}
    />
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
