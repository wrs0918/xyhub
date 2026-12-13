import * as React from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

export interface RealtimeState {
  connected: boolean
  lastEventAt: number | null
  lastEventType: string | null
}

let sharedRealtimeConnected = false
const realtimeListeners = new Set<() => void>()

function setSharedRealtimeConnected(next: boolean): void {
  if (sharedRealtimeConnected === next) return
  sharedRealtimeConnected = next
  for (const listener of realtimeListeners) {
    listener()
  }
}

function subscribeRealtimeConnected(listener: () => void): () => void {
  realtimeListeners.add(listener)
  return () => {
    realtimeListeners.delete(listener)
  }
}

function getRealtimeConnectedSnapshot(): boolean {
  return sharedRealtimeConnected
}

/**
 * Lightweight hook allowing any page query to throttle redundant polling to 120s
 * while the primary `/api/events` SSE stream in `App` is connected.
 */
export function useRealtimeConnected(): boolean {
  return React.useSyncExternalStore(
    subscribeRealtimeConnected,
    getRealtimeConnectedSnapshot,
    () => false
  )
}

function safeParseJson(raw: string): Record<string, unknown> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

export function useRealtimeEvents(enabled: boolean): RealtimeState {
  const qc = useQueryClient()
  const [state, setState] = React.useState<RealtimeState>({
    connected: false,
    lastEventAt: null,
    lastEventType: null,
  })

  const recentToastRef = React.useRef<Map<string, number>>(new Map())

  const shouldToast = React.useCallback((key: string, cooldownMs = 6000) => {
    const now = Date.now()
    const prev = recentToastRef.current.get(key) ?? 0
    if (now - prev < cooldownMs) return false
    recentToastRef.current.set(key, now)
    // Trim old entries occasionally
    if (recentToastRef.current.size > 40) {
      for (const [k, t] of recentToastRef.current.entries()) {
        if (now - t > 60_000) recentToastRef.current.delete(k)
      }
    }
    return true
  }, [])

  React.useEffect(() => {
    setSharedRealtimeConnected(state.connected)
  }, [state.connected])

  React.useEffect(() => {
    return () => {
      setSharedRealtimeConnected(false)
    }
  }, [])

  React.useEffect(() => {
    if (!enabled || typeof EventSource === 'undefined') {
      setState({ connected: false, lastEventAt: null, lastEventType: null })
      return
    }

    let closed = false
    let source: EventSource | null = null
    let reconnectTimer: number | null = null
    let attempt = 0

    const markEvent = (type: string) => {
      setState({
        connected: true,
        lastEventAt: Date.now(),
        lastEventType: type,
      })
    }

    const connect = () => {
      if (closed) return
      try {
        source = new EventSource('/api/events', { withCredentials: true })
      } catch {
        scheduleReconnect()
        return
      }

      source.onopen = () => {
        attempt = 0
        setState((prev) => ({ ...prev, connected: true }))
      }

      source.onerror = () => {
        setState((prev) => ({ ...prev, connected: false }))
        if (source) {
          source.close()
          source = null
        }
        scheduleReconnect()
      }

      source.addEventListener('connected', () => {
        attempt = 0
        markEvent('connected')
      })

      source.addEventListener('order.updated', (ev) => {
        markEvent('order.updated')
        const data = safeParseJson((ev as MessageEvent).data)
        void qc.invalidateQueries({ queryKey: ['orders'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        void qc.invalidateQueries({ queryKey: ['analytics-profit'] })
        void qc.invalidateQueries({ queryKey: ['orders-refunding-preview'] })

        const status = String(data.status || data.order_status || '').toLowerCase()
        const orderNo = String(data.order_no || data.id || '')
        const title = String(data.item_title || data.title || '')
        const amount = data.amount_cny ?? data.amount
        const isPaid =
          status === 'paid' ||
          status === 'pending_ship' ||
          status === 'buyer_paid' ||
          status === 'wait_seller_send_goods' ||
          Boolean(data.newly_paid)

        if (isPaid && shouldToast(`order-paid-${orderNo || title}`)) {
          const priceStr = amount !== undefined && amount !== null ? ` ¥${amount}` : ''
          toast.success(`收到新付款订单${priceStr}`, {
            description: title || (orderNo ? `订单号 ${orderNo}` : '已自动进入履约队列'),
          })
        } else if (
          /refund|dispute|after_sale|退款|售后/i.test(status) &&
          shouldToast(`order-refund-${orderNo}`)
        ) {
          toast.warning('订单进入退款/售后状态', {
            description: title || (orderNo ? `订单号 ${orderNo}` : '请及时前往订单页核查'),
          })
        }
      })

      source.addEventListener('chat.message', () => {
        markEvent('chat.message')
        void qc.invalidateQueries({ queryKey: ['messages'] })
        void qc.invalidateQueries({ queryKey: ['chat-messages'] })
        void qc.invalidateQueries({ queryKey: ['conversations'] })
        void qc.invalidateQueries({ queryKey: ['chat-conversations'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
      })

      source.addEventListener('account.status', (ev) => {
        markEvent('account.status')
        const data = safeParseJson((ev as MessageEvent).data)
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })

        const nickname = String(data.nickname || data.account_id || '闲鱼账号')
        const cookieStatus = String(data.cookie_status || '').toLowerCase()
        const wsConnected = data.ws_connected
        const message = String(data.message || data.error || '')

        if (cookieStatus && cookieStatus !== 'valid' && cookieStatus !== 'ok') {
          if (shouldToast(`acc-offline-${nickname}-${cookieStatus}`, 15_000)) {
            toast.error(`账号「${nickname}」凭证异常 (${cookieStatus})`, {
              description: message || '请立即保活续期或扫码恢复在线状态',
            })
          }
        } else if (
          (cookieStatus === 'valid' || wsConnected === true) &&
          data.recovered &&
          shouldToast(`acc-recovered-${nickname}`, 10_000)
        ) {
          toast.success(`账号「${nickname}」已恢复在线`, {
            description: message || 'WebSocket 与凭证状态正常',
          })
        }
      })

      source.addEventListener('fulfillment.updated', (ev) => {
        markEvent('fulfillment.updated')
        const data = safeParseJson((ev as MessageEvent).data)
        void qc.invalidateQueries({ queryKey: ['orders'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
        void qc.invalidateQueries({ queryKey: ['inventory'] })
        void qc.invalidateQueries({ queryKey: ['products'] })
        void qc.invalidateQueries({ queryKey: ['analytics-profit'] })

        const fStatus = String(data.fulfillment_status || data.status || '').toLowerCase()
        const orderNo = String(data.order_no || data.order_id || '')
        if (fStatus === 'failed' && shouldToast(`fulfill-fail-${orderNo}`, 10_000)) {
          toast.error(`订单 ${orderNo || ''} 自动履约失败`, {
            description: String(data.error || data.message || '请前往订单页检查发货状态'),
          })
        }
      })

      source.addEventListener('keepalive.done', () => {
        markEvent('keepalive.done')
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
      })
    }

    const scheduleReconnect = () => {
      if (closed || reconnectTimer !== null) return
      const delay = Math.min(30_000, 1500 * Math.pow(1.6, attempt))
      attempt += 1
      reconnectTimer = window.setTimeout(() => {
        reconnectTimer = null
        connect()
      }, delay)
    }

    connect()

    return () => {
      closed = true
      if (reconnectTimer !== null) {
        window.clearTimeout(reconnectTimer)
        reconnectTimer = null
      }
      if (source) {
        source.close()
        source = null
      }
    }
  }, [enabled, qc, shouldToast])

  return state
}
