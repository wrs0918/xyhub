import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ChevronLeft,
  ChevronRight,
  ClipboardList,
  DollarSign,
  Eye,
  History,
  RefreshCw,
  Scale,
  Search,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatDateTime,
  formatPrice,
  getChannelMeta,
} from '@/lib/utils'
import type { OrderRecord } from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { EmptyState } from '@/components/common/EmptyState'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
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
  formatOrderStatusLabel,
  getFulfillmentStatusMeta,
  getOrderStatusBadgeVariant,
  OrderDrawer,
  type OpenChatTarget,
  type OrderTab,
} from './OrderDrawer'
import { EvidencePackDialog } from './EvidencePackDialog'

const PAGE_SIZE = 20

export interface OrdersPageProps {
  initialStatus?: string
  initialKeyword?: string
  onOpenChat?: (target: OpenChatTarget) => void
}

export function OrdersPage(props: OrdersPageProps = {}) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()

  const initialTab = (searchParams.get('status') ||
    props.initialStatus ||
    'all') as OrderTab
  const [statusTab, setStatusTab] = useState<OrderTab>(
    [
      'all',
      'pending_pay',
      'pending_ship',
      'shipped',
      'pending_rate',
      'refund',
      'completed',
      'closed',
    ].includes(initialTab)
      ? initialTab
      : 'all'
  )
  const [channelFilter, setChannelFilter] = useState<string>('all')
  const [accountFilter, setAccountFilter] = useState<string>('all')
  const [searchText, setSearchText] = useState<string>(
    searchParams.get('q') || props.initialKeyword || ''
  )
  const [syncing, setSyncing] = useState(false)
  const [historySyncing, setHistorySyncing] = useState(false)
  const [costSyncing, setCostSyncing] = useState(false)
  const [pageIndex, setPageIndex] = useState(0)

  // Selected order for slide-over drawer
  const [drawerOrder, setDrawerOrder] = useState<OrderRecord | null>(null)
  // Quick evidence pack dialog
  const [evidenceOrder, setEvidenceOrder] = useState<OrderRecord | null>(null)

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const ordersQuery = useQuery({
    queryKey: ['orders', accountFilter, channelFilter],
    queryFn: () =>
      apiClient.listOrders({
        account_id: accountFilter !== 'all' ? Number(accountFilter) : undefined,
        channel: channelFilter !== 'all' ? channelFilter : undefined,
        limit: 500,
      }),
  })

  const accounts = accountsQuery.data ?? []
  const allOrders = ordersQuery.data ?? []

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
      shipped: 0,
      pending_rate: 0,
      refund: 0,
      completed: 0,
      closed: 0,
    }
    for (const o of allOrders) {
      const tab = classifyOrderForTab(o)
      if (tab !== 'other' && tab in c) {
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
    return allOrders.filter((o) => {
      if (statusTab !== 'all') {
        if (statusTab === 'pending_rate') {
          if (!isPendingRateOrder(o)) return false
        } else if (classifyOrderForTab(o) !== statusTab) {
          return false
        }
      }
      if (kw) {
        const hay = `${o.order_no} ${o.item_title} ${o.sku_spec ?? ''} ${o.buyer_id} ${o.buyer_nick ?? ''}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [allOrders, statusTab, searchText])

  const handleSyncOrders = async () => {
    setSyncing(true)
    try {
      const res = await apiClient.syncOrders(
        accountFilter !== 'all' ? Number(accountFilter) : undefined
      )
      void queryClient.invalidateQueries({ queryKey: ['orders'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success(
        res.message || `已同步 ${res.synced} 笔订单，自动履约 ${res.auto_fulfilled} 笔`
      )
    } catch (err) {
      toast.error(errorMessage(err, '同步最新订单失败'))
    } finally {
      setSyncing(false)
    }
  }

  const handleSyncCost = async () => {
    setCostSyncing(true)
    try {
      const res = await apiClient.syncOrdersCost()
      void queryClient.invalidateQueries({ queryKey: ['orders'] })
      void queryClient.invalidateQueries({ queryKey: ['analytics-profit'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success(
        res.message ||
          `已对账 ${res.orders_reconciled} 笔订单成本，更新 ${res.products_updated} 个商品上游价`
      )
    } catch (err) {
      toast.error(errorMessage(err, '同步上游成本失败'))
    } finally {
      setCostSyncing(false)
    }
  }

  const handleHistorySync = async () => {
    const targetId =
      accountFilter !== 'all'
        ? Number(accountFilter)
        : accounts.find((a) => a.enabled)?.id
    if (!targetId) {
      toast.info('请先连接可用的闲鱼账号')
      return
    }
    setHistorySyncing(true)
    try {
      const res = await apiClient.startHistorySync(targetId, {
        scope: 'orders',
        mode: 'full',
      })
      toast.success(res.message || '已启动历史订单后台补单任务')
      void queryClient.invalidateQueries({ queryKey: ['orders'] })
    } catch (err) {
      toast.error(errorMessage(err, '启动历史补单失败'))
    } finally {
      setHistorySyncing(false)
    }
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
  }, [statusTab, channelFilter, accountFilter, searchText])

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

  return (
    <div className="space-y-5">
      <PageHeader
        title="全渠道订单管理"
        description="统一管理闲鱼、GGSel、SellAuth、提卡页与 Webhook 订单，支持履约发货与小法庭证据包导出"
        badge={
          counts.refund > 0 ? (
            <Badge variant="destructive">退款中 {counts.refund}</Badge>
          ) : (
            <Badge variant="secondary">共 {counts.all} 单</Badge>
          )
        }
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={costSyncing}
              onClick={() => void handleSyncCost()}
            >
              <DollarSign className={cn('size-4', costSyncing && 'animate-pulse')} />
              {costSyncing ? '对账中…' : '同步上游成本'}
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={historySyncing}
              onClick={() => void handleHistorySync()}
            >
              <History className={cn('size-4', historySyncing && 'animate-spin')} />
              {historySyncing ? '补单中…' : '历史订单同步'}
            </Button>
            <Button
              size="sm"
              disabled={syncing}
              onClick={() => void handleSyncOrders()}
            >
              <RefreshCw className={cn('size-4', syncing && 'animate-spin')} />
              {syncing ? '同步中…' : '同步最新订单'}
            </Button>
          </>
        }
      />

      {/* Tabs & Filters */}
      <div className="flex flex-col gap-3 rounded-xl border bg-card p-3.5 lg:flex-row lg:items-center lg:justify-between">
        <Tabs
          value={statusTab}
          onValueChange={(v) => setStatusTab(v as OrderTab)}
        >
          <TabsList className="flex-wrap h-auto">
            <TabsTrigger value="all">全部 ({counts.all})</TabsTrigger>
            <TabsTrigger value="pending_pay">待付款 ({counts.pending_pay})</TabsTrigger>
            <TabsTrigger value="pending_ship">待发货 ({counts.pending_ship})</TabsTrigger>
            <TabsTrigger value="shipped">待收货 ({counts.shipped})</TabsTrigger>
            <TabsTrigger value="pending_rate">待评价 ({counts.pending_rate})</TabsTrigger>
            <TabsTrigger value="refund" className="gap-1.5">
              退款中
              {counts.refund > 0 ? (
                <Badge variant="destructive" className="h-4 px-1.5 text-[10px]">
                  {counts.refund}
                </Badge>
              ) : (
                <span>(0)</span>
              )}
            </TabsTrigger>
            <TabsTrigger value="completed">已完成 ({counts.completed})</TabsTrigger>
            <TabsTrigger value="closed">已关闭 ({counts.closed})</TabsTrigger>
          </TabsList>
        </Tabs>

        <div className="flex flex-wrap items-center gap-2">
          <Select value={channelFilter} onValueChange={setChannelFilter}>
            <SelectTrigger className="w-[130px] h-9">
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

          <Select value={accountFilter} onValueChange={setAccountFilter}>
            <SelectTrigger className="w-[150px] h-9">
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

          <div className="relative w-full sm:w-[210px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder="搜索订单号 / 买家 / 商品…"
              className="pl-8 h-9"
            />
          </div>
        </div>
      </div>

      {/* Orders Table */}
      {ordersQuery.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 6 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full rounded-lg" />
          ))}
        </div>
      ) : filteredOrders.length === 0 ? (
        <EmptyState
          icon={ClipboardList}
          title="暂无匹配的订单"
          description="尝试切换状态标签或点击「同步最新订单」拉取最新交易记录。"
          action={
            <Button variant="outline" size="sm" onClick={() => void handleSyncOrders()}>
              <RefreshCw className="size-4" />
              同步订单
            </Button>
          }
        />
      ) : (
        <div className="space-y-3">
          <div className="rounded-xl border bg-card">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>渠道</TableHead>
                  <TableHead>订单 / 商品</TableHead>
                  <TableHead>金额</TableHead>
                  <TableHead>订单状态</TableHead>
                  <TableHead>履约状态</TableHead>
                  <TableHead>下单 / 付款时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {pagedOrders.map((o) => {
                  const meta = getChannelMeta(o.channel)
                  const fulfillMeta = getFulfillmentStatusMeta(o)
                  const isRefund = classifyOrderTab(o.status) === 'refund'
                  return (
                    <TableRow
                      key={o.id}
                      className="cursor-pointer"
                      onClick={() => setDrawerOrder(o)}
                    >
                      <TableCell>
                        <Badge variant={meta.variant}>{meta.label}</Badge>
                      </TableCell>
                      <TableCell>
                        <div className="min-w-[220px] max-w-[360px] space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="line-clamp-1 text-sm font-medium">
                              {o.item_title}
                            </span>
                          </div>
                          {(o.sku_spec || o.quantity > 1) && (
                            <div className="flex flex-wrap items-center gap-1.5">
                              {o.sku_spec && (
                                <Badge
                                  variant="info"
                                  className="h-5 px-1.5 text-[10px] font-normal"
                                >
                                  规格：{o.sku_spec}
                                </Badge>
                              )}
                              {o.quantity > 1 && (
                                <Badge
                                  variant="warning"
                                  className="h-5 px-1.5 font-mono text-[10px] font-semibold"
                                >
                                  × {o.quantity}
                                </Badge>
                              )}
                            </div>
                          )}
                          <div className="flex items-center gap-2 text-xs text-muted-foreground">
                            <span className="font-mono">{o.order_no}</span>
                            <span>·</span>
                            <span>买家 {o.buyer_nick || o.buyer_id}</span>
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="tabular-nums">
                          <div className="font-semibold">
                            {formatPrice(o.amount_cny ?? o.amount)}
                          </div>
                          <div className="text-xs text-muted-foreground">
                            <span
                              className={cn(
                                o.quantity > 1 &&
                                  'font-mono font-semibold text-amber-600 dark:text-amber-400'
                              )}
                            >
                              × {o.quantity}
                            </span>
                            {o.cost_cny != null && o.cost_cny > 0 && (
                              <span className="ml-1.5 text-emerald-600 dark:text-emerald-400">
                                · 成本 {formatPrice(o.cost_cny)}
                              </span>
                            )}
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <Badge variant={getOrderStatusBadgeVariant(o.status)}>
                          {formatOrderStatusLabel(o.status)}
                        </Badge>
                      </TableCell>
                      <TableCell>
                        <Badge variant={fulfillMeta.variant}>{fulfillMeta.label}</Badge>
                      </TableCell>
                      <TableCell>
                        <span className="text-xs text-muted-foreground font-mono">
                          {formatDateTime(o.paid_at || o.order_created_at)}
                        </span>
                      </TableCell>
                      <TableCell onClick={(e) => e.stopPropagation()}>
                        <div className="flex items-center justify-end gap-1.5">
                          <Button
                            variant={isRefund ? 'destructive' : 'ghost'}
                            size="sm"
                            className="h-7 px-2 text-xs"
                            title="生成闲鱼小法庭维权证据包"
                            onClick={() => setEvidenceOrder(o)}
                          >
                            <Scale className="size-3.5" />
                            证据包
                          </Button>
                          <Button
                            variant="outline"
                            size="sm"
                            className="h-7 px-2.5 text-xs"
                            onClick={() => setDrawerOrder(o)}
                          >
                            <Eye className="size-3.5" />
                            详情
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>

          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <div>
              共 {filteredOrders.length} 笔订单 · 第 {safePageIndex + 1} / {totalPages} 页
            </div>
            <div className="flex items-center gap-1.5">
              <Button
                variant="outline"
                size="sm"
                disabled={safePageIndex <= 0}
                onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
              >
                <ChevronLeft className="size-4" />
                上一页
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={safePageIndex >= totalPages - 1}
                onClick={() => setPageIndex((p) => Math.min(totalPages - 1, p + 1))}
              >
                下一页
                <ChevronRight className="size-4" />
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Slide-over Order Drawer */}
      <OrderDrawer
        order={drawerOrder}
        open={Boolean(drawerOrder)}
        onOpenChange={(open) => !open && setDrawerOrder(null)}
        onOpenChat={handleOpenChat}
      />

      {/* Quick Evidence Pack Dialog */}
      <EvidencePackDialog
        orderId={evidenceOrder?.id ?? null}
        orderNo={evidenceOrder?.order_no}
        open={Boolean(evidenceOrder)}
        onOpenChange={(open) => !open && setEvidenceOrder(null)}
      />
    </div>
  )
}
