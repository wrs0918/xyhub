import { lazy, Suspense, useEffect, useMemo, useRef, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  ArrowLeft,
  Bot,
  CheckCheck,
  Eye,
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
  parseApiDate,
} from '@/lib/utils'
import type { ChatMessagePayload, ChatMessageRecord, OrderRecord } from '@/types/index'
import { useActionLock } from '@/hooks/useActionLock'
import { useRealtimeConnected } from '@/hooks/useRealtimeEvents'
import { CopyableText } from '@/components/common/CopyableText'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatusBadge } from '@/components/common/StatusBadge'
import { getOrderStatusToneMeta } from '@/lib/status-tokens'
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
import { Skeleton } from '@/components/ui/skeleton'
import { AutoReplyPage } from './AutoReplyPage'
import type { OpenChatTarget } from '../orders/orderHelpers'

const OrderDrawer = lazy(() =>
  import('../orders/OrderDrawer').then((m) => ({ default: m.OrderDrawer }))
)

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

const QUICK_REPLIES = [
  {
    label: '有货秒发',
    text: '您好，在售商品均有现货，拍下付款后系统会自动发出。',
  },
  {
    label: '查收记录',
    text: '您好，发货内容已自动发送到当前聊天窗口，请向上翻阅查收。',
  },
  {
    label: '一口价说明',
    text: '您好，店内商品均为实价微利销售，暂不支持议价，直接拍下即可自动发货。',
  },
  {
    label: '售后说明',
    text: '您好，如使用中遇到任何问题请直接留言并附上截图，看到后会第一时间协助处理。',
  },
  {
    label: '提醒收货',
    text: '您好，如商品使用正常，麻烦抽空确认收货，感谢支持。',
  },
] as const

function parseTimestampMs(raw: string): number {
  if (!raw) return Number.NaN
  const normalized = raw.includes('T') ? raw : raw.replace(' ', 'T')
  return Date.parse(normalized)
}

function payloadRichness(msg: NormalizedMessage): number {
  let score = msg.orderNo ? 1 : 0
  if (!msg.payload) return score
  if (msg.payload.recalled === true) score += 3
  if (msg.payload.peer_read === true) score += 2
  else if (typeof msg.payload.peer_read === 'boolean') score += 1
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
        <div
          className={cn(
            'flex min-h-0 min-w-0 flex-col overflow-hidden md:col-span-5 md:border-r md:border-border lg:col-span-3',
            mobileShowThread ? 'hidden md:flex' : 'flex'
          )}
        >
          <div className="space-y-2 border-b border-border p-2.5">
            <div className="relative">
              <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                aria-label="搜索买家、商品或聊天内容"
                autoComplete="off"
                value={searchText}
                onChange={(e) => setSearchText(e.target.value)}
                placeholder="搜索买家、商品或内容…"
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
                <SelectTrigger
                  aria-label="按闲鱼账号筛选会话"
                  className="h-8 min-w-0 flex-1 text-xs"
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
              <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground cursor-pointer">
                <Switch
                  checked={unreadOnly}
                  onCheckedChange={setUnreadOnly}
                  aria-label="仅看未读会话"
                />
                仅未读
              </label>
            </div>

            <div className="grid grid-cols-3 gap-1 rounded-md bg-muted/55 p-0.5 text-[11px]">
              {(
                [
                  { value: 'all', label: '全部' },
                  { value: 'seller', label: '买家咨询' },
                  { value: 'buyer', label: '我的买单' },
                ] as const
              ).map((opt) => (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => setRoleFilter(opt.value)}
                  className={cn(
                    'h-7 rounded-[5px] px-1.5 text-center font-medium transition-colors cursor-pointer',
                    roleFilter === opt.value
                      ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                      : 'text-muted-foreground hover:text-foreground'
                  )}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>

          <ScrollArea className="min-h-0 w-full flex-1">
            {conversationsQuery.isLoading ? (
              <div className="space-y-2 p-2.5">
                {Array.from({ length: 7 }).map((_, i) => (
                  <Skeleton key={i} className="h-14 w-full rounded-md" />
                ))}
              </div>
            ) : filteredConversations.length === 0 ? (
              <div className="p-6 text-center text-xs text-muted-foreground">
                暂无匹配的会话
              </div>
            ) : (
              <div className="w-full min-w-0 divide-y divide-border/70">
                {filteredConversations.map((conv) => {
                  const isActive = activeConv?.key === conv.key
                  const convPause = getConvAiPauseInfo(conv)
                  return (
                    <button
                      key={conv.key}
                      type="button"
                      onClick={() => {
                        setSelectedKey(conv.key)
                        setMobileShowThread(true)
                        void handleMarkRead(conv)
                      }}
                      className={cn(
                        'flex min-h-[60px] w-full max-w-full min-w-0 items-start gap-2.5 overflow-hidden border-l-2 px-3 py-2.5 text-left transition-colors cursor-pointer',
                        isActive
                          ? 'border-l-primary bg-primary/[0.07] dark:border-l-blue-400 dark:bg-primary/15'
                          : 'border-l-transparent hover:bg-muted/45'
                      )}
                    >
                      {conv.buyerAvatar && !brokenAvatars[conv.key] ? (
                        <img
                          src={buildChatMediaUrl(conv.buyerAvatar)}
                          alt={conv.buyerNick}
                          onError={() =>
                            setBrokenAvatars((prev) => ({ ...prev, [conv.key]: true }))
                          }
                          className="size-8 shrink-0 rounded-full bg-muted object-cover"
                        />
                      ) : (
                        <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground">
                          <User className="size-3.5" />
                        </div>
                      )}
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="flex min-w-0 items-center justify-between gap-1">
                          <div className="flex min-w-0 items-center gap-1">
                            <span className="truncate text-xs font-medium text-foreground">
                              {conv.buyerNick}
                            </span>
                            {conv.role === 'buyer' && (
                              <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                                买单
                              </span>
                            )}
                            {isConvAiActive(conv) && convPause.isPaused && (
                              <span className="shrink-0 rounded bg-amber-500/14 px-1 py-0.5 text-[10px] text-amber-800 dark:text-amber-300">
                                人工
                              </span>
                            )}
                          </div>
                          <RelativeTimeTicker
                            value={conv.lastMessageAt}
                            className="shrink-0 text-[10px] text-muted-foreground tabular-nums"
                          />
                        </div>
                        {conv.itemTitle && (
                          <div className="truncate text-[11px] text-muted-foreground">
                            {conv.itemTitle}
                          </div>
                        )}
                        <div className="flex min-w-0 items-center justify-between gap-2">
                          <span className="truncate text-xs text-muted-foreground">
                            {conv.lastMessage || '（无文本内容）'}
                          </span>
                          {conv.unreadCount > 0 && (
                            <Badge
                              variant="destructive"
                              className="h-4 min-w-4 shrink-0 px-1 text-[10px] tabular-nums"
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
                  <div className="p-2 text-center">
                    <Button
                      type="button"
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
                      加载更多（{conversations.length} / {conversationsTotal}）
                    </Button>
                  </div>
                )}
              </div>
            )}
          </ScrollArea>
        </div>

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

                {/* Quick Reply Chips on < lg (where right pane is hidden) */}
                <div className="flex flex-wrap items-center gap-1.5 lg:hidden">
                  {QUICK_REPLIES.slice(0, 4).map((qr) => (
                    <button
                      key={qr.label}
                      type="button"
                      onClick={() => handleApplyQuickReply(qr.text)}
                      className="h-6 rounded border border-border bg-background px-2 text-[11px] text-muted-foreground transition-colors hover:text-foreground cursor-pointer"
                    >
                      {qr.label}
                    </button>
                  ))}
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
        <div className="hidden min-h-0 min-w-0 flex-col overflow-hidden lg:col-span-3 lg:flex">
          <div className="border-b border-border px-3.5 py-2.5 text-xs font-semibold text-foreground">
            买家订单与快捷话术
          </div>
          <ScrollArea className="min-h-0 w-full flex-1">
            {!activeConv ? (
              <div className="w-full min-w-0 p-4 py-8 text-center text-xs text-muted-foreground">
                选择会话后查看关联订单与快捷话术
              </div>
            ) : (
              <div className="w-full min-w-0 space-y-4 p-3.5">
                {/* Item Context */}
                {activeConv.itemTitle && (
                  <div className="space-y-1.5 rounded-md border border-border bg-muted/20 p-2.5">
                    <div className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                      <ShoppingBag className="size-3" />
                      咨询商品
                    </div>
                    <div className="flex gap-2.5">
                      {activeConv.itemImage && (
                        <img
                          src={buildChatMediaUrl(activeConv.itemImage)}
                          alt={activeConv.itemTitle}
                          className="size-11 shrink-0 rounded bg-muted object-cover"
                        />
                      )}
                      <div className="min-w-0 flex-1 space-y-0.5">
                        <div className="line-clamp-2 text-xs font-medium text-foreground">
                          {activeConv.itemTitle}
                        </div>
                        {activeConv.itemPrice !== null && (
                          <div className="text-xs font-semibold text-foreground tabular-nums">
                            {formatPrice(activeConv.itemPrice)}
                          </div>
                        )}
                      </div>
                    </div>
                  </div>
                )}

                {/* Buyer Related Orders */}
                <div className="space-y-2">
                  <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                    <span>关联订单 ({relatedOrders.length})</span>
                  </div>
                  {relatedOrders.length === 0 ? (
                    <div className="rounded-md border border-dashed border-border py-4 text-center text-xs text-muted-foreground">
                      该买家暂无订单
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {relatedOrders.map((order) => {
                        const ordTone = getOrderStatusToneMeta(order)
                        return (
                          <div
                            key={order.id}
                            className="space-y-1.5 rounded-md border border-border bg-card p-2.5 text-xs"
                          >
                            <div className="flex items-center justify-between gap-1">
                              <CopyableText
                                value={order.order_no}
                                label="订单号"
                                truncateMaxWidth="max-w-[124px]"
                                className="text-muted-foreground"
                              />
                              <StatusBadge
                                tone={ordTone.tone}
                                label={ordTone.shortLabel}
                                dot={ordTone.dot}
                                className="px-1.5 py-0 text-[10px]"
                              />
                            </div>
                            <div className="line-clamp-1 font-medium text-foreground">
                              {order.item_title}
                            </div>
                            {(order.sku_spec || order.quantity > 1) && (
                              <div className="flex flex-wrap items-center gap-1 text-[10px]">
                                {order.sku_spec && (
                                  <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground">
                                    {order.sku_spec}
                                  </span>
                                )}
                                {order.quantity > 1 && (
                                  <span className="rounded bg-amber-500/14 px-1.5 py-0.5 font-mono font-medium text-amber-800 dark:text-amber-300 tabular-nums">
                                    × {order.quantity}
                                  </span>
                                )}
                              </div>
                            )}
                            <div className="flex items-center justify-between pt-0.5">
                              <span className="font-semibold text-foreground tabular-nums">
                                {formatPrice(order.amount_cny ?? order.amount)}
                              </span>
                              <Button
                                type="button"
                                variant="ghost"
                                size="sm"
                                className="h-6 px-2 text-[11px] text-muted-foreground hover:text-foreground"
                                onClick={() => setDrawerOrderSnapshot(order)}
                              >
                                详情
                                <Eye className="size-3" />
                              </Button>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>

                {/* Quick Replies Panel */}
                <div className="space-y-2 border-t border-border pt-3">
                  <div className="text-xs font-medium text-muted-foreground">
                    快捷话术
                  </div>
                  <div className="space-y-1.5">
                    {QUICK_REPLIES.map((qr) => (
                      <button
                        key={qr.label}
                        type="button"
                        onClick={() => handleApplyQuickReply(qr.text)}
                        className="flex w-full flex-col gap-0.5 rounded-md border border-border bg-muted/20 px-2.5 py-2 text-left transition-colors hover:bg-accent/50 cursor-pointer"
                      >
                        <span className="text-xs font-medium text-foreground">
                          {qr.label}
                        </span>
                        <span className="line-clamp-2 text-[11px] leading-snug text-muted-foreground">
                          {qr.text}
                        </span>
                      </button>
                    ))}
                  </div>
                </div>
              </div>
            )}
          </ScrollArea>
        </div>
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
