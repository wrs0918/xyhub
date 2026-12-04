import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from 'react-router-dom'
import {
  AlertCircle,
  Check,
  Download,
  Edit3,
  KeyRound,
  Loader2,
  Plus,
  QrCode,
  RefreshCw,
  ShieldCheck,
  ShoppingBag,
  Trash2,
  Wifi,
  WifiOff,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient, type ChatSyncState, type HistorySyncState } from '@/lib/api'
import { errorMessage, formatDateTime } from '@/lib/utils'
import type { Account, AccountPatchPayload } from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { EmptyState } from '@/components/common/EmptyState'
import { PageHeader } from '@/components/common/PageHeader'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardFooter, CardHeader } from '@/components/ui/card'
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
import { Progress } from '@/components/ui/progress'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { QrLoginDialog } from './QrLoginDialog'

const ACCOUNT_SWITCHES: Array<{
  key: keyof Pick<
    Account,
    'enabled' | 'auto_reply' | 'auto_delivery' | 'auto_polish' | 'auto_rate' | 'auto_relist'
  >
  label: string
  hint: string
}> = [
  { key: 'enabled', label: '启用账号', hint: '保持长连接接收消息与订单' },
  { key: 'auto_reply', label: '自动回复', hint: '命中规则自动回复买家' },
  { key: 'auto_delivery', label: '自动发货', hint: '付款后自动执行发货规则' },
  { key: 'auto_polish', label: '每日擦亮', hint: '按设定整点定时擦亮' },
  { key: 'auto_rate', label: '自动回评', hint: '确认收货后自动好评' },
  { key: 'auto_relist', label: '自动续售', hint: '售出后自动重新上架' },
]

function cookieStatusBadge(status: string) {
  if (!status || status === 'valid' || status === 'ok') {
    return {
      label: '凭证有效',
      className: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400',
      bad: false,
    }
  }
  if (status === 'expiring') {
    return {
      label: '即将过期',
      className: 'border-amber-500/40 bg-amber-500/12 text-amber-700 dark:text-amber-400',
      bad: false,
    }
  }
  return {
    label: status === 'expired' ? '登录已失效' : status,
    className: 'border-destructive/40 bg-destructive/10 text-destructive',
    bad: true,
  }
}

function sellerTypeLabel(t: string) {
  if (t === 'enterprise' || t === 'pro') return '闲鱼专业版'
  if (t === 'personal' || t === 'c2c') return '个人卖家'
  return t || '个人卖家'
}

export function AccountsPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: apiClient.listAccounts,
  })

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
  const [startingSyncId, setStartingSyncId] = React.useState<number | null>(null)

  const createMutation = useMutation({
    mutationFn: () => apiClient.createAccount(newNickname.trim(), newCookie.trim()),
    onSuccess: () => {
      toast.success('闲鱼账号已添加')
      setNewNickname('')
      setNewCookie('')
      setPasteOpen(false)
      void qc.invalidateQueries({ queryKey: ['accounts'] })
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
      toast.success('账号 Cookie 已更新并重新连接')
      setReplaceTarget(null)
      setReplaceCookie('')
      void qc.invalidateQueries({ queryKey: ['accounts'] })
    },
    onError: (err) => toast.error(errorMessage(err, '更新 Cookie 失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteAccount(id),
    onSuccess: () => {
      toast.success('闲鱼账号已删除')
      setDeleteTarget(null)
      void qc.invalidateQueries({ queryKey: ['accounts'] })
    },
    onError: (err) => toast.error(errorMessage(err, '删除账号失败')),
  })

  const handleVerify = async (acc: Account) => {
    setVerifyingId(acc.id)
    try {
      const res = await apiClient.verifyAccount(acc.id)
      void qc.invalidateQueries({ queryKey: ['accounts'] })
      if (res.ok) {
        toast.success(`${acc.nickname || acc.account_id}：${res.message || '登录状态正常'}`)
      } else {
        toast.error(`${acc.nickname || acc.account_id}：${res.message || '验证未通过'}`)
      }
    } catch (err) {
      toast.error(errorMessage(err, '在线验证失败'))
    } finally {
      setVerifyingId(null)
    }
  }

  const handleStartSync = async (acc: Account, mode: 'full' | 'incremental') => {
    setStartingSyncId(acc.id)
    try {
      await apiClient.startHistorySync(acc.id, { scope: 'all', mode })
      void apiClient
        .startChatSync(acc.id, mode === 'full' ? 'history' : 'incremental')
        .catch(() => null)
      toast.success(
        mode === 'full'
          ? '已启动全量历史同步（只记录商品/订单/聊天，不会触发自动发货）'
          : '已启动增量同步'
      )
      void qc.invalidateQueries({ queryKey: ['sync-status-all'] })
    } catch (err) {
      toast.error(errorMessage(err, '启动同步任务失败'))
    } finally {
      setStartingSyncId(null)
    }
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
    (a) => !a.enabled || !a.ws_connected || cookieStatusBadge(a.cookie_status).bad
  )

  return (
    <div className="space-y-6">
      <PageHeader
        title="闲鱼账号管理"
        description="扫码绑定多闲鱼账号、实时监控 WebSocket 在线状态与 Cookie 有效性，支持全量/增量历史数据同步。"
        actions={
          <>
            <Button type="button" size="sm" onClick={() => setQrOpen(true)}>
              <QrCode className="size-4" />
              扫码添加账号
            </Button>
            <Button type="button" variant="outline" size="sm" onClick={() => setPasteOpen(true)}>
              <Plus className="size-4" />
              粘贴 Cookie
            </Button>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              onClick={() => {
                void accountsQuery.refetch()
                void syncStatusQuery.refetch()
              }}
              title="刷新账号状态"
            >
              <RefreshCw className={`size-4 ${accountsQuery.isFetching ? 'animate-spin' : ''}`} />
            </Button>
          </>
        }
      />

      {accounts.length > 0 && needsAttention.length > 0 && (
        <Alert className="border-amber-500/40 bg-amber-500/10">
          <AlertCircle className="size-4 text-amber-600" />
          <AlertTitle className="text-amber-800 dark:text-amber-300">
            有 {needsAttention.length} 个账号未在线或凭证异常
          </AlertTitle>
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2 text-xs">
            <span>掉线或 Cookie 失效的账号将无法接收买家消息与自动发货，建议重新扫码续期。</span>
            <Button type="button" variant="outline" size="sm" onClick={() => setQrOpen(true)}>
              <QrCode className="size-3.5" />
              立即重新扫码
            </Button>
          </AlertDescription>
        </Alert>
      )}

      {accountsQuery.isLoading ? (
        <div className="grid gap-4 lg:grid-cols-2">
          <Skeleton className="h-72 rounded-xl" />
          <Skeleton className="h-72 rounded-xl" />
        </div>
      ) : accounts.length === 0 ? (
        <EmptyState
          icon={QrCode}
          title="尚未连接任何闲鱼账号"
          description="使用手机闲鱼 App 扫码即可安全登录并自动保持在线，无需抓包。"
          action={
            <>
              <Button type="button" onClick={() => setQrOpen(true)}>
                <QrCode className="size-4" />
                立即扫码连接
              </Button>
              <Button type="button" variant="outline" onClick={() => setPasteOpen(true)}>
                手动粘贴 Cookie
              </Button>
            </>
          }
        />
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          {accounts.map((acc) => {
            const cBadge = cookieStatusBadge(acc.cookie_status)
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

            return (
              <Card key={acc.id} className="flex flex-col justify-between">
                <CardHeader className="pb-3">
                  <div className="flex items-start gap-3">
                    <div className="flex size-10 shrink-0 items-center justify-center rounded-xl bg-primary/12 text-base font-bold text-primary">
                      {(acc.nickname || acc.account_id || '闲').slice(0, 1).toUpperCase()}
                    </div>
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-2">
                        {editingNickId === acc.id ? (
                          <div className="flex items-center gap-1">
                            <Input
                              value={editingNickVal}
                              onChange={(e) => setEditingNickVal(e.target.value)}
                              className="h-7 w-40 text-xs"
                              autoFocus
                              onKeyDown={(e) => {
                                if (e.key === 'Enter') {
                                  patchMutation.mutate({
                                    id: acc.id,
                                    patch: { nickname: editingNickVal.trim() },
                                  })
                                  setEditingNickId(null)
                                } else if (e.key === 'Escape') {
                                  setEditingNickId(null)
                                }
                              }}
                            />
                            <Button
                              type="button"
                              size="icon-sm"
                              onClick={() => {
                                patchMutation.mutate({
                                  id: acc.id,
                                  patch: { nickname: editingNickVal.trim() },
                                })
                                setEditingNickId(null)
                              }}
                            >
                              <Check className="size-3.5" />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              onClick={() => setEditingNickId(null)}
                            >
                              <X className="size-3.5" />
                            </Button>
                          </div>
                        ) : (
                          <>
                            <h3 className="truncate text-base font-semibold">
                              {acc.nickname || `闲鱼号 ${acc.account_id}`}
                            </h3>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              onClick={() => {
                                setEditingNickId(acc.id)
                                setEditingNickVal(acc.nickname || '')
                              }}
                              title="修改备注名"
                            >
                              <Edit3 className="size-3" />
                            </Button>
                          </>
                        )}
                        <Badge variant="secondary" className="text-[11px]">
                          {sellerTypeLabel(acc.seller_type)}
                        </Badge>
                      </div>
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                        <span>
                          ID: <code className="text-foreground">{acc.account_id}</code>
                        </span>
                        <span>活跃：{formatDateTime(acc.last_seen_at)}</span>
                      </div>
                    </div>
                  </div>
                </CardHeader>

                <CardContent className="space-y-4 pb-3">
                  {/* Status badges */}
                  <div className="flex flex-wrap items-center gap-2">
                    {!acc.enabled ? (
                      <Badge variant="secondary" className="gap-1">
                        <WifiOff className="size-3" /> 已停用
                      </Badge>
                    ) : acc.ws_connected ? (
                      <Badge
                        variant="outline"
                        className="gap-1 border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400"
                      >
                        <Wifi className="size-3" /> WS 在线
                      </Badge>
                    ) : (
                      <Badge
                        variant="outline"
                        className="gap-1 border-amber-500/40 bg-amber-500/12 text-amber-700 dark:text-amber-400"
                      >
                        <WifiOff className="size-3" /> 等待连接
                      </Badge>
                    )}

                    <Badge variant="outline" className={cBadge.className}>
                      {cBadge.label}
                    </Badge>
                  </div>

                  {acc.last_error && (
                    <Alert variant="destructive" className="py-2">
                      <AlertCircle className="size-4" />
                      <AlertDescription className="text-xs break-all">
                        {acc.last_error}
                      </AlertDescription>
                    </Alert>
                  )}

                  {/* History & Incremental Sync Panel */}
                  <div className="space-y-2.5 rounded-lg border bg-muted/30 p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <div className="text-xs font-semibold">商品 / 订单 / 聊天同步</div>
                        <div className="text-[11px] text-muted-foreground">
                          {hSync?.last_sync_at || hSync?.last_full_sync_at
                            ? `上次同步：${formatDateTime(hSync.last_sync_at || hSync.last_full_sync_at)}`
                            : '历史数据只导入记录，不会触发自动发货'}
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5">
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={
                            syncRunning || startingSyncId === acc.id || !acc.enabled || cBadge.bad
                          }
                          onClick={() => void handleStartSync(acc, 'incremental')}
                        >
                          <RefreshCw className="size-3" />
                          增量同步
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          disabled={
                            syncRunning || startingSyncId === acc.id || !acc.enabled || cBadge.bad
                          }
                          onClick={() => void handleStartSync(acc, 'full')}
                        >
                          {syncRunning || startingSyncId === acc.id ? (
                            <Loader2 className="size-3 animate-spin" />
                          ) : (
                            <Download className="size-3" />
                          )}
                          全量导入
                        </Button>
                      </div>
                    </div>

                    {(syncRunning || hSync?.error || hSync?.status === 'success') && (
                      <div className="space-y-1.5 pt-1">
                        {syncRunning && (
                          <>
                            <div className="flex items-center justify-between text-[11px]">
                              <span className="text-muted-foreground">
                                {hSync?.message || '正在同步历史商品、订单与会话…'}
                              </span>
                              <span className="font-medium tabular-nums">{syncPercent}%</span>
                            </div>
                            <Progress value={syncPercent} className="h-1.5" />
                          </>
                        )}
                        {hSync?.error && (
                          <p className="text-[11px] text-destructive">{hSync.error}</p>
                        )}
                        {!syncRunning && hSync?.status === 'success' && (
                          <div className="flex items-center justify-between text-[11px] text-emerald-700 dark:text-emerald-400">
                            <span>
                              同步完成
                              {hSync.counts?.items_synced !== undefined
                                ? ` · 商品 ${hSync.counts.items_synced}`
                                : ''}
                              {hSync.counts?.fetched !== undefined
                                ? ` · 订单 ${hSync.counts.fetched}`
                                : ''}
                            </span>
                            <button
                              type="button"
                              onClick={() => navigate(`/items?account_id=${acc.id}`)}
                              className="inline-flex items-center gap-1 text-primary hover:underline cursor-pointer"
                            >
                              <ShoppingBag className="size-3" />
                              去绑定商品
                            </button>
                          </div>
                        )}
                      </div>
                    )}
                  </div>

                  <Separator />

                  {/* Per-account automation switches */}
                  <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3">
                    {ACCOUNT_SWITCHES.map((sw) => (
                      <div
                        key={sw.key}
                        className="flex items-center justify-between gap-2 rounded-lg border px-2.5 py-2"
                        title={sw.hint}
                      >
                        <span className="text-xs font-medium truncate">{sw.label}</span>
                        <Switch
                          checked={Boolean(acc[sw.key])}
                          disabled={patchMutation.isPending}
                          onCheckedChange={(checked) =>
                            patchMutation.mutate({ id: acc.id, patch: { [sw.key]: checked } })
                          }
                          aria-label={`${acc.nickname || acc.account_id} ${sw.label}`}
                        />
                      </div>
                    ))}
                  </div>
                </CardContent>

                <CardFooter className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      disabled={verifyingId === acc.id}
                      onClick={() => void handleVerify(acc)}
                    >
                      {verifyingId === acc.id ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : (
                        <ShieldCheck className="size-3.5" />
                      )}
                      校验状态
                    </Button>
                    <Button
                      type="button"
                      variant={cBadge.bad ? 'default' : 'outline'}
                      size="sm"
                      onClick={() => setQrOpen(true)}
                    >
                      <QrCode className="size-3.5" />
                      重新扫码
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      onClick={() => {
                        setReplaceTarget(acc)
                        setReplaceNickname(acc.nickname || '')
                        setReplaceCookie('')
                      }}
                    >
                      <KeyRound className="size-3.5" />
                      换 Cookie
                    </Button>
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    className="text-destructive hover:text-destructive"
                    onClick={() => setDeleteTarget(acc)}
                    title="删除账号"
                  >
                    <Trash2 className="size-4" />
                  </Button>
                </CardFooter>
              </Card>
            )
          })}
        </div>
      )}

      {/* QR Login Dialog */}
      <QrLoginDialog
        open={qrOpen}
        onOpenChange={setQrOpen}
        onSuccess={(msg) => {
          toast.success(msg)
          void qc.invalidateQueries({ queryKey: ['accounts'] })
        }}
      />

      {/* Paste New Account Dialog */}
      <Dialog open={pasteOpen} onOpenChange={setPasteOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>粘贴 Cookie 添加闲鱼账号</DialogTitle>
            <DialogDescription>
              从浏览器开发者工具复制 goofish.com 请求头里的完整 Cookie 字符串。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="new-acc-nick">账号备注名（选填）</Label>
              <Input
                id="new-acc-nick"
                placeholder="例如：主号-数码虚拟店"
                value={newNickname}
                onChange={(e) => setNewNickname(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="new-acc-cookie">完整 Cookie *</Label>
              <Textarea
                id="new-acc-cookie"
                rows={5}
                className="font-mono text-xs"
                placeholder="unb=221...; cookie2=...; _m_h5_tk=...; _tb_token_=..."
                value={newCookie}
                onChange={(e) => setNewCookie(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setPasteOpen(false)}>
              取消
            </Button>
            <Button
              type="button"
              disabled={!newCookie.trim() || createMutation.isPending}
              onClick={() => createMutation.mutate()}
            >
              {createMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              保存账号
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Replace Cookie Dialog */}
      <Dialog open={Boolean(replaceTarget)} onOpenChange={(o) => !o && setReplaceTarget(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>
              更新 Cookie：{replaceTarget?.nickname || replaceTarget?.account_id}
            </DialogTitle>
            <DialogDescription>
              Cookie 过期或风控恢复后，粘贴最新 Cookie 覆盖并自动重连。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="rep-nick">备注昵称</Label>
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
                className="font-mono text-xs"
                placeholder="unb=...; cookie2=...; _m_h5_tk=..."
                value={replaceCookie}
                onChange={(e) => setReplaceCookie(e.target.value)}
              />
            </div>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => setReplaceTarget(null)}>
              取消
            </Button>
            <Button
              type="button"
              disabled={!replaceCookie.trim() || replaceCookieMutation.isPending}
              onClick={() => replaceCookieMutation.mutate()}
            >
              {replaceCookieMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              确认替换
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={Boolean(deleteTarget)}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
        title={`删除闲鱼账号「${deleteTarget?.nickname || deleteTarget?.account_id || ''}」？`}
        description="将停止该账号的后台连接与自动任务，不会删除闲鱼平台上的真实宝贝。"
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deleteTarget) deleteMutation.mutate(deleteTarget.id)
        }}
      />
    </div>
  )
}
