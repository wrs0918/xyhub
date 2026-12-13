import { api, apiClient, buildQuery } from '@/lib/api'
import type { ChatMessagePayload, ChatMessageRecord } from '@/types/index'

export interface NormalizedConversation {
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

export interface NormalizedMessage {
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

export interface ConversationsPage {
  items: NormalizedConversation[]
  total: number
}

export interface ConversationMessagesPage {
  items: NormalizedMessage[]
  hasMore: boolean
  nextBefore: number | null
}

export const QUICK_REPLIES = [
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

export function parseTimestampMs(raw: string): number {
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

export function isLikelyAudioUrl(raw?: string): boolean {
  return Boolean(raw && AUDIO_EXT_RE.test(raw.trim()))
}

function getMediaUrlFingerprint(msg: NormalizedMessage): string {
  const u = msg.payload?.audio_url || msg.payload?.urls?.[0] || ''
  return u.trim()
}

export function dedupMessages(list: NormalizedMessage[]): NormalizedMessage[] {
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

export async function fetchConversations(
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

export async function fetchConversationMessages(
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
