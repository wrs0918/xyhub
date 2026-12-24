import { lazy, Suspense, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  Bot,
  CheckCheck,
  FileText,
  History,
  Loader2,
  MessageCircle,
  MoreHorizontal,
  Package,
  Pause,
  Play,
  RefreshCw,
  RotateCcw,
  Send,
  Square,
  User,
} from 'lucide-react'
import { toast } from 'sonner'
import { api, apiClient, buildChatMediaUrl } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatDateTime,
  parseApiDate,
} from '@/lib/utils'
import type { OrderRecord } from '@/types/index'
import { useActionLock } from '@/hooks/useActionLock'
import { useRealtimeConnected } from '@/hooks/useRealtimeEvents'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { EmptyState } from '@/components/common/EmptyState'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Skeleton } from '@/components/ui/skeleton'
import { AutoReplyPage } from './AutoReplyPage'
import type { OpenChatTarget } from '../orders/orderHelpers'
import {
  dedupMessages,
  fetchConversationMessages,
  fetchConversations,
  isLikelyAudioUrl,
  parseTimestampMs,
  QUICK_REPLIES,
  type NormalizedConversation,
  type NormalizedMessage,
} from './chatHelpers'
import { ChatConversationList } from './ChatConversationList'
import { ChatSidePanel } from './ChatSidePanel'

const OrderDrawer = lazy(() =>
  import('../orders/OrderDrawer').then((m) => ({ default: m.OrderDrawer }))
)

export interface ChatPageProps {
  accounts?: unknown[]
  notify?: (type: 'success' | 'error' | 'info', text: string) => void
  view?: 'chat' | 'rules'
  initialConversation?: { accountId: number; conversationId: string }
  onOpenOrder?: (orderNo: string) => void
}

export function ChatPage(props: ChatPageProps = {}) {
  if (props.view === 'rules') {
    return <AutoReplyPage />
  }

  return <ChatWorkspace {...props} />
}

function ChatWorkspace(props: ChatPageProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()

  const [mobileShowThread, setMobileShowThread] = useState<boolean>(() =>
    Boolean(
      searchParams.get('conversationId') ||
        searchParams.get('buyerId') ||
        searchParams.get('orderNo') ||
        props.initialConversation
    )
  )

  const [accountFilter, setAccountFilter] = useState<string>(
    searchParams.get('accountId') || 'all'
  )
  const [roleFilter, setRoleFilter] = useState<'all' | 'seller' | 'buyer'>('all')
  const [searchText, setSearchText] = useState('')
  const [unreadOnly, setUnreadOnly] = useState(false)
  const [brokenAvatars, setBrokenAvatars] = useState<Record<string, boolean>>({})
  const [lightbox, setLightbox] = useState<{
    images: string[]
    index: number
    title?: string
  } | null>(null)
  const { isLocked, runLocked } = useActionLock()
  const sendingLockRef = useRef<Set<string>>(new Set())
  const composerRef = useRef<HTMLTextAreaElement | null>(null)
  const [drawerOrderSnapshot, setDrawerOrderSnapshot] = useState<OrderRecord | null>(null)
  const [transcripts, setTranscripts] = useState<Record<number, string>>({})
  const [selectedKey, setSelectedKey] = useState<string>(() => {
    const acc = searchParams.get('accountId') || props.initialConversation?.accountId
    const cid =
      searchParams.get('conversationId') || props.initialConversation?.conversationId
    return acc && cid ? `${acc}:${cid}` : ''
  })
  const [resolvingTarget, setResolvingTarget] = useState(false)
  const resetTargetRef = useRef<string>('')
  const appliedTargetRef = useRef<string>('')
  const attemptedOpenRef = useRef<string>('')

  const targetAccountId = searchParams.get('accountId') || ''
  const targetConversationId = searchParams.get('conversationId') || ''
  const targetBuyerId = searchParams.get('buyerId') || ''
  const targetOrderNo = searchParams.get('orderNo') || ''
  const targetItemId = searchParams.get('itemId') || ''
  const hasTargetParam = Boolean(
    targetConversationId || targetBuyerId || targetOrderNo
  )
  const targetSignature = hasTargetParam
    ? `${targetAccountId}|${targetConversationId}|${targetBuyerId}|${targetOrderNo}|${targetItemId}`
    : ''

  const [convLimit, setConvLimit] = useState(200)
  const syncedConvAtRef = useRef<Record<string, number>>({})
  const pendingSyncConvRef = useRef<Record<string, boolean>>({})
  const prevActiveKeyRef = useRef<string>('')
  const [olderMessagesByConv, setOlderMessagesByConv] = useState<
    Record<string, NormalizedMessage[]>
  >({})
  const [olderHasMoreByConv, setOlderHasMoreByConv] = useState<
    Record<string, boolean>
  >({})
  const [olderNextBeforeByConv, setOlderNextBeforeByConv] = useState<
    Record<string, number | null>
  >({})

  const sseConnected = useRealtimeConnected()
  const [draftText, setDraftText] = useState('')
  const [dryRun, setDryRun] = useState(false)
  const [aiPauseOverrides, setAiPauseOverrides] = useState<
    Record<string, string | null>
  >({})
  const threadEndRef = useRef<HTMLDivElement | null>(null)

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })

  const aiCsConfigQuery = useQuery({
    queryKey: ['ai-cs-config'],
    queryFn: () => apiClient.getAiCsConfig(),
  })

  const syncStatusQuery = useQuery({
    queryKey: ['chat-sync-status', accountFilter],
    queryFn: () =>
      apiClient.chatSyncStatus(
        accountFilter !== 'all' ? Number(accountFilter) : undefined
      ),
    refetchInterval: (query) => {
      const running = query.state.data?.items?.some((s) => s.status === 'running')
      if (running) return 3_000
      return sseConnected ? 120_000 : 15_000
    },
  })

  const conversationsQuery = useQuery({
    queryKey: ['chat-conversations', accountFilter, convLimit],
    queryFn: () =>
      fetchConversations(
        accountFilter !== 'all' ? Number(accountFilter) : undefined,
        convLimit
      ),
    placeholderData: (prev) => prev,
    refetchInterval: sseConnected ? 120_000 : 10_000,
  })

  const ordersQuery = useQuery({
    queryKey: ['orders-for-chat', accountFilter],
    queryFn: () =>
      apiClient.listOrders({
        account_id: accountFilter !== 'all' ? Number(accountFilter) : undefined,
        limit: 100,
      }),
  })

  const accounts = accountsQuery.data ?? []
  const aiCsConfig = aiCsConfigQuery.data
  const accountById = useMemo(() => {
    const map = new Map<number, (typeof accounts)[number]>()
    for (const acc of accounts) {
      map.set(acc.id, acc)
    }
    return map
  }, [accounts])
  const conversations = conversationsQuery.data?.items ?? []
  const conversationsTotal =
    conversationsQuery.data?.total ?? conversations.length
  const allOrders = ordersQuery.data ?? []
  const syncItems = syncStatusQuery.data?.items ?? []
  const activeSync = syncItems.find((s) => s.status === 'running')
  const riskPausedSync = syncItems.find((s) => s.status === 'paused_risk')

  const filteredConversations = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    return conversations.filter((c) => {
      if (roleFilter === 'seller' && c.role === 'buyer') return false
      if (roleFilter === 'buyer' && c.role !== 'buyer') return false
      if (unreadOnly && c.unreadCount <= 0) return false
      if (kw) {
        const hay = `${c.buyerNick} ${c.buyerId} ${c.itemTitle} ${c.lastMessage} ${c.orderNo}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })
  }, [conversations, roleFilter, searchText, unreadOnly])

  useEffect(() => {
    if (!hasTargetParam) return
    setMobileShowThread(true)
    if (resetTargetRef.current !== targetSignature) {
      resetTargetRef.current = targetSignature
      setRoleFilter('all')
      setUnreadOnly(false)
      setSearchText('')
      if (
        targetAccountId &&
        accountFilter !== 'all' &&
        accountFilter !== targetAccountId
      ) {
        setAccountFilter(targetAccountId)
      }
    }
    if (appliedTargetRef.current === targetSignature) return

    const accNum = targetAccountId ? Number(targetAccountId) : null
    const matchAccount = (c: NormalizedConversation) =>
      accNum === null || Number.isNaN(accNum) ? true : c.accountId === accNum

    const match =
      (targetConversationId
        ? conversations.find(
            (c) => matchAccount(c) && c.conversationId === targetConversationId
          )
        : undefined) ??
      (targetOrderNo
        ? conversations.find((c) => matchAccount(c) && c.orderNo === targetOrderNo)
        : undefined) ??
      (targetBuyerId
        ? conversations.find((c) => matchAccount(c) && c.buyerId === targetBuyerId)
        : undefined)

    if (match) {
      appliedTargetRef.current = targetSignature
      setSelectedKey(match.key)
      return
    }

    if (!conversationsQuery.isFetched) return
    if (attemptedOpenRef.current === targetSignature) return
    if (accNum === null || Number.isNaN(accNum) || accNum <= 0) {
      appliedTargetRef.current = targetSignature
      return
    }

    attemptedOpenRef.current = targetSignature
    setResolvingTarget(true)
    void apiClient
      .openConversation({
        account_id: accNum,
        conversation_id: targetConversationId || undefined,
        buyer_id: targetBuyerId || undefined,
        order_no: targetOrderNo || undefined,
        item_id: targetItemId || undefined,
      })
      .then((res) => {
        appliedTargetRef.current = targetSignature
        if (res?.conversation_id) {
          setSelectedKey(`${res.account_id}:${res.conversation_id}`)
        }
        void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
        void queryClient.invalidateQueries({ queryKey: ['chat-messages'] })
      })
      .catch((err) => {
        appliedTargetRef.current = targetSignature
        toast.error(errorMessage(err, '打开买家会话失败'))
      })
      .finally(() => {
        setResolvingTarget(false)
      })
  }, [
    hasTargetParam,
    targetSignature,
    targetAccountId,
    targetConversationId,
    targetBuyerId,
    targetOrderNo,
    targetItemId,
    accountFilter,
    conversations,
    conversationsQuery.isFetched,
    queryClient,
  ])

  const isResolvingUrlTarget =
    hasTargetParam &&
    (resolvingTarget ||
      appliedTargetRef.current !== targetSignature ||
      (Boolean(selectedKey) &&
        !conversations.some((c) => c.key === selectedKey) &&
        conversationsQuery.isFetching))

  const activeConv = useMemo(() => {
    const exact = conversations.find((c) => c.key === selectedKey)
    if (exact) return exact
    if (isResolvingUrlTarget) return null
    return filteredConversations[0] ?? null
  }, [conversations, filteredConversations, selectedKey, isResolvingUrlTarget])

  const messagesQuery = useQuery({
    queryKey: ['chat-messages', activeConv?.key],
    queryFn: () => {
      const conv = activeConv!
      const now = Date.now()
      const switchedConv = prevActiveKeyRef.current !== conv.key
      if (switchedConv) {
        prevActiveKeyRef.current = conv.key
      }
      const lastSynced = syncedConvAtRef.current[conv.key] ?? 0
      const shouldSync =
        Boolean(pendingSyncConvRef.current[conv.key]) ||
        (switchedConv && now - lastSynced >= 25_000)
      if (shouldSync) {
        delete pendingSyncConvRef.current[conv.key]
        syncedConvAtRef.current[conv.key] = now
      }
      return fetchConversationMessages(conv, { sync: shouldSync, limit: 100 })
    },
    enabled: Boolean(activeConv),
    refetchInterval: sseConnected ? 120_000 : 8_000,
  })

  const activeConvKey = activeConv?.key ?? ''
  const latestMessages = messagesQuery.data?.items ?? []
  const olderMessages = activeConvKey
    ? (olderMessagesByConv[activeConvKey] ?? [])
    : []
  const hasLoadedOlder = activeConvKey
    ? Object.prototype.hasOwnProperty.call(olderHasMoreByConv, activeConvKey)
    : false
  const hasMore = hasLoadedOlder
    ? Boolean(olderHasMoreByConv[activeConvKey])
    : Boolean(messagesQuery.data?.hasMore)
  const nextBefore = hasLoadedOlder
    ? (olderNextBeforeByConv[activeConvKey] ?? null)
    : (messagesQuery.data?.nextBefore ?? null)

  const messages = useMemo(
    () => dedupMessages([...olderMessages, ...latestMessages]),
    [olderMessages, latestMessages]
  )

  const lastLatestMessageKey =
    latestMessages.length > 0
      ? latestMessages[latestMessages.length - 1]?.key
      : ''

  useEffect(() => {
    threadEndRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [activeConv?.key, lastLatestMessageKey])

  const manualSyncing = activeConvKey ? isLocked(`chat:refresh:${activeConvKey}`) : false
  const loadingOlder = activeConvKey ? isLocked(`chat:older:${activeConvKey}`) : false
  const sending = activeConvKey ? isLocked(`chat:send:${activeConvKey}`) : false
  const togglingAiPause = activeConvKey ? isLocked(`chat:ai-pause:${activeConvKey}`) : false

  const handleRefreshThread = async () => {
    if (!activeConv) return
    const conv = activeConv
    await runLocked(`chat:refresh:${conv.key}`, async () => {
      pendingSyncConvRef.current[conv.key] = true
      await messagesQuery.refetch()
      void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
    })
  }

  const handleLoadOlderMessages = async () => {
    if (
      !activeConv ||
      activeConv.localId === null ||
      nextBefore === null
    ) {
      return
    }
    const conv = activeConv
    const cursor = nextBefore
    await runLocked(`chat:older:${conv.key}`, async () => {
      try {
        const page = await fetchConversationMessages(conv, {
          before: cursor,
          limit: 100,
        })
        setOlderMessagesByConv((prev) => ({
          ...prev,
          [conv.key]: [...page.items, ...(prev[conv.key] ?? [])],
        }))
        setOlderHasMoreByConv((prev) => ({
          ...prev,
          [conv.key]: page.hasMore,
        }))
        setOlderNextBeforeByConv((prev) => ({
          ...prev,
          [conv.key]: page.nextBefore,
        }))
      } catch (err) {
        toast.error(errorMessage(err, '加载历史消息失败'))
      }
    })
  }

  const relatedOrders = useMemo<OrderRecord[]>(() => {
    if (!activeConv) return []
    return allOrders.filter(
      (o) =>
        (activeConv.conversationId && o.conversation_id === activeConv.conversationId) ||
        (activeConv.buyerId && o.buyer_id === activeConv.buyerId) ||
        (activeConv.orderNo && o.order_no === activeConv.orderNo)
    )
  }, [activeConv, allOrders])

  const handleStartSync = async (mode: 'incremental' | 'history') => {
    await runLocked(`chat:sync:${mode}`, async () => {
      try {
        await apiClient.startChatSync(
          accountFilter !== 'all' ? Number(accountFilter) : null,
          mode
        )
        await syncStatusQuery.refetch()
        toast.success(mode === 'history' ? '已启动全量历史聊天同步' : '已触发会话增量同步')
      } catch (err) {
        toast.error(errorMessage(err, '触发会话同步失败'))
      }
    })
  }

  const handleCancelSync = async (accId: number) => {
    await runLocked(`chat:cancel-sync:${accId}`, async () => {
      try {
        await apiClient.cancelChatSync(accId)
        await syncStatusQuery.refetch()
        toast.info('已停止同步')
      } catch (err) {
        toast.error(errorMessage(err, '停止同步失败'))
      }
    })
  }

  const handleMarkRead = async (conv: NormalizedConversation) => {
    if (conv.localId === null || conv.unreadCount <= 0) return
    await runLocked(`chat:read:${conv.key}`, async () => {
      try {
        await api(`/chat/conversations/${conv.localId}/read`, { method: 'POST' })
        void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
      } catch {
        // Ignore silent read-mark failures
      }
    })
  }

  const handleApplyQuickReply = (text: string) => {
    setDraftText(text)
    requestAnimationFrame(() => {
      composerRef.current?.focus()
    })
  }

  const handleSendReply = async () => {
    const conv = activeConv
    const content = draftText.trim()
    if (!conv || !content) return
    const lockKey = `chat:send:${conv.key}`
    if (sendingLockRef.current.has(lockKey) || isLocked(lockKey)) return
    sendingLockRef.current.add(lockKey)
    const isDryRun = dryRun
    try {
      await runLocked(lockKey, async () => {
        try {
          if (conv.localId !== null) {
            const res = await api<{ ok?: boolean; message?: string }>(
              `/chat/conversations/${conv.localId}/reply`,
              {
                method: 'POST',
                body: { content, dry_run: isDryRun },
              }
            )
            toast.success(
              isDryRun
                ? res.message || '试运行校验通过（未实际发送）'
                : '回复已发送'
            )
          } else {
            const res = await apiClient.sendMessage({
              account_id: conv.accountId,
              conversation_id: conv.conversationId,
              receiver_id: conv.buyerId,
              content,
              dry_run: isDryRun,
            })
            toast.success(res.message || (isDryRun ? '试运行通过' : '消息已发送'))
          }
          if (!isDryRun) {
            setDraftText((prev) => (prev.trim() === content ? '' : prev))
            setAiPauseOverrides((prev) => {
              if (!Object.prototype.hasOwnProperty.call(prev, conv.key)) return prev
              const next = { ...prev }
              delete next[conv.key]
              return next
            })
            void queryClient.invalidateQueries({ queryKey: ['chat-messages', conv.key] })
            void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
          }
        } catch (err) {
          toast.error(errorMessage(err, '发送消息失败'))
        }
      })
    } finally {
      sendingLockRef.current.delete(lockKey)
    }
  }

  const getConvAiPauseInfo = (conv: NormalizedConversation | null) => {
    if (!conv) return { isPaused: false, remainingMinutes: 0, untilIso: null as string | null }
    const rawUntil = Object.prototype.hasOwnProperty.call(aiPauseOverrides, conv.key)
      ? aiPauseOverrides[conv.key]
      : conv.aiPausedUntil
    const parsed = parseApiDate(rawUntil)
    const remainingMs = parsed ? parsed.getTime() - Date.now() : 0
    if (remainingMs > 0) {
      return {
        isPaused: true,
        remainingMinutes: Math.max(1, Math.ceil(remainingMs / 60_000)),
        untilIso: rawUntil,
      }
    }
    return { isPaused: false, remainingMinutes: 0, untilIso: null as string | null }
  }

  const isConvAiActive = (conv: NormalizedConversation | null): boolean => {
    if (!conv || conv.role === 'buyer') return false
    const account = accountById.get(conv.accountId)
    return Boolean(
      aiCsConfig?.ai_cs_enabled &&
        aiCsConfig?.ai_enabled &&
        aiCsConfig?.ai_api_key_set &&
        (account?.auto_reply ?? true)
    )
  }

  const activeAiPause = getConvAiPauseInfo(activeConv)
  const activeConvAiActive = isConvAiActive(activeConv)

  const handleToggleAiPause = async () => {
    const conv = activeConv
    const localId = conv?.localId ?? null
    if (!conv || localId === null) {
      toast.info('当前会话尚未同步入库，请刷新后再切换托管状态')
      return
    }
    const nextPaused = !activeAiPause.isPaused
    await runLocked(`chat:ai-pause:${conv.key}`, async () => {
      try {
        const res = await apiClient.setConversationAiPause(localId, {
          paused: nextPaused,
        })
        const nextUntil = res.ai_paused_until ?? null
        setAiPauseOverrides((prev) => ({
          ...prev,
          [conv.key]: nextUntil,
        }))
        void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
        toast.success(
          nextPaused
            ? '已暂停该会话 AI 自动回复'
            : '已恢复该会话 AI 托管'
        )
      } catch (err) {
        toast.error(errorMessage(err, '切换 AI 托管状态失败'))
      }
    })
  }

  const openOrderDetail = (orderNo: string) => {
    const trimmed = (orderNo || '').trim()
    if (!trimmed) return
    if (props.onOpenOrder) {
      props.onOpenOrder(trimmed)
      return
    }
    const localMatch = allOrders.find((o) => o.order_no === trimmed)
    if (localMatch) {
      setDrawerOrderSnapshot(localMatch)
      return
    }
    void runLocked(`chat:open-order:${trimmed}`, async () => {
      try {
        const fetched = await apiClient.listOrders({ q: trimmed, limit: 10 })
        const exact = fetched.find((o) => o.order_no === trimmed) ?? fetched[0]
        if (exact) {
          setDrawerOrderSnapshot(exact)
        } else {
          navigate(`/orders?q=${encodeURIComponent(trimmed)}`)
        }
      } catch {
        navigate(`/orders?q=${encodeURIComponent(trimmed)}`)
      }
    })
  }

  const drawerOrder = useMemo(() => {
    if (!drawerOrderSnapshot) return null
    return allOrders.find((o) => o.id === drawerOrderSnapshot.id) ?? drawerOrderSnapshot
  }, [allOrders, drawerOrderSnapshot])

  const handleOpenChatFromDrawer = (target: OpenChatTarget) => {
    const match =
      (target.conversationId
        ? conversations.find(
            (c) =>
              c.accountId === target.accountId &&
              c.conversationId === target.conversationId
          )
        : undefined) ??
      (target.orderNo
        ? conversations.find(
            (c) => c.accountId === target.accountId && c.orderNo === target.orderNo
          )
        : undefined) ??
      (target.buyerId
        ? conversations.find(
            (c) => c.accountId === target.accountId && c.buyerId === target.buyerId
          )
        : undefined)

    if (match) {
      setSelectedKey(match.key)
      setMobileShowThread(true)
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

  const handleTranscribe = async (msgId: number) => {
    await runLocked(`chat:transcribe:${msgId}`, async () => {
      try {
        const res = await apiClient.transcribeMessage(msgId)
        if (res.transcript) {
          setTranscripts((prev) => ({ ...prev, [msgId]: res.transcript }))
        } else {
          toast.info('未识别到有效语音内容')
        }
      } catch (err) {
        toast.error(errorMessage(err, '语音转文字失败'))
      }
    })
  }

  const handleRecallMessage = async (msgId: number) => {
    const convKey = activeConv?.key
    await runLocked(`chat:recall:${msgId}`, async () => {
      try {
        await apiClient.recallMessage(msgId)
        toast.success('消息已撤回')
        if (convKey) {
          void queryClient.invalidateQueries({ queryKey: ['chat-messages', convKey] })
        }
        void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
      } catch (err) {
        toast.error(errorMessage(err, '撤回消息失败'))
      }
    })
  }

  const totalUnread = useMemo(
    () => conversations.reduce((acc, c) => acc + (c.unreadCount || 0), 0),
    [conversations]
  )

  const hasSyncBanner = Boolean(activeSync || riskPausedSync)

  return (
    <div className="space-y-3">
      <h1 className="sr-only">客服会话</h1>

      {/* Flush Top Underline Nav + Sync Action (No PageHeader!) */}
      <SectionSubNav
        items={[
          {
            to: '/chat',
            label: '会话收件箱',
            badge: totalUnread > 0 ? totalUnread : undefined,
          },
          {
            to: '/rules',
            label: '自动回复与 AI 客服',
          },
        ]}
        actions={
          <>
            <span className="hidden sm:inline text-xs text-muted-foreground tabular-nums">
              {conversationsTotal} 个会话
            </span>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 px-2.5 text-xs"
              disabled={isLocked('chat:sync:incremental')}
              onClick={() => void handleStartSync('incremental')}
            >
              <RefreshCw
                className={cn(
                  'size-3.5',
                  (activeSync || isLocked('chat:sync:incremental')) && 'animate-spin'
                )}
              />
              {isLocked('chat:sync:incremental') ? '同步中…' : '同步会话'}
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  aria-label="更多同步选项"
                  className="h-8 w-8 p-0 text-muted-foreground hover:text-foreground"
                >
                  <MoreHorizontal className="size-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-40 text-xs">
                <DropdownMenuItem
                  className="text-xs"
                  disabled={isLocked('chat:sync:history')}
                  onClick={() => void handleStartSync('history')}
                >
                  <History className="size-3.5" />
                  全量历史同步
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        }
      />

      {/* Chat Sync Status Banner */}
      {hasSyncBanner && (
        <div
          className={cn(
            'flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-1.5 text-xs',
            riskPausedSync
              ? 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-200'
              : 'border-border bg-muted/45 text-foreground'
          )}
        >
          <div className="flex items-center gap-2">
            {riskPausedSync ? (
              <AlertTriangle className="size-3.5 shrink-0" />
            ) : (
              <RefreshCw className="size-3.5 shrink-0 animate-spin" />
            )}
            <span>
              {riskPausedSync
                ? `账号 #${riskPausedSync.account_id} 触发频率保护已暂停同步（冷却至 ${formatDateTime(riskPausedSync.risk_paused_until)}）`
                : `正在同步账号 #${activeSync?.account_id}：会话 ${activeSync?.conversations_done ?? 0}/${activeSync?.conversations_total ?? '?'} · 已导入 ${activeSync?.messages_imported ?? 0} 条`}
            </span>
          </div>
          {activeSync && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-6 px-2 text-xs"
              disabled={isLocked(`chat:cancel-sync:${activeSync.account_id}`)}
              onClick={() => void handleCancelSync(activeSync.account_id)}
            >
              {isLocked(`chat:cancel-sync:${activeSync.account_id}`) ? (
                <Loader2 className="size-3 animate-spin" />
              ) : (
                <Square className="size-3" />
              )}
              停止
            </Button>
          )}
        </div>
      )}

      {/* Flush Full-Height 3-Pane IM Workspace (会话列表 | 聊天窗口 | 买家订单与快捷话术) */}
      <div
        className={cn(
          'grid min-h-[500px] grid-cols-1 overflow-hidden rounded-lg border border-border bg-card md:grid-cols-12',
          hasSyncBanner ? 'h-[calc(100vh-11rem)]' : 'h-[calc(100vh-8.5rem)]'
        )}
      >
        {/* LEFT PANE: Session List */}
        <ChatConversationList
          mobileShowThread={mobileShowThread}
          searchText={searchText}
          onSearchTextChange={setSearchText}
          accountFilter={accountFilter}
          onAccountFilterChange={(val) => {
            setAccountFilter(val)
            setConvLimit(200)
          }}
          accounts={accounts}
          unreadOnly={unreadOnly}
          onUnreadOnlyChange={setUnreadOnly}
          roleFilter={roleFilter}
          onRoleFilterChange={setRoleFilter}
          isLoading={conversationsQuery.isLoading}
          isFetching={conversationsQuery.isFetching}
          conversations={conversations}
          filteredConversations={filteredConversations}
          conversationsTotal={conversationsTotal}
          convLimit={convLimit}
          onLoadMore={() => setConvLimit((prev) => Math.min(500, prev + 200))}
          activeConvKey={activeConv?.key ?? null}
          brokenAvatars={brokenAvatars}
          onMarkAvatarBroken={(key) =>
            setBrokenAvatars((prev) => ({ ...prev, [key]: true }))
          }
          getConvAiPauseInfo={getConvAiPauseInfo}
          isConvAiActive={isConvAiActive}
          onSelectConversation={(conv) => {
            setSelectedKey(conv.key)
            setMobileShowThread(true)
            void handleMarkRead(conv)
          }}
        />

        {/* CENTER PANE: Message Thread & Composer */}
        <div
          className={cn(
            'flex min-h-0 min-w-0 flex-col overflow-hidden md:col-span-7 lg:col-span-6 lg:border-r lg:border-border',
            mobileShowThread ? 'flex' : 'hidden md:flex'
          )}
        >
          {/* Mobile Back-to-List Bar (< md) */}
          <div className="flex items-center justify-between gap-2 border-b border-border bg-muted/25 px-3 py-2 md:hidden">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 gap-1.5 text-xs font-medium"
              onClick={() => setMobileShowThread(false)}
            >
              <ArrowLeft className="size-3.5" />
              返回列表
              {totalUnread > 0 && (
                <Badge variant="destructive" className="h-4 px-1 text-[10px] tabular-nums">
                  {totalUnread}
                </Badge>
              )}
            </Button>
            {relatedOrders.length > 0 && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 text-xs"
                onClick={() => openOrderDetail(relatedOrders[0].order_no)}
              >
                <Package className="size-3.5" />
                关联订单 ({relatedOrders.length})
              </Button>
            )}
          </div>

          {!activeConv ? (
            isResolvingUrlTarget ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-2.5 p-6">
                <RefreshCw className="size-4 animate-spin text-muted-foreground" />
                <div className="text-xs text-muted-foreground">正在定位会话…</div>
              </div>
            ) : (
              <div className="flex flex-1 items-center justify-center p-6">
                <EmptyState
                  icon={MessageCircle}
                  title="选择会话查看消息"
                  description="从左侧选择买家会话即可查看聊天记录并直接回复。"
                />
              </div>
            )
          ) : (
            <>
              {/* Thread Header */}
              <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 border-b border-border px-3.5 py-2">
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <h2 className="truncate text-sm font-semibold text-foreground">
                      {activeConv.buyerNick}
                    </h2>
                    {activeConv.buyerId && (
                      <CopyableText
                        value={activeConv.buyerId}
                        label="买家 ID"
                        size="xs"
                        className="shrink-0 text-muted-foreground"
                      />
                    )}
                    {activeConvAiActive &&
                      (activeAiPause.isPaused ? (
                        <StatusBadge
                          tone="warning"
                          icon={<Pause className="size-3" />}
                          label={`人工接管 · 剩 ${activeAiPause.remainingMinutes} 分钟`}
                        />
                      ) : (
                        <StatusBadge
                          tone="success"
                          icon={<Bot className="size-3" />}
                          label="AI 托管中"
                        />
                      ))}
                  </div>
                  {activeConv.itemTitle && (
                    <div className="truncate text-xs text-muted-foreground">
                      {activeConv.itemTitle}
                    </div>
                  )}
                </div>

                <div className="flex shrink-0 flex-wrap items-center gap-1">
                  {activeConvAiActive && activeConv.localId !== null && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2 text-xs"
                      disabled={togglingAiPause}
                      onClick={() => void handleToggleAiPause()}
                    >
                      {togglingAiPause ? (
                        <Loader2 className="size-3 animate-spin" />
                      ) : activeAiPause.isPaused ? (
                        <Play className="size-3" />
                      ) : (
                        <Pause className="size-3" />
                      )}
                      {activeAiPause.isPaused ? '恢复 AI' : '暂停 AI'}
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                    disabled={manualSyncing || messagesQuery.isFetching}
                    onClick={() => void handleRefreshThread()}
                  >
                    <RefreshCw
                      className={cn(
                        'size-3.5',
                        (manualSyncing || messagesQuery.isFetching) && 'animate-spin'
                      )}
                    />
                    刷新
                  </Button>
                  {activeConv.unreadCount > 0 && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                      disabled={isLocked(`chat:read:${activeConv.key}`)}
                      onClick={() => void handleMarkRead(activeConv)}
                    >
                      <CheckCheck className="size-3.5" />
                      已读
                    </Button>
                  )}
                </div>
              </div>

              {/* Scrollable Messages */}
              <ScrollArea className="min-h-0 w-full flex-1 bg-muted/25">
                {messagesQuery.isLoading ? (
                  <div className="w-full min-w-0 space-y-2.5 p-4">
                    {Array.from({ length: 5 }).map((_, i) => (
                      <Skeleton key={i} className="h-11 w-2/3 rounded-lg" />
                    ))}
                  </div>
                ) : messages.length === 0 ? (
                  <div className="w-full min-w-0 p-4 py-12 text-center text-xs text-muted-foreground">
                    暂无消息记录，可点击右上角更多菜单执行全量历史同步。
                  </div>
                ) : (
                  <div className="w-full min-w-0 space-y-2.5 p-4">
                    {hasMore && nextBefore !== null && activeConv.localId !== null && (
                      <div className="flex justify-center pb-1">
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-7 px-3 text-xs"
                          disabled={loadingOlder}
                          onClick={() => void handleLoadOlderMessages()}
                        >
                          {loadingOlder && <Loader2 className="size-3 animate-spin" />}
                          {loadingOlder ? '加载中…' : '加载更早消息'}
                        </Button>
                      </div>
                    )}

                    {messages.map((msg) => {
                      const explicitAudioUrl = msg.payload?.audio_url || ''
                      const firstPayloadUrl = msg.payload?.urls?.[0] || ''
                      const isAudioMsg =
                        msg.msgType === 'audio' ||
                        Boolean(explicitAudioUrl) ||
                        (msg.msgType !== 'video' && isLikelyAudioUrl(firstPayloadUrl))
                      const audioUrl = isAudioMsg
                        ? explicitAudioUrl || firstPayloadUrl || ''
                        : ''
                      const isRecalled =
                        Boolean(msg.payload?.recalled) || msg.msgType === 'withdraw'
                      const recalledOriginText = msg.payload?.origin_text?.trim() || ''
                      const recalledDir = msg.payload?.recalled_direction
                      const promotedRecalledBubble =
                        msg.direction === 'system' &&
                        msg.msgType === 'withdraw' &&
                        Boolean(recalledOriginText) &&
                        (recalledDir === 'out' || recalledDir === 'in')
                      const effectiveDir = promotedRecalledBubble
                        ? recalledDir
                        : msg.direction
                      const isOut = effectiveDir === 'out'
                      const isSys = effectiveDir === 'system' && !isAudioMsg
                      if (isSys) {
                        return (
                          <div
                            key={msg.key}
                            className="text-center text-[11px] text-muted-foreground"
                          >
                            <span
                              className={cn(
                                'inline-flex items-center gap-1 rounded-md px-2 py-0.5',
                                isRecalled
                                  ? 'border border-amber-500/30 bg-amber-500/10 text-amber-800 dark:text-amber-300'
                                  : 'bg-muted'
                              )}
                            >
                              {isRecalled && <RotateCcw className="size-3 shrink-0" />}
                              {msg.content || '[撤回了一条消息]'}
                            </span>
                          </div>
                        )
                      }
                      const displayContent = promotedRecalledBubble
                        ? recalledOriginText
                        : msg.content
                      const isImageMsg =
                        !isAudioMsg &&
                        (msg.msgType === 'image' ||
                          ((msg.payload?.urls?.length ?? 0) > 0 &&
                            msg.msgType !== 'video'))
                      const imageUrls = isImageMsg
                        ? (msg.payload?.urls ?? []).filter(Boolean)
                        : []
                      const videoUrl =
                        msg.msgType === 'video'
                          ? msg.payload?.urls?.[0] || msg.payload?.url || ''
                          : ''
                      const audioDuration = msg.payload?.duration ?? 0
                      const transcriptText =
                        (msg.id !== null ? transcripts[msg.id] : undefined) ||
                        msg.payload?.transcript ||
                        ''
                      const isTranscribing =
                        msg.id !== null ? isLocked(`chat:transcribe:${msg.id}`) : false
                      const isRecalling =
                        msg.id !== null ? isLocked(`chat:recall:${msg.id}`) : false
                      const hasCardTitle = Boolean(msg.payload?.title)
                      const msgTs = parseTimestampMs(msg.createdAt)
                      const currentMs = Date.now()
                      const canRecall =
                        isOut &&
                        !isRecalled &&
                        msg.id !== null &&
                        !Number.isNaN(msgTs) &&
                        currentMs - msgTs >= -5000 &&
                        currentMs - msgTs <= 115_000
                      const peerRead =
                        typeof msg.payload?.peer_read === 'boolean'
                          ? msg.payload.peer_read
                          : null

                      return (
                        <div
                          key={msg.key}
                          className={cn(
                            'flex w-full min-w-0 flex-col gap-1',
                            isOut ? 'items-end' : 'items-start'
                          )}
                        >
                          <div
                            className={cn(
                              'max-w-[82%] min-w-0 rounded-lg px-3 py-2 text-sm leading-relaxed whitespace-pre-wrap break-words [overflow-wrap:anywhere]',
                              isOut
                                ? 'chat-bubble-out bg-primary text-primary-foreground shadow-2xs'
                                : 'chat-bubble-in border border-border/80 bg-card text-foreground shadow-2xs',
                              isRecalled &&
                                (isOut
                                  ? 'border border-dashed border-primary-foreground/45 opacity-80 ring-1 ring-amber-400/50'
                                  : 'border border-dashed border-amber-500/45 opacity-80')
                            )}
                          >
                            {isImageMsg && imageUrls.length > 0 ? (
                              <div className="space-y-1.5">
                                <div className="flex flex-wrap gap-1.5">
                                  {imageUrls.map((url, idx) => (
                                    <img
                                      key={`${msg.key}-img-${idx}`}
                                      src={buildChatMediaUrl(url)}
                                      alt="聊天图片"
                                      onClick={() =>
                                        setLightbox({
                                          images: imageUrls.map((u) => buildChatMediaUrl(u)),
                                          index: idx,
                                          title: activeConv.buyerNick,
                                        })
                                      }
                                      className="max-h-56 rounded-md bg-background/20 object-contain cursor-zoom-in"
                                    />
                                  ))}
                                </div>
                                {msg.content &&
                                  msg.content !== '[图片]' &&
                                  msg.content !== '[图片消息]' && (
                                    <div>{msg.content}</div>
                                  )}
                              </div>
                            ) : isAudioMsg ? (
                              audioUrl ? (
                                <div className="space-y-1.5">
                                  <div className="flex flex-wrap items-center gap-2">
                                    <audio
                                      controls
                                      preload="metadata"
                                      src={buildChatMediaUrl(audioUrl)}
                                      className="h-9 w-[220px] max-w-full"
                                    />
                                    {audioDuration > 0 && (
                                      <span
                                        className={cn(
                                          'rounded px-1.5 py-0.5 font-mono text-[11px] tabular-nums',
                                          isOut
                                            ? 'bg-primary-foreground/15 text-primary-foreground'
                                            : 'bg-background/70 text-muted-foreground'
                                        )}
                                      >
                                        {Math.round(audioDuration)}"
                                      </span>
                                    )}
                                    {msg.id !== null && (
                                      <button
                                        type="button"
                                        disabled={isTranscribing}
                                        onClick={() => void handleTranscribe(msg.id!)}
                                        className={cn(
                                          'inline-flex items-center gap-1 rounded border px-2 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60',
                                          isOut
                                            ? 'border-primary-foreground/30 bg-primary-foreground/10 text-primary-foreground hover:bg-primary-foreground/20'
                                            : 'border-border bg-background/80 text-foreground hover:bg-background'
                                        )}
                                      >
                                        {isTranscribing ? (
                                          <Loader2 className="size-3 animate-spin" />
                                        ) : (
                                          <FileText className="size-3" />
                                        )}
                                        {isTranscribing ? '转换中…' : '转文字'}
                                      </button>
                                    )}
                                  </div>
                                  {transcriptText && (
                                    <div
                                      className={cn(
                                        'rounded px-2.5 py-1.5 text-xs leading-relaxed',
                                        isOut
                                          ? 'bg-primary-foreground/15 text-primary-foreground'
                                          : 'bg-background/70 text-foreground'
                                      )}
                                    >
                                      {transcriptText}
                                    </div>
                                  )}
                                </div>
                              ) : (
                                <div className="flex items-center gap-2 text-xs">
                                  <span>{msg.content || '[语音消息]'}</span>
                                  <button
                                    type="button"
                                    onClick={() => void handleRefreshThread()}
                                    className={cn(
                                      'inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] underline-offset-2 hover:underline cursor-pointer',
                                      isOut
                                        ? 'bg-primary-foreground/15 text-primary-foreground'
                                        : 'bg-background/70 text-muted-foreground hover:text-foreground'
                                    )}
                                  >
                                    <RefreshCw className="size-3" />
                                    刷新同步
                                  </button>
                                </div>
                              )
                            ) : msg.msgType === 'video' && videoUrl ? (
                              <video
                                controls
                                preload="metadata"
                                src={buildChatMediaUrl(videoUrl)}
                                className="max-h-56 rounded-md"
                              />
                            ) : hasCardTitle ? (
                              <div className="space-y-1">
                                <div className="font-medium">{msg.payload?.title}</div>
                                {msg.payload?.desc && (
                                  <div
                                    className={cn(
                                      'text-xs',
                                      isOut
                                        ? 'text-primary-foreground/80'
                                        : 'text-muted-foreground'
                                    )}
                                  >
                                    {msg.payload.desc}
                                  </div>
                                )}
                                {msg.orderNo && (
                                  <button
                                    type="button"
                                    onClick={() => openOrderDetail(msg.orderNo!)}
                                    className={cn(
                                      'mt-1 inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-medium cursor-pointer',
                                      isOut
                                        ? 'bg-primary-foreground/20 text-primary-foreground hover:bg-primary-foreground/30'
                                        : 'bg-background text-foreground hover:bg-background/80'
                                    )}
                                  >
                                    <Package className="size-3" />
                                    查看关联订单
                                  </button>
                                )}
                              </div>
                            ) : (
                              displayContent
                            )}
                          </div>

                          <div className="flex flex-wrap items-center gap-1.5 text-[10px] text-muted-foreground">
                            {isRecalled && (
                              <Badge
                                variant="warning"
                                className="h-4 gap-0.5 px-1.5 text-[10px] font-medium"
                              >
                                <RotateCcw className="size-2.5" />
                                已撤回
                              </Badge>
                            )}
                            {!isRecalled && isOut && peerRead !== null && (
                              <span
                                className={cn(
                                  'inline-flex items-center gap-0.5 font-medium',
                                  peerRead
                                    ? 'text-emerald-700 dark:text-emerald-400'
                                    : 'text-muted-foreground'
                                )}
                              >
                                {peerRead && <CheckCheck className="size-3" />}
                                {peerRead ? '已读' : '未读'}
                              </span>
                            )}
                            {canRecall && (
                              <button
                                type="button"
                                disabled={isRecalling}
                                onClick={() => void handleRecallMessage(msg.id!)}
                                className="inline-flex items-center gap-0.5 rounded px-1 py-0.5 text-[10px] text-muted-foreground hover:bg-muted hover:text-foreground cursor-pointer disabled:opacity-50"
                              >
                                {isRecalling ? (
                                  <Loader2 className="size-2.5 animate-spin" />
                                ) : (
                                  <RotateCcw className="size-2.5" />
                                )}
                                {isRecalling ? '撤回中…' : '撤回'}
                              </button>
                            )}
                            {msg.auto && (
                              <Badge variant="outline" className="h-4 px-1 text-[10px]">
                                自动回复
                              </Badge>
                            )}
                            {msg.orderNo && (
                              <button
                                type="button"
                                onClick={() => openOrderDetail(msg.orderNo!)}
                                className="inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-foreground hover:underline cursor-pointer"
                              >
                                <Package className="size-2.5" />
                                #{msg.orderNo.slice(-6)}
                              </button>
                            )}
                            <span className="tabular-nums">{formatDateTime(msg.createdAt)}</span>
                          </div>
                        </div>
                      )
                    })}
                    <div ref={threadEndRef} />
                  </div>
                )}
              </ScrollArea>

              {/* Compact Composer */}
              <div
                className={cn(
                  'space-y-2 border-t border-border p-2.5 transition-colors',
                  dryRun ? 'bg-amber-500/[0.06]' : 'bg-muted/15'
                )}
              >
                {dryRun && (
                  <div
                    role="status"
                    className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/45 bg-amber-500/12 px-2.5 py-1.5 text-xs text-amber-950 dark:text-amber-200"
                  >
                    <span className="inline-flex items-center gap-1.5 font-medium">
                      <AlertTriangle className="size-3.5 shrink-0 text-amber-600 dark:text-amber-300" />
                      试运行模式已开启：仅做链路校验，不会真实发送给买家
                    </span>
                    <button
                      type="button"
                      onClick={() => setDryRun(false)}
                      className="rounded border border-amber-600/35 bg-background px-2 py-0.5 text-[11px] font-medium text-foreground hover:bg-background/80 cursor-pointer"
                    >
                      切回真实发送
                    </button>
                  </div>
                )}

                {/* Quick Reply Chips + Buyer Note */}
                <div className="flex flex-wrap items-center gap-1.5">
                  {QUICK_REPLIES.slice(0, 4).map((qr) => (
                    <button
                      key={qr.label}
                      type="button"
                      onClick={() => handleApplyQuickReply(qr.text)}
                      className="h-6 rounded border border-border bg-background px-2 text-[11px] text-muted-foreground transition-colors hover:text-foreground cursor-pointer lg:hidden"
                    >
                      {qr.label}
                    </button>
                  ))}
                  {activeConv && (
                    <button
                      type="button"
                      onClick={() => {
                        const curNote = String(
                          (activeConv as unknown as { buyer_note?: string }).buyer_note ?? ''
                        )
                        const next = window.prompt('编辑买家备注（最多 500 字）', curNote)
                        if (next === null) return
                        const refId = activeConv.conversationId
                        void apiClient
                          .updateConversationNote(refId, next.trim())
                          .then(() => {
                            void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
                            toast.success('买家备注已保存')
                          })
                          .catch((err) => toast.error(errorMessage(err, '保存买家备注失败')))
                      }}
                      className="h-6 rounded border border-border bg-background px-2 text-[11px] text-muted-foreground transition-colors hover:text-foreground cursor-pointer"
                    >
                      {(activeConv as unknown as { buyer_note?: string }).buyer_note
                        ? `备注：${String((activeConv as unknown as { buyer_note?: string }).buyer_note).slice(0, 12)}`
                        : '+ 买家备注'}
                    </button>
                  )}
                </div>

                <Textarea
                  ref={composerRef}
                  rows={2}
                  aria-label="输入回复消息"
                  value={draftText}
                  onChange={(e) => setDraftText(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.nativeEvent.isComposing) return
                    if (e.key === 'Enter' && !e.shiftKey) {
                      e.preventDefault()
                      void handleSendReply()
                    }
                  }}
                  placeholder={
                    dryRun
                      ? '输入试运行测试消息（不会真实发送）…'
                      : '输入回复内容，按 Enter 发送，Shift + Enter 换行…'
                  }
                  className={cn(
                    'resize-none bg-background text-sm',
                    dryRun && 'border-amber-500/45'
                  )}
                />

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <label className="flex items-center gap-1.5 text-xs text-muted-foreground cursor-pointer select-none">
                      <Switch
                        checked={dryRun}
                        onCheckedChange={setDryRun}
                        aria-label="试运行模式"
                      />
                      <span
                        className={cn(
                          dryRun && 'font-medium text-amber-800 dark:text-amber-300'
                        )}
                      >
                        试运行
                      </span>
                    </label>
                    {!dryRun && (
                      <span className="hidden sm:inline text-[11px] text-muted-foreground">
                        · 人工回复后自动回复将暂停避让
                      </span>
                    )}
                  </div>

                  <Button
                    type="button"
                    size="sm"
                    variant={dryRun ? 'outline' : 'default'}
                    className={cn(
                      'h-8 px-3.5 text-xs font-medium',
                      dryRun &&
                        'border-amber-500/50 bg-amber-500/15 text-amber-950 hover:bg-amber-500/25 dark:text-amber-200'
                    )}
                    disabled={sending || !draftText.trim()}
                    onClick={() => void handleSendReply()}
                  >
                    {sending ? (
                      <Loader2 className="size-3.5 animate-spin" />
                    ) : (
                      <Send className="size-3.5" />
                    )}
                    {sending ? '发送中…' : dryRun ? '试运行校验' : '发送'}
                  </Button>
                </div>
              </div>
            </>
          )}
        </div>

        {/* RIGHT PANE: Buyer Orders & Quick Replies */}
        <ChatSidePanel
          activeConv={activeConv}
          relatedOrders={relatedOrders}
          onOpenOrderDrawer={setDrawerOrderSnapshot}
          onApplyQuickReply={handleApplyQuickReply}
        />
      </div>

      {drawerOrder && (
        <Suspense fallback={null}>
          <OrderDrawer
            order={drawerOrder}
            open={Boolean(drawerOrder)}
            onOpenChange={(open) => !open && setDrawerOrderSnapshot(null)}
            onOpenChat={handleOpenChatFromDrawer}
          />
        </Suspense>
      )}

      <ImageLightbox
        images={lightbox?.images ?? []}
        initialIndex={lightbox?.index ?? 0}
        open={Boolean(lightbox)}
        onClose={() => setLightbox(null)}
        title={lightbox?.title}
      />
    </div>
  )
}
