import { useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Bot,
  CheckCheck,
  ExternalLink,
  FileText,
  Loader2,
  MessageCircle,
  Package,
  Pause,
  Play,
  RefreshCw,
  Search,
  Send,
  ShoppingBag,
  Square,
  User,
} from 'lucide-react'
import { toast } from 'sonner'
import { api, apiClient, buildChatMediaUrl, buildQuery } from '@/lib/api'
import {
  cn,
  errorMessage,
  formatDateTime,
  formatPrice,
  formatRelativeTime,
  parseApiDate,
} from '@/lib/utils'
import type { ChatMessagePayload, ChatMessageRecord, OrderRecord } from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { EmptyState } from '@/components/common/EmptyState'
import { ImageLightbox } from '@/components/common/ImageLightbox'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { AutoReplyPage } from './AutoReplyPage'
import {
  formatOrderStatusLabel,
  getOrderStatusBadgeVariant,
} from '../orders/OrderDrawer'

interface NormalizedConversation {
  key: string
  localId: number | null
  accountId: number
  conversationId: string
  buyerId: string
  buyerNick: string
  buyerAvatar: string
  itemTitle: string
  itemImage: string
  itemPrice: number | null
  lastMessage: string
  lastMessageAt: string
  unreadCount: number
  orderNo: string
  role: string
  aiPausedUntil: string | null
}

interface NormalizedMessage {
  key: string
  id: number | null
  direction: 'in' | 'out' | 'system'
  sender: string
  content: string
  createdAt: string
  msgType: string
  payload?: ChatMessagePayload
  auto?: boolean
  orderNo?: string
}

export interface ChatPageProps {
  accounts?: unknown[]
  notify?: (type: 'success' | 'error' | 'info', text: string) => void
  view?: 'chat' | 'rules'
  initialConversation?: { accountId: number; conversationId: string }
  onOpenOrder?: (orderNo: string) => void
}

interface ConversationsPage {
  items: NormalizedConversation[]
  total: number
}

interface ConversationMessagesPage {
  items: NormalizedMessage[]
  hasMore: boolean
  nextBefore: number | null
}

function parseTimestampMs(raw: string): number {
  if (!raw) return Number.NaN
  const normalized = raw.includes('T') ? raw : raw.replace(' ', 'T')
  return Date.parse(normalized)
}

function payloadRichness(msg: NormalizedMessage): number {
  let score = msg.orderNo ? 1 : 0
  if (!msg.payload) return score
  for (const val of Object.values(msg.payload)) {
    if (Array.isArray(val)) {
      if (val.length > 0) score += 2
    } else if (val !== undefined && val !== null && val !== '' && val !== false) {
      score += 1
    }
  }
  return score
}

function pickPreferredMessage(
  a: NormalizedMessage,
  b: NormalizedMessage
): NormalizedMessage {
  const scoreA = payloadRichness(a)
  const scoreB = payloadRichness(b)
  if (scoreA !== scoreB) {
    return scoreA > scoreB ? a : b
  }
  if (a.id !== null && b.id !== null) {
    return a.id <= b.id ? a : b
  }
  return a.id !== null ? a : b
}

const AUDIO_EXT_RE = /\.(amr|wav|mp3|m4a|aac|ogg|opus|3gp|3gpp|spx|silk|flac)(?:[?#]|$)/i

function isLikelyAudioUrl(raw?: string): boolean {
  return Boolean(raw && AUDIO_EXT_RE.test(raw.trim()))
}

function getMediaUrlFingerprint(msg: NormalizedMessage): string {
  const u = msg.payload?.audio_url || msg.payload?.urls?.[0] || ''
  return u.trim()
}

function dedupMessages(list: NormalizedMessage[]): NormalizedMessage[] {
  const seenIds = new Set<number>()
  const uniqueById: NormalizedMessage[] = []
  for (const msg of list) {
    if (msg.id !== null) {
      if (seenIds.has(msg.id)) continue
      seenIds.add(msg.id)
    }
    uniqueById.push(msg)
  }

  const result: NormalizedMessage[] = []
  for (const msg of uniqueById) {
    const prev = result[result.length - 1]
    if (
      prev &&
      prev.direction === msg.direction &&
      prev.content === msg.content
    ) {
      const prevMedia = getMediaUrlFingerprint(prev)
      const currMedia = getMediaUrlFingerprint(msg)
      const distinctMedia = Boolean(prevMedia && currMedia && prevMedia !== currMedia)
      const prevTs = parseTimestampMs(prev.createdAt)
      const currTs = parseTimestampMs(msg.createdAt)
      if (
        !distinctMedia &&
        !Number.isNaN(prevTs) &&
        !Number.isNaN(currTs) &&
        Math.abs(currTs - prevTs) <= 5000
      ) {
        result[result.length - 1] = pickPreferredMessage(prev, msg)
        continue
      }
    }
    result.push(msg)
  }
  return result
}

async function fetchConversations(
  accountId?: number,
  limit = 200
): Promise<ConversationsPage> {
  try {
    const raw = await api<Record<string, unknown>>(
      `/chat/conversations${buildQuery({ account_id: accountId, limit })}`
    )
    const list = Array.isArray(raw)
      ? raw
      : Array.isArray(raw?.items)
        ? (raw.items as Record<string, unknown>[])
        : []
    const items: NormalizedConversation[] = list.map((c, idx) => {
      const accId = Number(c.account_id ?? 0)
      const convId = String(c.conversation_id ?? c.session_id ?? c.id ?? idx)
      const localId = typeof c.id === 'number' ? c.id : null
      return {
        key: `${accId}:${convId}`,
        localId,
        accountId: accId,
        conversationId: convId,
        buyerId: String(c.buyer_id ?? c.peer_user_id ?? ''),
        buyerNick: String(c.buyer_nick ?? c.peer_nick ?? c.buyer_id ?? '闲鱼买家'),
        buyerAvatar: String(c.buyer_avatar ?? ''),
        itemTitle: String(c.item_title ?? ''),
        itemImage: String(c.item_image ?? ''),
        itemPrice:
          typeof c.item_price === 'number' ? c.item_price : null,
        lastMessage: String(c.last_message ?? c.last_content ?? ''),
        lastMessageAt: String(c.last_message_at ?? c.updated_at ?? ''),
        unreadCount: Number(c.unread_count ?? 0),
        orderNo: String(c.order_no ?? ''),
        role: String(c.role ?? ''),
        aiPausedUntil:
          typeof c.ai_paused_until === 'string' && c.ai_paused_until.trim()
            ? c.ai_paused_until.trim()
            : null,
      }
    })
    const total =
      !Array.isArray(raw) && typeof raw?.total === 'number'
        ? raw.total
        : items.length
    return { items, total }
  } catch {
    // Fallback to /messages aggregation
    const msgs = await apiClient.listMessages({ account_id: accountId, limit })
    const map = new Map<string, NormalizedConversation>()
    for (const m of msgs) {
      const key = `${m.account_id}:${m.conversation_id}`
      const existing = map.get(key)
      if (!existing) {
        map.set(key, {
          key,
          localId: null,
          accountId: m.account_id,
          conversationId: m.conversation_id,
          buyerId: m.direction === 'in' ? m.sender_id : '',
          buyerNick: m.direction === 'in' ? m.sender_id : `会话 ${m.conversation_id.slice(0, 8)}`,
          buyerAvatar: '',
          itemTitle: '',
          itemImage: '',
          itemPrice: null,
          lastMessage: m.content,
          lastMessageAt: m.created_at,
          unreadCount: m.direction === 'in' && !m.handled ? 1 : 0,
          orderNo: '',
          role: '',
          aiPausedUntil: null,
        })
      }
    }
    const items = Array.from(map.values())
    return { items, total: items.length }
  }
}

async function fetchConversationMessages(
  conv: NormalizedConversation,
  opts?: { sync?: boolean; before?: number; limit?: number }
): Promise<ConversationMessagesPage> {
  const limit = opts?.limit ?? 100
  if (conv.localId !== null) {
    try {
      const qs = buildQuery({
        limit,
        sync: opts?.sync ? 1 : undefined,
        before: opts?.before,
      })
      const raw = await api<Record<string, unknown>>(
        `/chat/conversations/${conv.localId}/messages${qs}`
      )
      const list = Array.isArray(raw)
        ? raw
        : Array.isArray(raw?.items)
          ? (raw.items as Record<string, unknown>[])
          : []
      const items: NormalizedMessage[] = list.map((m, idx) => {
        const dir = String(m.direction ?? 'in')
        const card = (m.card ?? m.extra) as Record<string, unknown> | undefined
        const payload = (
          m.payload && typeof m.payload === 'object' ? m.payload : undefined
        ) as ChatMessagePayload | undefined
        const orderNo =
          typeof payload?.order_no === 'string' && payload.order_no
            ? payload.order_no
            : card && typeof card.order_no === 'string' && card.order_no
              ? card.order_no
              : undefined
        return {
          key: String(m.id ?? `${idx}-${m.created_at}`),
          id: typeof m.id === 'number' ? m.id : null,
          direction: dir === 'out' ? 'out' : dir === 'system' ? 'system' : 'in',
          sender: String(m.sender_nick ?? m.sender_id ?? ''),
          content: String(m.content ?? ''),
          createdAt: String(m.created_at ?? ''),
          msgType: String(m.msg_type ?? 'text'),
          payload,
          auto: Boolean(m.auto ?? m.is_auto),
          orderNo,
        }
      })
      const hasMore = Boolean(!Array.isArray(raw) && raw?.has_more)
      const nextBeforeRaw = !Array.isArray(raw) ? raw?.next_before : null
      const nextBefore =
        typeof nextBeforeRaw === 'number' && Number.isFinite(nextBeforeRaw)
          ? nextBeforeRaw
          : null
      return { items, hasMore, nextBefore }
    } catch (err) {
      if (opts?.before !== undefined) {
        throw err
      }
      // Fallback below
    }
  }
  const msgs: ChatMessageRecord[] = await apiClient.listMessages({
    account_id: conv.accountId,
    conversation_id: conv.conversationId,
    limit,
  })
  return {
    items: msgs
      .slice()
      .reverse()
      .map((m) => ({
        key: String(m.id),
        id: m.id,
        direction: m.direction === 'out' ? 'out' : 'in',
        sender: m.sender_id,
        content: m.content,
        createdAt: m.created_at,
        msgType: 'text',
      })),
    hasMore: false,
    nextBefore: null,
  }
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
  const [transcripts, setTranscripts] = useState<Record<number, string>>({})
  const [transcribingIds, setTranscribingIds] = useState<Record<number, boolean>>({})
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

  // Pagination & thread sync state
  const [convLimit, setConvLimit] = useState(200)
  const syncedConvAtRef = useRef<Record<string, number>>({})
  const pendingSyncConvRef = useRef<Record<string, boolean>>({})
  const prevActiveKeyRef = useRef<string>('')
  const [manualSyncing, setManualSyncing] = useState(false)
  const [olderMessagesByConv, setOlderMessagesByConv] = useState<
    Record<string, NormalizedMessage[]>
  >({})
  const [olderHasMoreByConv, setOlderHasMoreByConv] = useState<
    Record<string, boolean>
  >({})
  const [olderNextBeforeByConv, setOlderNextBeforeByConv] = useState<
    Record<string, number | null>
  >({})
  const [loadingOlder, setLoadingOlder] = useState(false)

  // Composer & AI Takeover state
  const [draftText, setDraftText] = useState('')
  const [dryRun, setDryRun] = useState(false)
  const [sending, setSending] = useState(false)
  const [togglingAiPause, setTogglingAiPause] = useState(false)
  const [aiPauseOverrides, setAiPauseOverrides] = useState<
    Record<string, string | null>
  >({})
  const [nowMs, setNowMs] = useState(() => Date.now())
  const threadEndRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 15_000)
    return () => window.clearInterval(timer)
  }, [])

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })

  const syncStatusQuery = useQuery({
    queryKey: ['chat-sync-status', accountFilter],
    queryFn: () =>
      apiClient.chatSyncStatus(
        accountFilter !== 'all' ? Number(accountFilter) : undefined
      ),
    refetchInterval: 5000,
    retry: 1,
  })

  const conversationsQuery = useQuery({
    queryKey: ['chat-conversations', accountFilter, convLimit],
    queryFn: () =>
      fetchConversations(
        accountFilter !== 'all' ? Number(accountFilter) : undefined,
        convLimit
      ),
    placeholderData: (prev) => prev,
    refetchInterval: 10_000,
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

  if (activeConv?.key && prevActiveKeyRef.current !== activeConv.key) {
    prevActiveKeyRef.current = activeConv.key
    const now = Date.now()
    const lastSynced = syncedConvAtRef.current[activeConv.key] ?? 0
    if (now - lastSynced >= 25_000) {
      pendingSyncConvRef.current[activeConv.key] = true
    }
  }

  const messagesQuery = useQuery({
    queryKey: ['chat-messages', activeConv?.key],
    queryFn: () => {
      const conv = activeConv!
      const shouldSync = Boolean(pendingSyncConvRef.current[conv.key])
      if (shouldSync) {
        delete pendingSyncConvRef.current[conv.key]
        syncedConvAtRef.current[conv.key] = Date.now()
      }
      return fetchConversationMessages(conv, { sync: shouldSync, limit: 100 })
    },
    enabled: Boolean(activeConv),
    refetchInterval: 8000,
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

  const handleRefreshThread = async () => {
    if (!activeConv) return
    setManualSyncing(true)
    try {
      pendingSyncConvRef.current[activeConv.key] = true
      await messagesQuery.refetch()
      void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
    } finally {
      setManualSyncing(false)
    }
  }

  const handleLoadOlderMessages = async () => {
    if (
      !activeConv ||
      activeConv.localId === null ||
      nextBefore === null ||
      loadingOlder
    ) {
      return
    }
    const convKey = activeConv.key
    setLoadingOlder(true)
    try {
      const page = await fetchConversationMessages(activeConv, {
        before: nextBefore,
        limit: 100,
      })
      setOlderMessagesByConv((prev) => ({
        ...prev,
        [convKey]: [...page.items, ...(prev[convKey] ?? [])],
      }))
      setOlderHasMoreByConv((prev) => ({
        ...prev,
        [convKey]: page.hasMore,
      }))
      setOlderNextBeforeByConv((prev) => ({
        ...prev,
        [convKey]: page.nextBefore,
      }))
    } catch (err) {
      toast.error(errorMessage(err, '加载更早历史消息失败'))
    } finally {
      setLoadingOlder(false)
    }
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
    try {
      await apiClient.startChatSync(
        accountFilter !== 'all' ? Number(accountFilter) : null,
        mode
      )
      await syncStatusQuery.refetch()
      toast.success(mode === 'history' ? '已启动全量历史聊天同步' : '已触发增量消息同步')
    } catch (err) {
      toast.error(errorMessage(err, '触发聊天同步失败'))
    }
  }

  const handleCancelSync = async (accId: number) => {
    try {
      await apiClient.cancelChatSync(accId)
      await syncStatusQuery.refetch()
      toast.info('已请求停止同步')
    } catch (err) {
      toast.error(errorMessage(err, '取消同步失败'))
    }
  }

  const handleMarkRead = async (conv: NormalizedConversation) => {
    if (conv.localId === null || conv.unreadCount <= 0) return
    try {
      await api(`/chat/conversations/${conv.localId}/read`, { method: 'POST' })
      void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
    } catch {
      // Ignore silent read-mark failures
    }
  }

  const handleSendReply = async () => {
    if (!activeConv || !draftText.trim()) return
    setSending(true)
    try {
      if (activeConv.localId !== null) {
        const res = await api<{ ok?: boolean; message?: string }>(
          `/chat/conversations/${activeConv.localId}/reply`,
          {
            method: 'POST',
            body: { content: draftText.trim(), dry_run: dryRun },
          }
        )
        toast.success(
          dryRun
            ? res.message || '试运行校验通过（未真实发送）'
            : '回复已发送'
        )
      } else {
        const res = await apiClient.sendMessage({
          account_id: activeConv.accountId,
          conversation_id: activeConv.conversationId,
          receiver_id: activeConv.buyerId,
          content: draftText.trim(),
          dry_run: dryRun,
        })
        toast.success(res.message || (dryRun ? '试运行通过' : '消息已发送'))
      }
      if (!dryRun) {
        setDraftText('')
        setAiPauseOverrides((prev) => {
          if (!Object.prototype.hasOwnProperty.call(prev, activeConv.key)) return prev
          const next = { ...prev }
          delete next[activeConv.key]
          return next
        })
        void queryClient.invalidateQueries({ queryKey: ['chat-messages', activeConv.key] })
        void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
      }
    } catch (err) {
      toast.error(errorMessage(err, '发送消息失败'))
    } finally {
      setSending(false)
    }
  }

  const getConvAiPauseInfo = (conv: NormalizedConversation | null) => {
    if (!conv) return { isPaused: false, remainingMinutes: 0, untilIso: null as string | null }
    const rawUntil = Object.prototype.hasOwnProperty.call(aiPauseOverrides, conv.key)
      ? aiPauseOverrides[conv.key]
      : conv.aiPausedUntil
    const parsed = parseApiDate(rawUntil)
    const remainingMs = parsed ? parsed.getTime() - nowMs : 0
    if (remainingMs > 0) {
      return {
        isPaused: true,
        remainingMinutes: Math.max(1, Math.ceil(remainingMs / 60_000)),
        untilIso: rawUntil,
      }
    }
    return { isPaused: false, remainingMinutes: 0, untilIso: null as string | null }
  }

  const activeAiPause = getConvAiPauseInfo(activeConv)

  const handleToggleAiPause = async () => {
    if (!activeConv || activeConv.localId === null) {
      toast.info('当前会话尚未同步入库，请先刷新同步后再切换托管状态')
      return
    }
    const nextPaused = !activeAiPause.isPaused
    setTogglingAiPause(true)
    try {
      const res = await apiClient.setConversationAiPause(activeConv.localId, {
        paused: nextPaused,
      })
      const nextUntil = res.ai_paused_until ?? null
      setNowMs(Date.now())
      setAiPauseOverrides((prev) => ({
        ...prev,
        [activeConv.key]: nextUntil,
      }))
      void queryClient.invalidateQueries({ queryKey: ['chat-conversations'] })
      toast.success(
        nextPaused
          ? '已暂停该会话 AI 自动回复（人工接管中）'
          : '已恢复该会话 AI 托管'
      )
    } catch (err) {
      toast.error(errorMessage(err, '切换 AI 托管状态失败'))
    } finally {
      setTogglingAiPause(false)
    }
  }

  const openOrderDetail = (orderNo: string) => {
    if (props.onOpenOrder) {
      props.onOpenOrder(orderNo)
      return
    }
    navigate(`/orders?q=${encodeURIComponent(orderNo)}`)
  }

  const handleTranscribe = async (msgId: number) => {
    setTranscribingIds((prev) => ({ ...prev, [msgId]: true }))
    try {
      const res = await apiClient.transcribeMessage(msgId)
      if (res.transcript) {
        setTranscripts((prev) => ({ ...prev, [msgId]: res.transcript }))
      } else {
        toast.info('未识别到有效语音内容')
      }
    } catch (err) {
      toast.error(errorMessage(err, '语音转文字失败'))
    } finally {
      setTranscribingIds((prev) => ({ ...prev, [msgId]: false }))
    }
  }

  const totalUnread = useMemo(
    () => conversations.reduce((acc, c) => acc + (c.unreadCount || 0), 0),
    [conversations]
  )

  return (
    <div className="space-y-4">
      <PageHeader
        title="客服会话工作台"
        description="三栏式买家 IM 会话中心，实时查看关联订单、快捷回复与历史聊天同步"
        badge={
          totalUnread > 0 ? (
            <Badge variant="destructive">未读 {totalUnread}</Badge>
          ) : (
            <Badge variant="secondary">{conversationsTotal} 个会话</Badge>
          )
        }
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              onClick={() => navigate('/rules')}
            >
              <Bot className="size-4" />
              自动回复规则
            </Button>
            <Button
              variant="outline"
              size="sm"
              onClick={() => void handleStartSync('incremental')}
            >
              <RefreshCw className={cn('size-4', activeSync && 'animate-spin')} />
              增量同步
            </Button>
            <Button size="sm" onClick={() => void handleStartSync('history')}>
              全量历史同步
            </Button>
          </>
        }
      />

      {/* Chat Sync Status Banner */}
      {(activeSync || riskPausedSync) && (
        <div
          className={cn(
            'flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3.5 py-2 text-xs',
            riskPausedSync
              ? 'border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300'
              : 'border-sky-500/40 bg-sky-500/10 text-sky-800 dark:text-sky-300'
          )}
        >
          <div className="flex items-center gap-2">
            {riskPausedSync ? (
              <AlertTriangle className="size-4 shrink-0" />
            ) : (
              <RefreshCw className="size-4 shrink-0 animate-spin" />
            )}
            <span>
              {riskPausedSync
                ? `账号 #${riskPausedSync.account_id} 触发闲鱼频率风控已自动暂停同步（冷却至 ${formatDateTime(riskPausedSync.risk_paused_until)}）`
                : `正在同步账号 #${activeSync?.account_id} 聊天记录：会话 ${activeSync?.conversations_done ?? 0}/${activeSync?.conversations_total ?? '?'} · 已导入 ${activeSync?.messages_imported ?? 0} 条消息`}
            </span>
          </div>
          {activeSync && (
            <Button
              variant="ghost"
              size="sm"
              className="h-6 px-2 text-xs"
              onClick={() => void handleCancelSync(activeSync.account_id)}
            >
              <Square className="size-3" />
              停止
            </Button>
          )}
        </div>
      )}

      {/* 3-Pane IM Workspace */}
      <div className="grid h-[calc(100vh-15.5rem)] min-h-[540px] grid-cols-1 overflow-hidden rounded-xl border bg-card lg:grid-cols-12">
        {/* LEFT PANE: Session List */}
        <div className="flex flex-col border-b lg:col-span-3 lg:border-r lg:border-b-0 min-h-0 min-w-0 overflow-hidden">
          <div className="space-y-2 border-b p-3">
            <div className="relative">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={searchText}
                onChange={(e) => setSearchText(e.target.value)}
                placeholder="搜索买家 / 商品 / 消息…"
                className="h-8 pl-8 text-xs"
              />
            </div>
            <div className="flex items-center justify-between gap-2">
              <Select
                value={accountFilter}
                onValueChange={(val) => {
                  setAccountFilter(val)
                  setConvLimit(200)
                }}
              >
                <SelectTrigger className="h-8 text-xs flex-1 min-w-0">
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
              <label className="flex items-center gap-1.5 text-xs text-muted-foreground cursor-pointer shrink-0">
                <Switch checked={unreadOnly} onCheckedChange={setUnreadOnly} />
                未读
              </label>
            </div>
            <div className="grid grid-cols-3 gap-1 rounded-md bg-muted/60 p-0.5 text-[11px]">
              {(
                [
                  { value: 'all', label: '全部' },
                  { value: 'seller', label: '卖家客服' },
                  { value: 'buyer', label: '我买到的' },
                ] as const
              ).map((opt) => (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => setRoleFilter(opt.value)}
                  className={cn(
                    'rounded px-1.5 py-1 text-center font-medium transition-colors cursor-pointer',
                    roleFilter === opt.value
                      ? 'bg-background text-foreground shadow-xs'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>

          <ScrollArea className="flex-1 min-h-0 w-full">
            {conversationsQuery.isLoading ? (
              <div className="space-y-2 p-3">
                {Array.from({ length: 6 }).map((_, i) => (
                  <Skeleton key={i} className="h-16 w-full rounded-lg" />
                ))}
              </div>
            ) : filteredConversations.length === 0 ? (
              <div className="p-6 text-center text-xs text-muted-foreground">
                暂无匹配的客服会话
              </div>
            ) : (
              <div className="w-full min-w-0 divide-y">
                {filteredConversations.map((conv) => {
                  const isActive = activeConv?.key === conv.key
                  const convPause = getConvAiPauseInfo(conv)
                  return (
                    <button
                      key={conv.key}
                      type="button"
                      onClick={() => {
                        setSelectedKey(conv.key)
                        void handleMarkRead(conv)
                      }}
                      className={cn(
                        'flex w-full max-w-full min-w-0 overflow-hidden items-start gap-2.5 px-3 py-2.5 text-left transition-colors cursor-pointer',
                        isActive ? 'bg-primary/10' : 'hover:bg-muted/60'
                      )}
                    >
                      {conv.buyerAvatar && !brokenAvatars[conv.key] ? (
                        <img
                          src={buildChatMediaUrl(conv.buyerAvatar)}
                          alt={conv.buyerNick}
                          onError={() =>
                            setBrokenAvatars((prev) => ({ ...prev, [conv.key]: true }))
                          }
                          className="size-9 shrink-0 rounded-full object-cover bg-muted"
                        />
                      ) : (
                        <div className="flex size-9 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground">
                          <User className="size-4" />
                        </div>
                      )}
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex min-w-0 items-center justify-between gap-1">
                          <div className="flex min-w-0 items-center gap-1">
                            <span className="truncate text-xs font-semibold">
                              {conv.buyerNick}
                            </span>
                            {conv.role === 'buyer' && (
                              <Badge
                                variant="secondary"
                                className="h-4 shrink-0 px-1 text-[10px] font-normal"
                              >
                                我买到的
                              </Badge>
                            )}
                            {conv.role !== 'buyer' && convPause.isPaused && (
                              <Badge
                                variant="warning"
                                className="h-4 shrink-0 px-1 text-[10px] font-normal"
                              >
                                人工接管
                              </Badge>
                            )}
                          </div>
                          <span className="shrink-0 text-[10px] text-muted-foreground">
                            {formatRelativeTime(conv.lastMessageAt)}
                          </span>
                        </div>
                        {conv.itemTitle && (
                          <div className="truncate text-[11px] text-primary/80">
                            {conv.itemTitle}
                          </div>
                        )}
                        <div className="flex min-w-0 items-center justify-between gap-2">
                          <span className="truncate text-xs text-muted-foreground">
                            {conv.lastMessage || '（无文本消息）'}
                          </span>
                          {conv.unreadCount > 0 && (
                            <Badge
                              variant="destructive"
                              className="h-4 min-w-4 shrink-0 px-1 text-[10px]"
                            >
                              {conv.unreadCount}
                            </Badge>
                          )}
                        </div>
                      </div>
                    </button>
                  )
                })}
                {conversationsTotal > conversations.length && convLimit < 500 && (
                  <div className="p-2.5 text-center">
                    <Button
                      variant="outline"
                      size="sm"
                      className="h-7 w-full text-xs"
                      disabled={conversationsQuery.isFetching}
                      onClick={() =>
                        setConvLimit((prev) => Math.min(500, prev + 200))
                      }
                    >
                      {conversationsQuery.isFetching && (
                        <Loader2 className="size-3 animate-spin" />
                      )}
                      加载更多会话（已显示 {conversations.length} / {conversationsTotal}）
                    </Button>
                  </div>
                )}
              </div>
            )}
          </ScrollArea>
        </div>

        {/* CENTER PANE: Message Thread & Composer */}
        <div className="flex flex-col lg:col-span-6 lg:border-r min-h-0 min-w-0 overflow-hidden">
          {!activeConv ? (
            isResolvingUrlTarget ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6">
                <RefreshCw className="size-5 animate-spin text-muted-foreground" />
                <div className="text-xs text-muted-foreground">
                  正在定位买家会话…
                </div>
              </div>
            ) : (
              <div className="flex flex-1 items-center justify-center p-6">
                <EmptyState
                  icon={MessageCircle}
                  title="请选择一个买家会话"
                  description="从左侧列表选择会话即可查看聊天记录并快捷回复。"
                />
              </div>
            )
          ) : (
            <>
              {/* Thread Header */}
              <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5 min-w-0">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-2 min-w-0">
                    <span className="truncate text-sm font-semibold">
                      {activeConv.buyerNick}
                    </span>
                    <span className="shrink-0 font-mono text-[11px] text-muted-foreground">
                      {activeConv.buyerId}
                    </span>
                    {activeConv.role !== 'buyer' && (
                      activeAiPause.isPaused ? (
                        <Badge variant="warning" className="gap-1 text-[11px] shrink-0">
                          <Pause className="size-3" />
                          人工接管暂停中 · 剩余 {activeAiPause.remainingMinutes} 分钟
                        </Badge>
                      ) : (
                        <Badge variant="success" className="gap-1 text-[11px] shrink-0">
                          <Bot className="size-3" />
                          AI 托管中
                        </Badge>
                      )
                    )}
                  </div>
                  {activeConv.itemTitle && (
                    <div className="truncate text-xs text-muted-foreground">
                      咨询商品：{activeConv.itemTitle}
                    </div>
                  )}
                </div>
                <div className="flex flex-wrap items-center gap-1 shrink-0">
                  {activeConv.role !== 'buyer' && activeConv.localId !== null && (
                    <Button
                      variant={activeAiPause.isPaused ? 'default' : 'outline'}
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      disabled={togglingAiPause}
                      onClick={() => void handleToggleAiPause()}
                    >
                      {togglingAiPause ? (
                        <Loader2 className="size-3.5 animate-spin" />
                      ) : activeAiPause.isPaused ? (
                        <Play className="size-3.5" />
                      ) : (
                        <Pause className="size-3.5" />
                      )}
                      {activeAiPause.isPaused ? '恢复 AI 托管' : '暂停 AI'}
                    </Button>
                  )}
                  <Button
                    variant="ghost"
                    size="sm"
                    className="h-7 px-2 text-xs"
                    disabled={manualSyncing || messagesQuery.isFetching}
                    onClick={() => void handleRefreshThread()}
                  >
                    <RefreshCw
                      className={cn(
                        'size-3.5',
                        (manualSyncing || messagesQuery.isFetching) && 'animate-spin'
                      )}
                    />
                    刷新对话
                  </Button>
                  {activeConv.unreadCount > 0 && (
                    <Button
                      variant="ghost"
                      size="sm"
                      className="h-7 px-2 text-xs"
                      onClick={() => void handleMarkRead(activeConv)}
                    >
                      <CheckCheck className="size-3.5" />
                      标为已读
                    </Button>
                  )}
                </div>
              </div>

              {/* Scrollable Messages */}
              <ScrollArea className="flex-1 min-h-0 w-full">
                {messagesQuery.isLoading ? (
                  <div className="w-full min-w-0 space-y-3 p-4">
                    {Array.from({ length: 5 }).map((_, i) => (
                      <Skeleton key={i} className="h-12 w-2/3 rounded-lg" />
                    ))}
                  </div>
                ) : messages.length === 0 ? (
                  <div className="w-full min-w-0 p-4 py-12 text-center text-xs text-muted-foreground">
                    暂无历史消息，可点击右上角「全量历史同步」拉取。
                  </div>
                ) : (
                  <div className="w-full min-w-0 space-y-3 p-4">
                    {hasMore && nextBefore !== null && activeConv.localId !== null && (
                      <div className="flex justify-center pb-1">
                        <Button
                          variant="outline"
                          size="sm"
                          className="h-7 px-3 text-xs"
                          disabled={loadingOlder}
                          onClick={() => void handleLoadOlderMessages()}
                        >
                          {loadingOlder && (
                            <Loader2 className="size-3 animate-spin" />
                          )}
                          {loadingOlder ? '正在加载…' : '加载更早历史消息'}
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
                      const isOut = msg.direction === 'out'
                      const isSys = msg.direction === 'system' && !isAudioMsg
                      if (isSys) {
                        return (
                          <div
                            key={msg.key}
                            className="text-center text-[11px] text-muted-foreground"
                          >
                            <span className="rounded-full bg-muted px-2.5 py-0.5">
                              {msg.content}
                            </span>
                          </div>
                        )
                      }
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
                        msg.id !== null ? Boolean(transcribingIds[msg.id]) : false
                      const hasCardTitle = Boolean(msg.payload?.title)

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
                              'max-w-[82%] min-w-0 rounded-xl px-3.5 py-2 text-sm leading-relaxed whitespace-pre-wrap break-words [overflow-wrap:anywhere]',
                              isOut
                                ? 'bg-primary text-primary-foreground'
                                : 'bg-muted text-foreground'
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
                                      className="max-h-56 rounded-lg object-contain cursor-zoom-in bg-background/20"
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
                                          'rounded px-1.5 py-0.5 text-[11px] font-mono tabular-nums',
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
                                          'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] font-medium transition-colors cursor-pointer disabled:opacity-60',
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
                                        'rounded-md px-2.5 py-1.5 text-xs leading-relaxed',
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
                                className="max-h-56 rounded-lg"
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
                                      'mt-1 inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium cursor-pointer',
                                      isOut
                                        ? 'bg-primary-foreground/20 text-primary-foreground hover:bg-primary-foreground/30'
                                        : 'bg-sky-500/15 text-sky-700 dark:text-sky-300 hover:bg-sky-500/25'
                                    )}
                                  >
                                    <Package className="size-3" />
                                    查看关联订单
                                  </button>
                                )}
                              </div>
                            ) : (
                              msg.content
                            )}
                          </div>
                          <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
                            {msg.auto && (
                              <Badge variant="outline" className="h-4 px-1 text-[10px]">
                                自动回复
                              </Badge>
                            )}
                            {msg.orderNo && (
                              <button
                                type="button"
                                onClick={() => openOrderDetail(msg.orderNo!)}
                                className="inline-flex items-center gap-1 rounded bg-sky-500/15 px-1.5 py-0.5 text-[10px] font-medium text-sky-700 dark:text-sky-300 hover:underline cursor-pointer"
                              >
                                <Package className="size-2.5" />
                                订单 {msg.orderNo}
                              </button>
                            )}
                            <span>{formatDateTime(msg.createdAt)}</span>
                          </div>
                        </div>
                      )
                    })}
                    <div ref={threadEndRef} />
                  </div>
                )}
              </ScrollArea>

              {/* Composer */}
              <div className="border-t bg-muted/20 p-3 space-y-2">
                <Textarea
                  rows={2}
                  value={draftText}
                  onChange={(e) => setDraftText(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && !e.shiftKey) {
                      e.preventDefault()
                      void handleSendReply()
                    }
                  }}
                  placeholder="输入回复内容…（Enter 发送，Shift+Enter 换行）"
                  className="resize-none bg-background text-sm"
                />
                <div className="flex items-center justify-between gap-2">
                  <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer">
                    <Switch checked={dryRun} onCheckedChange={setDryRun} />
                    <span>试运行模式 (Dry-Run)</span>
                  </label>
                  <Button
                    size="sm"
                    disabled={sending || !draftText.trim()}
                    onClick={() => void handleSendReply()}
                  >
                    <Send className="size-3.5" />
                    {sending ? '发送中…' : dryRun ? '试运行校验' : '发送回复'}
                  </Button>
                </div>
              </div>
            </>
          )}
        </div>

        {/* RIGHT PANE: Buyer & Order Context */}
        <div className="hidden lg:flex lg:col-span-3 flex-col min-h-0 min-w-0 overflow-hidden">
          <div className="border-b px-3.5 py-2.5 text-xs font-semibold text-muted-foreground">
            买家与关联订单
          </div>
          <ScrollArea className="flex-1 min-h-0 w-full">
            {!activeConv ? (
              <div className="w-full min-w-0 p-3.5 py-8 text-center text-xs text-muted-foreground">
                选择会话查看上下文
              </div>
            ) : (
              <div className="w-full min-w-0 space-y-4 p-3.5">
                {/* Item Card */}
                {activeConv.itemTitle && (
                  <div className="rounded-lg border bg-muted/20 p-2.5 space-y-2">
                    <div className="flex items-center gap-1.5 text-[11px] font-semibold text-muted-foreground">
                      <ShoppingBag className="size-3.5" />
                      咨询商品
                    </div>
                    <div className="flex gap-2.5">
                      {activeConv.itemImage && (
                        <img
                          src={buildChatMediaUrl(activeConv.itemImage)}
                          alt={activeConv.itemTitle}
                          className="size-12 shrink-0 rounded-md object-cover bg-muted"
                        />
                      )}
                      <div className="min-w-0 flex-1 space-y-1">
                        <div className="line-clamp-2 text-xs font-medium">
                          {activeConv.itemTitle}
                        </div>
                        {activeConv.itemPrice !== null && (
                          <div className="text-xs font-bold text-primary tabular-nums">
                            {formatPrice(activeConv.itemPrice)}
                          </div>
                        )}
                      </div>
                    </div>
                  </div>
                )}

                <Separator />

                {/* Related Orders */}
                <div className="space-y-2">
                  <div className="flex items-center justify-between text-xs font-semibold text-muted-foreground">
                    <span>关联订单 ({relatedOrders.length})</span>
                  </div>
                  {relatedOrders.length === 0 ? (
                    <div className="rounded-lg border border-dashed py-6 text-center text-xs text-muted-foreground">
                      该买家暂无已同步订单
                    </div>
                  ) : (
                    relatedOrders.map((order) => (
                      <div
                        key={order.id}
                        className="rounded-lg border bg-card p-2.5 text-xs space-y-1.5"
                      >
                        <div className="flex items-center justify-between gap-1">
                          <span className="font-mono text-[11px] text-muted-foreground truncate">
                            {order.order_no}
                          </span>
                          <Badge
                            variant={getOrderStatusBadgeVariant(order.status)}
                            className="text-[10px]"
                          >
                            {formatOrderStatusLabel(order.status)}
                          </Badge>
                        </div>
                        <div className="line-clamp-1 font-medium">
                          {order.item_title}
                        </div>
                        {(order.sku_spec || order.quantity > 1) && (
                          <div className="flex flex-wrap items-center gap-1">
                            {order.sku_spec && (
                              <Badge variant="outline" className="text-[10px]">
                                {order.sku_spec}
                              </Badge>
                            )}
                            {order.quantity > 1 && (
                              <Badge variant="warning" className="font-mono text-[10px]">
                                × {order.quantity}
                              </Badge>
                            )}
                          </div>
                        )}
                        <div className="flex items-center justify-between pt-1">
                          <span className="font-semibold text-primary tabular-nums">
                            {formatPrice(order.amount_cny ?? order.amount)}
                          </span>
                          <Button
                            variant="ghost"
                            size="sm"
                            className="h-6 px-2 text-[11px]"
                            onClick={() => openOrderDetail(order.order_no)}
                          >
                            查看订单
                            <ExternalLink className="size-3" />
                          </Button>
                        </div>
                      </div>
                    ))
                  )}
                </div>
              </div>
            )}
          </ScrollArea>
        </div>
      </div>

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
