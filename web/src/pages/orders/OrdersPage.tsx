import { lazy, Suspense, useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowDownWideNarrow,
  ChevronLeft,
  ChevronRight,
  ClipboardList,
  DollarSign,
  Eye,
  History,
  Loader2,
  MessageCircle,
  MessageSquareHeart,
  MoreHorizontal,
  RefreshCw,
  Scale,
  Search,
  Send,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatDateTime,
  formatPrice,
  getChannelMeta,
  parseApiTimestampMs,
} from '@/lib/utils'
import type { OrderRecord } from '@/types/index'
import { useActionLock } from '@/hooks/useActionLock'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { getOrderStatusToneMeta } from '@/lib/status-tokens'
import {
  ForceFulfillConfirmDialog,
  isAlreadyFulfilledOrder,
} from '@/components/common/ForceFulfillConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { Skeleton } from '@/components/ui/skeleton'
import {
  classifyOrderForTab,
  classifyOrderTab,
  compareOrdersAbnormalFirst,
  getConciseErrorTag,
  getFulfillmentStatusMeta,
  getOrderPriorityMeta,
  type OpenChatTarget,
  type OrderTab,
} from './orderHelpers'
import { EvidencePackDialog } from './EvidencePackDialog'

const OrderDrawer = lazy(() =>
  import('./OrderDrawer').then((m) => ({ default: m.OrderDrawer }))
)
const OrderNudgeDialog = lazy(() =>
  import('./OrderNudgeDialog').then((m) => ({ default: m.OrderNudgeDialog }))
)

const PAGE_SIZE = 20

type OrderSortMode = 'abnormal_first' | 'newest'

export interface OrdersPageProps {
  initialStatus?: string
  initialKeyword?: string
  onOpenChat?: (target: OpenChatTarget) => void
}

export function OrdersPage(props: OrdersPageProps = {}) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams, setSearchParams] = useSearchParams()

  const validTabs: OrderTab[] = [
    'all',
    'pending_pay',
    'pending_ship',
    'shipped',
    'pending_rate',
    'refund',
    'completed',
    'closed',
  ]
  const resolveStatusParam = (raw: string | null | undefined): OrderTab =>
    raw && validTabs.includes(raw as OrderTab) ? (raw as OrderTab) : 'all'

  const resolveSortParam = (raw: string | null | undefined): OrderSortMode =>
    raw === 'newest' ? 'newest' : 'abnormal_first'

  const [statusTab, setStatusTab] = useState<OrderTab>(
    resolveStatusParam(searchParams.get('status') || props.initialStatus)
  )
  const [sortMode, setSortMode] = useState<OrderSortMode>(
    resolveSortParam(searchParams.get('sort'))
  )
  const [channelFilter, setChannelFilter] = useState<string>(
    searchParams.get('channel') || 'all'
  )
  const [accountFilter, setAccountFilter] = useState<string>(
    searchParams.get('accountId') || 'all'
  )
  const [searchText, setSearchText] = useState<string>(
    searchParams.get('q') || props.initialKeyword || ''
  )

  useEffect(() => {
    const paramStatus = searchParams.get('status')
    setStatusTab(resolveStatusParam(paramStatus || props.initialStatus))
    setSortMode(resolveSortParam(searchParams.get('sort')))
    const paramQ = searchParams.get('q')
    setSearchText(paramQ !== null ? paramQ : props.initialKeyword || '')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchParams])

  const { isLocked, runLocked } = useActionLock()
  const syncing = isLocked('orders:sync')
  const historySyncing = isLocked('orders:history-sync')
  const costSyncing = isLocked('orders:sync-cost')
  const [pageIndex, setPageIndex] = useState(0)

  const [drawerOrderSnapshot, setDrawerOrderSnapshot] = useState<OrderRecord | null>(null)
  const [evidenceOrder, setEvidenceOrder] = useState<OrderRecord | null>(null)
  const [nudgeOrder, setNudgeOrder] = useState<OrderRecord | null>(null)
  const [quickFulfillOrder, setQuickFulfillOrder] = useState<OrderRecord | null>(null)

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const ordersQuery = useQuery({
    queryKey: ['orders', accountFilter, channelFilter, sortMode],
    queryFn: () =>
      apiClient.listOrders({
        account_id: accountFilter !== 'all' ? Number(accountFilter) : undefined,
        channel: channelFilter !== 'all' ? channelFilter : undefined,
        sort: sortMode,
        limit: 500,
      }),
  })

  const accounts = accountsQuery.data ?? []
  const allOrders = ordersQuery.data ?? []
  const nowMs = ordersQuery.dataUpdatedAt || Date.now()

  const drawerOrder = useMemo(() => {
    if (!drawerOrderSnapshot) return null
    return allOrders.find((o) => o.id === drawerOrderSnapshot.id) ?? drawerOrderSnapshot
  }, [allOrders, drawerOrderSnapshot])

  const isOrderNeedingFulfillmentAttention = (o: OrderRecord) => {
    const tab = classifyOrderForTab(o)
    const statusLower = (o.status || '').trim().toLowerCase()
    if (
      tab === 'closed' ||
      tab === 'refund' ||
      statusLower === 'refunded' ||
      statusLower === '已退款'
    ) {
      return false
    }
    const fs = (o.fulfillment_status || 'pending').trim().toLowerCase()
    return (
      tab === 'pending_ship' ||
      fs === 'failed' ||
      fs === 'delivery_pending' ||
      fs === 'webhook_pending'
    )
  }

  const isAbnormalFulfillmentOrder = (o: OrderRecord) => {
    const tab = classifyOrderForTab(o)
    const statusLower = (o.status || '').trim().toLowerCase()
    if (
      tab === 'closed' ||
      tab === 'refund' ||
      statusLower === 'refunded' ||
      statusLower === '已退款'
    ) {
      return false
    }
    const fs = (o.fulfillment_status || 'pending').trim().toLowerCase()
    return fs === 'failed' || fs === 'delivery_pending' || fs === 'webhook_pending'
  }

  const isPendingRateOrder = (o: OrderRecord) =>
    classifyOrderForTab(o) === 'pending_rate' ||
    (classifyOrderTab(o.status) === 'completed' &&
      !o.rated_at &&
      (o.channel || 'xianyu').toLowerCase() === 'xianyu')

  const counts = useMemo(() => {
    const c = {
      all: allOrders.length,
      pending_pay: 0,
      pending_ship: 0,
      abnormal_fulfill: 0,
      failed_fulfill: 0,
      shipped: 0,
      pending_rate: 0,
      refund: 0,
      completed: 0,
      closed: 0,
    }
    for (const o of allOrders) {
      const tab = classifyOrderForTab(o)
      if (isOrderNeedingFulfillmentAttention(o)) {
        c.pending_ship++
      }
      if (isAbnormalFulfillmentOrder(o)) {
        c.abnormal_fulfill++
        if ((o.fulfillment_status || '').trim().toLowerCase() === 'failed') {
          c.failed_fulfill++
        }
      }
      if (tab !== 'other' && tab !== 'pending_ship' && tab in c) {
        c[tab]++
      }
      if (tab !== 'pending_rate' && isPendingRateOrder(o)) {
        c.pending_rate++
      }
    }
    return c
  }, [allOrders])

  const filteredOrders = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    const matched = allOrders.filter((o) => {
      if (statusTab !== 'all') {
        if (statusTab === 'pending_rate') {
          if (!isPendingRateOrder(o)) return false
        } else if (statusTab === 'pending_ship') {
          if (!isOrderNeedingFulfillmentAttention(o)) return false
        } else if (classifyOrderForTab(o) !== statusTab) {
          return false
        }
      }
      if (kw) {
        const errTag = getConciseErrorTag(o.error_category, o.fulfillment_error) || ''
        const hay =
          `${o.order_no} ${o.item_title} ${o.sku_spec ?? ''} ${o.buyer_id} ${o.buyer_nick ?? ''} ${o.platform_item_id ?? ''} ${o.upstream_order_id ?? ''} ${o.error_category ?? ''} ${errTag} ${o.fulfillment_error ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })

    const copy = matched.slice()
    if (sortMode === 'abnormal_first') {
      copy.sort((a, b) => compareOrdersAbnormalFirst(a, b, nowMs))
    } else {
      copy.sort((a, b) => {
        const tsA = parseApiTimestampMs(a.order_created_at || a.paid_at)
        const tsB = parseApiTimestampMs(b.order_created_at || b.paid_at)
        if (tsA !== tsB) return tsB - tsA
        return b.id - a.id
      })
    }
    return copy
  }, [allOrders, statusTab, searchText, sortMode, nowMs])

  const executeOrderFulfill = async (order: OrderRecord) => {
    await runLocked(`fulfill:${order.id}`, async () => {
      const cat = classifyOrderTab(order.status)
      const fs = (order.fulfillment_status || 'pending').trim().toLowerCase()
      try {
        const res = await apiClient.fulfillOrder(order.id, {
          dry_run: false,
          force_retry:
            fs === 'failed' ||
            fs === 'delivery_pending' ||
            fs === 'webhook_pending' ||
            fs === 'processing' ||
            fs === 'delivered' ||
            fs === 'success' ||
            fs === 'fulfilled' ||
            cat === 'shipped' ||
            cat === 'completed' ||
            cat === 'pending_rate',
        })
        setQuickFulfillOrder((prev) => (prev?.id === order.id ? null : prev))
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
        void queryClient.invalidateQueries({ queryKey: ['order-logs', order.id] })
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        toast.success(res.message || '已完成自动发货并更新平台状态')
      } catch (err) {
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
        void queryClient.invalidateQueries({ queryKey: ['order-logs', order.id] })
        toast.error(errorMessage(err, '发货或补发未成功，请打开订单详情查看原因'))
      }
    })
  }

  const handleInstantOrConfirmedFulfill = (order: OrderRecord) => {
    if (isLocked(`fulfill:${order.id}`)) return
    if (isAlreadyFulfilledOrder(order)) {
      setQuickFulfillOrder(order)
    } else {
      void executeOrderFulfill(order)
    }
  }

  const updateUrlParams = (patch: {
    status?: OrderTab
    q?: string
    sort?: OrderSortMode
  }) => {
    const nextParams = new URLSearchParams(searchParams)
    if (patch.status !== undefined) {
      if (patch.status === 'all') nextParams.delete('status')
      else nextParams.set('status', patch.status)
    }
    if (patch.q !== undefined) {
      if (!patch.q.trim()) nextParams.delete('q')
      else nextParams.set('q', patch.q)
    }
    if (patch.sort !== undefined) {
      if (patch.sort === 'abnormal_first') nextParams.delete('sort')
      else nextParams.set('sort', patch.sort)
    }
    setSearchParams(nextParams, { replace: true })
  }

  const handleStatusTabChange = (next: OrderTab) => {
    const resolved = resolveStatusParam(next)
    setStatusTab(resolved)
    updateUrlParams({ status: resolved })
  }

  const handleSortModeChange = (next: string) => {
    const resolved = resolveSortParam(next)
    setSortMode(resolved)
    updateUrlParams({ sort: resolved })
  }

  const handleSearchChange = (val: string) => {
    setSearchText(val)
    updateUrlParams({ q: val })
  }

  const handleSyncOrders = async () => {
    await runLocked('orders:sync', async () => {
      try {
        const res = await apiClient.syncOrders(
          accountFilter !== 'all' ? Number(accountFilter) : undefined
        )
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        toast.success(
          res.message || `已同步 ${res.synced} 笔订单，自动发货 ${res.auto_fulfilled} 笔`
        )
      } catch (err) {
        toast.error(errorMessage(err, '刷新订单失败'))
      }
    })
  }

  const handleSyncCost = async () => {
    await runLocked('orders:sync-cost', async () => {
      try {
        const res = await apiClient.syncOrdersCost()
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
        void queryClient.invalidateQueries({ queryKey: ['analytics-profit'] })
        void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        toast.success(
          res.message ||
            `已对账 ${res.orders_reconciled} 笔订单成本，更新 ${res.products_updated} 个商品进价`
        )
      } catch (err) {
        toast.error(errorMessage(err, '同步成本失败'))
      }
    })
  }

  const handleHistorySync = async () => {
    if (isLocked('orders:history-sync')) return
    const targetId =
      accountFilter !== 'all'
        ? Number(accountFilter)
        : accounts.find((a) => a.enabled)?.id
    if (!targetId) {
      toast.info('请先绑定闲鱼账号')
      return
    }
    await runLocked('orders:history-sync', async () => {
      try {
        const res = await apiClient.startHistorySync(targetId, {
          scope: 'orders',
          mode: 'full',
        })
        toast.success(res.message || '已在后台启动历史订单同步（历史单不会触发自动发货）')
        void queryClient.invalidateQueries({ queryKey: ['orders'] })
      } catch (err) {
        toast.error(errorMessage(err, '导入历史订单失败'))
      }
    })
  }

  const handleOpenChat = (target: OpenChatTarget) => {
    if (props.onOpenChat) {
      props.onOpenChat(target)
      return
    }
    const params = new URLSearchParams()
    params.set('accountId', String(target.accountId))
    if (target.conversationId) params.set('conversationId', target.conversationId)
    if (target.buyerId) params.set('buyerId', target.buyerId)
    if (target.orderNo) params.set('orderNo', target.orderNo)
    if (target.itemId) params.set('itemId', target.itemId)
    navigate(`/chat?${params.toString()}`)
  }

  useEffect(() => {
    setPageIndex(0)
  }, [statusTab, channelFilter, accountFilter, searchText, sortMode])

  const totalPages = Math.max(1, Math.ceil(filteredOrders.length / PAGE_SIZE))
  const safePageIndex = Math.min(pageIndex, totalPages - 1)
  const pagedOrders = useMemo(
    () =>
      filteredOrders.slice(
        safePageIndex * PAGE_SIZE,
        (safePageIndex + 1) * PAGE_SIZE
      ),
    [filteredOrders, safePageIndex]
  )

  const statusTabs = useMemo(() => {
    const base: Array<{
      key: OrderTab
      label: string
      count: number
      tone: 'danger' | 'warning' | 'neutral'
    }> = [
      { key: 'all', label: '全部', count: counts.all, tone: 'neutral' },
      {
        key: 'pending_ship',
        label: '待发货',
        count: counts.pending_ship,
        tone:
          counts.abnormal_fulfill > 0
            ? 'danger'
            : counts.pending_ship > 0
              ? 'warning'
              : 'neutral',
      },
      { key: 'shipped', label: '已发货', count: counts.shipped, tone: 'neutral' },
      { key: 'completed', label: '已完成', count: counts.completed, tone: 'neutral' },
      {
        key: 'refund',
        label: '退款售后',
        count: counts.refund,
        tone: counts.refund > 0 ? 'danger' : 'neutral',
      },
      { key: 'pending_rate', label: '待评价', count: counts.pending_rate, tone: 'neutral' },
    ]
    if (counts.pending_pay > 0 || statusTab === 'pending_pay') {
      base.push({
        key: 'pending_pay',
        label: '待付款',
        count: counts.pending_pay,
        tone: 'neutral',
      })
    }
    base.push({ key: 'closed', label: '已关闭', count: counts.closed, tone: 'neutral' })
    return base
  }, [counts, statusTab])

  const renderOverflowMenu = (o: OrderRecord, canResend: boolean, isShipped: boolean) => {
    const canChat = Boolean(o.conversation_id || o.buyer_id)
    return (
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            aria-label="更多订单操作"
            className="h-7 w-7 p-0 text-muted-foreground hover:text-foreground"
            onClick={(e) => e.stopPropagation()}
          >
            <MoreHorizontal className="size-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-40 text-xs">
          <DropdownMenuItem
            className="text-xs"
            onClick={() => setDrawerOrderSnapshot(o)}
          >
            <Eye className="size-3.5" />
            查看详情
          </DropdownMenuItem>
          {canChat && (
            <DropdownMenuItem
              className="text-xs"
              onClick={() =>
                handleOpenChat({
                  accountId: o.account_id,
                  conversationId: o.conversation_id || undefined,
                  buyerId: o.buyer_id || undefined,
                  orderNo: o.order_no || undefined,
                  itemId: o.platform_item_id || undefined,
                })
              }
            >
              <MessageCircle className="size-3.5" />
              联系买家
            </DropdownMenuItem>
          )}
          {isShipped && (
            <DropdownMenuItem
              className="text-xs"
              onClick={() => setNudgeOrder(o)}
            >
              <MessageSquareHeart className="size-3.5" />
              提醒收货
            </DropdownMenuItem>
          )}
          <DropdownMenuItem
            className="text-xs"
            onClick={() => setEvidenceOrder(o)}
          >
            <Scale className="size-3.5" />
            导出证据包
          </DropdownMenuItem>
          {canResend && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                className="text-xs"
                onClick={() => handleInstantOrConfirmedFulfill(o)}
              >
                <Send className="size-3.5" />
                {isAlreadyFulfilledOrder(o) ? '强制重发' : '重新补发'}
              </DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>
    )
  }

  return (
    <div className="space-y-3.5">
      {/* Compact Title Row + Integrated Underline Status Tabs */}
      <div className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <h1 className="text-lg font-semibold tracking-tight text-foreground">订单</h1>
            {counts.failed_fulfill > 0 ? (
              <StatusBadge
                tone="danger"
                dot
                pulse
                label={`受阻 ${counts.failed_fulfill}`}
                className="tabular-nums"
              />
            ) : counts.refund > 0 ? (
              <StatusBadge
                tone="danger"
                dot
                label={`售后 ${counts.refund}`}
                className="tabular-nums"
              />
            ) : counts.pending_ship > 0 ? (
              <StatusBadge
                tone="warning"
                dot
                label={`待处理 ${counts.pending_ship}`}
                className="tabular-nums"
              />
            ) : null}
          </div>
        </div>

        {/* Horizontal Underline Status Tabs (Zero Card Box, Zero Emojis) */}
        <div
          role="tablist"
          aria-label="订单状态筛选"
          className="flex flex-wrap items-center gap-1 border-b border-border"
        >
          {statusTabs.map((tab) => {
            const active = statusTab === tab.key
            return (
              <button
                key={tab.key}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => handleStatusTabChange(tab.key)}
                className={cn(
                  '-mb-px inline-flex min-h-9 items-center gap-1.5 border-b-2 px-3 py-2 text-xs transition-colors cursor-pointer',
                  active
                    ? 'border-primary font-semibold text-primary dark:border-blue-400 dark:text-blue-300'
                    : 'border-transparent font-medium text-muted-foreground hover:border-border hover:text-foreground'
                )}
              >
                <span>{tab.label}</span>
                <span
                  className={cn(
                    'rounded px-1.5 py-0.5 font-mono text-[11px] leading-none tabular-nums',
                    tab.tone === 'danger' && tab.count > 0
                      ? 'bg-rose-500/14 text-rose-700 dark:bg-rose-500/22 dark:text-rose-300'
                      : tab.tone === 'warning' && tab.count > 0
                        ? 'bg-amber-500/15 text-amber-800 dark:bg-amber-500/22 dark:text-amber-300'
                        : active
                          ? 'bg-primary/10 text-primary dark:bg-primary/20 dark:text-blue-200'
                          : 'bg-muted text-muted-foreground'
                  )}
                >
                  {tab.count}
                </span>
              </button>
            )
          })}
        </div>
      </div>

      {/* Slim Single-Row Filter & Action Toolbar (Zero Outer Card Wrapper) */}
      <div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-full sm:w-60">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索订单号、买家或商品"
              spellCheck={false}
              autoComplete="off"
              value={searchText}
              onChange={(e) => handleSearchChange(e.target.value)}
              placeholder="搜索单号、买家、商品…"
              className="h-8 bg-card pl-8 text-xs"
            />
          </div>

          <Select value={channelFilter} onValueChange={setChannelFilter}>
            <SelectTrigger
              aria-label="按渠道筛选"
              className="h-8 w-[108px] bg-card text-xs"
            >
              <SelectValue placeholder="全部渠道" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部渠道</SelectItem>
              <SelectItem value="xianyu">闲鱼</SelectItem>
              <SelectItem value="ggsel">GGSel</SelectItem>
              <SelectItem value="sellauth">SellAuth</SelectItem>
              <SelectItem value="redeem">提卡页</SelectItem>
              <SelectItem value="inbound">Webhook</SelectItem>
            </SelectContent>
          </Select>

          {accounts.length > 0 && (
            <Select value={accountFilter} onValueChange={setAccountFilter}>
              <SelectTrigger
                aria-label="按账号筛选"
                className="h-8 w-[128px] bg-card text-xs"
              >
                <SelectValue placeholder="全部账号" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部账号</SelectItem>
                {accounts.map((acc) => (
                  <SelectItem key={acc.id} value={String(acc.id)}>
                    {acc.nickname || acc.account_id}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}

          <Select value={sortMode} onValueChange={handleSortModeChange}>
            <SelectTrigger
              aria-label="排序方式"
              className="h-8 w-[130px] bg-card text-xs"
            >
              <ArrowDownWideNarrow className="size-3.5 shrink-0 text-muted-foreground" />
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="abnormal_first">异常优先</SelectItem>
              <SelectItem value="newest">最新拍下</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            disabled={costSyncing}
            onClick={() => void handleSyncCost()}
          >
            <DollarSign className={cn('size-3.5', costSyncing && 'animate-pulse')} />
            {costSyncing ? '对账中…' : '同步成本'}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            disabled={historySyncing}
            onClick={() => void handleHistorySync()}
          >
            <History className={cn('size-3.5', historySyncing && 'animate-spin')} />
            {historySyncing ? '导入中…' : '导入历史'}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-2.5 text-xs"
            disabled={syncing}
            onClick={() => void handleSyncOrders()}
          >
            <RefreshCw className={cn('size-3.5', syncing && 'animate-spin')} />
            {syncing ? '刷新中…' : '刷新'}
          </Button>
        </div>
      </div>

      {/* Orders List: Mobile Cards (md:hidden) + Desktop Table (hidden md:block) */}
      {ordersQuery.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full rounded-lg" />
          ))}
        </div>
      ) : filteredOrders.length === 0 ? (
        <EmptyState
          icon={ClipboardList}
          title={
            statusTab === 'pending_ship'
              ? '当前无待发货或受阻订单'
              : statusTab === 'refund'
                ? '当前无退款售后订单'
                : '未找到符合筛选条件的订单'
          }
          description="可切换状态标签或点击刷新同步平台最新订单。"
          action={
            <ActionLockButton
              lockKey="orders:sync"
              variant="outline"
              size="sm"
              className="h-8 text-xs"
              externalLoading={syncing}
              loadingText="刷新中…"
              onAction={handleSyncOrders}
            >
              <RefreshCw className="size-3.5" />
              刷新订单
            </ActionLockButton>
          }
        />
      ) : (
        <div className="space-y-3">
          {/* Mobile Responsive Order Cards */}
          <div className="space-y-2.5 md:hidden">
            {pagedOrders.map((o) => {
              const chKey = (o.channel || 'xianyu').toLowerCase()
              const meta = getChannelMeta(o.channel)
              const orderTone = getOrderStatusToneMeta(o)
              const fulfillMeta = getFulfillmentStatusMeta(o)
              const prio = getOrderPriorityMeta(o, nowMs)
              const fsLower = (o.fulfillment_status || 'pending').trim().toLowerCase()
              const conciseError = getConciseErrorTag(o.error_category, o.fulfillment_error)
              const orderCat = classifyOrderTab(o.status)
              const statusLower = (o.status || '').trim().toLowerCase()
              const isRefunded = statusLower === 'refunded' || statusLower === '已退款'
              const isActiveRefund = orderCat === 'refund' && !isRefunded
              const isRecoveryStage =
                fsLower === 'failed' ||
                fsLower === 'delivery_pending' ||
                fsLower === 'webhook_pending'
              const isPendingShip =
                !isActiveRefund &&
                !isRefunded &&
                orderCat !== 'closed' &&
                (orderCat === 'pending_ship' || isRecoveryStage)
              const isShipped = orderCat === 'shipped'
              const canResend = orderCat !== 'closed' && !isRefunded
              const isRowRecovering = isLocked(`fulfill:${o.id}`)

              return (
                <div
                  key={o.id}
                  onClick={() => setDrawerOrderSnapshot(o)}
                  className={cn(
                    'rounded-lg border border-border bg-card p-3.5 space-y-2.5 cursor-pointer',
                    (prio.tier === 0 || prio.tier === 2) &&
                      'border-l-2 border-l-rose-500',
                    (prio.tier === 1 || (prio.tier === 3 && prio.isOverduePaid)) &&
                      'border-l-2 border-l-amber-500'
                  )}
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      {chKey !== 'xianyu' && (
                        <StatusBadge tone="neutral" label={meta.label} />
                      )}
                      <StatusBadge
                        tone={orderTone.tone}
                        label={orderTone.shortLabel || orderTone.label}
                        dot={orderTone.dot}
                        pulse={orderTone.pulse}
                      />
                      <StatusBadge
                        tone={fulfillMeta.tone}
                        label={fulfillMeta.label}
                        dot={fulfillMeta.dot}
                        pulse={fulfillMeta.pulse}
                      />
                    </div>
                    <span className="shrink-0 text-sm font-semibold text-foreground tabular-nums">
                      {formatPrice(o.amount_cny ?? o.amount)}
                    </span>
                  </div>

                  <div className="space-y-1">
                    <div className="line-clamp-2 text-sm font-medium leading-snug text-foreground">
                      {o.item_title}
                    </div>
                    {(o.sku_spec || o.quantity > 1) && (
                      <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                        {o.sku_spec && (
                          <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground">
                            {o.sku_spec}
                          </span>
                        )}
                        {o.quantity > 1 && (
                          <span className="rounded bg-amber-500/14 px-1.5 py-0.5 font-mono font-medium text-amber-800 dark:text-amber-300 tabular-nums">
                            × {o.quantity}
                          </span>
                        )}
                      </div>
                    )}
                  </div>

                  <div
                    className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground"
                    onClick={(e) => e.stopPropagation()}
                  >
                    <div className="flex min-w-0 items-center gap-1.5">
                      <CopyableText
                        value={o.order_no}
                        label="订单号"
                        truncateMaxWidth="max-w-[116px]"
                      />
                      <span>·</span>
                      <CopyableText
                        value={o.buyer_id}
                        display={o.buyer_nick || o.buyer_id}
                        label="买家 ID"
                        mono={!o.buyer_nick}
                        truncateMaxWidth="max-w-[96px]"
                      />
                    </div>
                    <span className="font-mono text-[11px] tabular-nums">
                      {formatDateTime(o.paid_at || o.order_created_at)}
                    </span>
                  </div>

                  {canResend && (isRecoveryStage || conciseError) && (
                    <div
                      className={cn(
                        'flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs',
                        fsLower === 'failed'
                          ? 'border-rose-500/30 bg-rose-500/[0.06] text-rose-800 dark:text-rose-200'
                          : 'border-amber-500/30 bg-amber-500/[0.06] text-amber-900 dark:text-amber-200'
                      )}
                    >
                      <AlertTriangle className="size-3.5 shrink-0" />
                      <span className="truncate font-medium">
                        {conciseError || fulfillMeta.stageSummary}
                      </span>
                    </div>
                  )}

                  <div
                    className="flex items-center justify-end gap-1.5 pt-0.5"
                    onClick={(e) => e.stopPropagation()}
                  >
                    {isPendingShip ? (
                      <Button
                        type="button"
                        size="sm"
                        variant={fsLower === 'failed' ? 'destructive' : 'default'}
                        className="h-8 px-3 text-xs font-medium"
                        disabled={isRowRecovering}
                        onClick={() => handleInstantOrConfirmedFulfill(o)}
                      >
                        {isRowRecovering ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <Send className="size-3.5" />
                        )}
                        {isRecoveryStage ? '补发' : '发货'}
                      </Button>
                    ) : isActiveRefund ? (
                      <Button
                        type="button"
                        variant="destructive"
                        size="sm"
                        className="h-8 px-3 text-xs font-medium"
                        onClick={() => setEvidenceOrder(o)}
                      >
                        <Scale className="size-3.5" />
                        证据包
                      </Button>
                    ) : isShipped ? (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 px-3 text-xs"
                        onClick={() => setNudgeOrder(o)}
                      >
                        <MessageSquareHeart className="size-3.5" />
                        催收
                      </Button>
                    ) : (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-8 px-2.5 text-xs text-muted-foreground hover:text-foreground"
                        onClick={() => setDrawerOrderSnapshot(o)}
                      >
                        详情
                      </Button>
                    )}

                    {renderOverflowMenu(o, canResend, isShipped)}
                  </div>
                </div>
              )
            })}
          </div>

          {/* Desktop Breathable High-Density Table */}
          <div className="hidden md:block min-w-0 max-w-full overflow-hidden rounded-lg border border-border bg-card">
            <Table>
              <TableHeader>
                <TableRow className="hover:bg-transparent">
                  <TableHead className="h-9 px-3.5 text-xs">商品与订单</TableHead>
                  <TableHead className="h-9 w-[112px] px-3 text-xs">实付</TableHead>
                  <TableHead className="h-9 w-[144px] px-3 text-xs">交易状态</TableHead>
                  <TableHead className="h-9 w-[184px] px-3 text-xs">履约状态</TableHead>
                  <TableHead className="h-9 w-[132px] px-3 text-xs">时间</TableHead>
                  <TableHead className="h-9 w-[124px] px-3.5 text-right text-xs">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {pagedOrders.map((o) => {
                  const chKey = (o.channel || 'xianyu').toLowerCase()
                  const meta = getChannelMeta(o.channel)
                  const orderTone = getOrderStatusToneMeta(o)
                  const fulfillMeta = getFulfillmentStatusMeta(o)
                  const prio = getOrderPriorityMeta(o, nowMs)
                  const fsLower = (o.fulfillment_status || 'pending').trim().toLowerCase()
                  const conciseError = getConciseErrorTag(
                    o.error_category,
                    o.fulfillment_error
                  )
                  const orderCat = classifyOrderTab(o.status)
                  const statusLower = (o.status || '').trim().toLowerCase()
                  const isRefunded =
                    statusLower === 'refunded' || statusLower === '已退款'
                  const isActiveRefund = orderCat === 'refund' && !isRefunded
                  const isRecoveryStage =
                    fsLower === 'failed' ||
                    fsLower === 'delivery_pending' ||
                    fsLower === 'webhook_pending'
                  const isPendingShip =
                    !isActiveRefund &&
                    !isRefunded &&
                    orderCat !== 'closed' &&
                    (orderCat === 'pending_ship' || isRecoveryStage)
                  const isShipped = orderCat === 'shipped'
                  const canResend = orderCat !== 'closed' && !isRefunded
                  const isRowRecovering = isLocked(`fulfill:${o.id}`)
                  const formattedTime = formatDateTime(o.paid_at || o.order_created_at)
                  const [datePart, timePart] = formattedTime.includes(' ')
                    ? formattedTime.split(' ')
                    : [formattedTime, '']

                  return (
                    <TableRow
                      key={o.id}
                      className={cn(
                        'cursor-pointer',
                        (prio.tier === 0 || prio.tier === 2) &&
                          'border-l-2 border-l-rose-500 bg-rose-500/[0.018]',
                        (prio.tier === 1 || (prio.tier === 3 && prio.isOverduePaid)) &&
                          'border-l-2 border-l-amber-500 bg-amber-500/[0.015]'
                      )}
                      onClick={() => setDrawerOrderSnapshot(o)}
                    >
                      {/* Col 1: Item & Order (non-Xianyu channel tag ONLY when channel !== 'xianyu') */}
                      <TableCell className="max-w-[340px] whitespace-normal px-3.5 py-2.5">
                        <div className="space-y-1">
                          <div className="flex items-center gap-1.5 min-w-0">
                            {chKey !== 'xianyu' && (
                              <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                                {meta.label}
                              </span>
                            )}
                            <span
                              className="line-clamp-1 text-sm font-medium text-foreground"
                              title={o.item_title}
                            >
                              {o.item_title}
                            </span>
                            {o.sku_spec && (
                              <span
                                title={o.sku_spec}
                                className="max-w-[120px] shrink-0 truncate rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground"
                              >
                                {o.sku_spec}
                              </span>
                            )}
                            {o.quantity > 1 && (
                              <span className="shrink-0 rounded bg-amber-500/14 px-1.5 py-0.5 font-mono text-[10px] font-medium text-amber-800 dark:text-amber-300 tabular-nums">
                                ×{o.quantity}
                              </span>
                            )}
                          </div>

                          <div className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
                            <CopyableText
                              value={o.order_no}
                              label="订单号"
                              truncateMaxWidth="max-w-[132px]"
                            />
                            <span className="shrink-0">·</span>
                            <CopyableText
                              value={o.buyer_id}
                              display={o.buyer_nick || o.buyer_id}
                              label="买家 ID"
                              mono={!o.buyer_nick}
                              truncateMaxWidth="max-w-[108px]"
                            />
                          </div>
                        </div>
                      </TableCell>

                      {/* Col 2: Amount & Cost */}
                      <TableCell className="px-3 py-2.5 whitespace-nowrap">
                        <div className="tabular-nums">
                          <div className="text-sm font-semibold text-foreground">
                            {formatPrice(o.amount_cny ?? o.amount)}
                          </div>
                          {o.cost_cny != null && o.cost_cny > 0 && (
                            <div className="text-[11px] text-muted-foreground">
                              成本 {formatPrice(o.cost_cny)}
                            </div>
                          )}
                        </div>
                      </TableCell>

                      {/* Col 3: Order Status */}
                      <TableCell className="px-3 py-2.5 whitespace-normal">
                        <div className="flex flex-wrap items-center gap-1">
                          <StatusBadge
                            tone={orderTone.tone}
                            label={orderTone.shortLabel || orderTone.label}
                            dot={orderTone.dot}
                            pulse={orderTone.pulse}
                          />
                          {prio.tier === 3 && prio.isOverduePaid && (
                            <span className="rounded bg-amber-500/14 px-1.5 py-0.5 text-[10px] font-medium text-amber-800 dark:text-amber-300">
                              超时
                            </span>
                          )}
                          {o.nudge_sent_at && (
                            <span
                              title={`催收时间：${formatDateTime(o.nudge_sent_at)}`}
                              className="rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground"
                            >
                              已催收
                            </span>
                          )}
                          {o.rated_at && (
                            <span
                              title={`回评时间：${formatDateTime(o.rated_at)}`}
                              className="rounded bg-emerald-500/12 px-1.5 py-0.5 text-[10px] text-emerald-700 dark:text-emerald-300"
                            >
                              已回评
                            </span>
                          )}
                        </div>
                      </TableCell>

                      {/* Col 4: Fulfillment Status & Plain-Chinese Diagnosis (NO raw enum codes!) */}
                      <TableCell className="px-3 py-2.5 whitespace-normal">
                        <div className="space-y-0.5">
                          <div className="flex flex-wrap items-center gap-1">
                            <StatusBadge
                              tone={fulfillMeta.tone}
                              label={fulfillMeta.label}
                              dot={fulfillMeta.dot}
                              pulse={fulfillMeta.pulse}
                              title={fulfillMeta.stageSummary}
                            />
                            {canResend &&
                              (isRecoveryStage || conciseError) &&
                              conciseError && (
                                <span
                                  className={cn(
                                    'text-[11px] font-medium',
                                    fsLower === 'failed'
                                      ? 'text-rose-700 dark:text-rose-300'
                                      : 'text-amber-800 dark:text-amber-300'
                                  )}
                                >
                                  {conciseError}
                                </span>
                              )}
                          </div>
                          {canResend && fsLower === 'delivery_pending' && (
                            <div className="text-[11px] text-muted-foreground">
                              已锁货不重扣库存
                            </div>
                          )}
                        </div>
                      </TableCell>

                      {/* Col 5: Timestamp */}
                      <TableCell className="px-3 py-2.5 whitespace-nowrap">
                        <div
                          className="font-mono text-[11px] leading-tight text-muted-foreground tabular-nums"
                          title={formattedTime}
                        >
                          <div>{datePart}</div>
                          {timePart && <div>{timePart}</div>}
                        </div>
                      </TableCell>

                      {/* Col 6: Contextual Row Actions (Max 1 Focused Action + ···) */}
                      <TableCell
                        className="px-3.5 py-2.5 whitespace-nowrap"
                        onClick={(e) => e.stopPropagation()}
                      >
                        <div className="flex items-center justify-end gap-1">
                          {isPendingShip ? (
                            <Button
                              type="button"
                              size="sm"
                              variant={fsLower === 'failed' ? 'destructive' : 'default'}
                              className="h-7 px-2.5 text-xs font-medium"
                              disabled={isRowRecovering}
                              onClick={() => handleInstantOrConfirmedFulfill(o)}
                            >
                              {isRowRecovering && (
                                <Loader2 className="size-3 animate-spin" />
                              )}
                              {isRecoveryStage ? '补发' : '发货'}
                            </Button>
                          ) : isActiveRefund ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="destructive"
                              className="h-7 px-2.5 text-xs font-medium"
                              onClick={() => setEvidenceOrder(o)}
                            >
                              证据包
                            </Button>
                          ) : isShipped ? (
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              className="h-7 px-2.5 text-xs"
                              onClick={() => setNudgeOrder(o)}
                            >
                              催收
                            </Button>
                          ) : (
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                              onClick={() => setDrawerOrderSnapshot(o)}
                            >
                              详情
                            </Button>
                          )}

                          {renderOverflowMenu(o, canResend, isShipped)}
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>

          {/* Pagination */}
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground tabular-nums">
            <div>
              共 {filteredOrders.length} 笔订单 · 第 {safePageIndex + 1} / {totalPages} 页
            </div>
            <div className="flex items-center gap-1.5">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 text-xs"
                disabled={safePageIndex <= 0}
                onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
              >
                <ChevronLeft className="size-3.5" />
                上一页
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 text-xs"
                disabled={safePageIndex >= totalPages - 1}
                onClick={() => setPageIndex((p) => Math.min(totalPages - 1, p + 1))}
              >
                下一页
                <ChevronRight className="size-3.5" />
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Slide-over Order Drawer */}
      {drawerOrder && (
        <Suspense fallback={null}>
          <OrderDrawer
            order={drawerOrder}
            open={Boolean(drawerOrder)}
            onOpenChange={(open) => !open && setDrawerOrderSnapshot(null)}
            onOpenChat={handleOpenChat}
          />
        </Suspense>
      )}

      {/* Quick Evidence Pack Dialog */}
      <EvidencePackDialog
        orderId={evidenceOrder?.id ?? null}
        orderNo={evidenceOrder?.order_no}
        open={Boolean(evidenceOrder)}
        onOpenChange={(open) => !open && setEvidenceOrder(null)}
      />

      {/* Quick Gentle Nudge Dialog */}
      {nudgeOrder && (
        <Suspense fallback={null}>
          <OrderNudgeDialog
            order={nudgeOrder}
            open={Boolean(nudgeOrder)}
            onOpenChange={(open) => !open && setNudgeOrder(null)}
          />
        </Suspense>
      )}

      {/* Secondary Confirm Dialog when force-resending an ALREADY-delivered order */}
      <ForceFulfillConfirmDialog
        order={quickFulfillOrder}
        open={Boolean(quickFulfillOrder)}
        onOpenChange={(open) => !open && setQuickFulfillOrder(null)}
        loading={quickFulfillOrder ? isLocked(`fulfill:${quickFulfillOrder.id}`) : false}
        onConfirm={async (targetOrder) => {
          await executeOrderFulfill(targetOrder)
        }}
      />
    </div>
  )
}
