import { clsx, type ClassValue } from 'clsx'
import { twMerge } from 'tailwind-merge'

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

export function formatCurrency(value: number | null | undefined, currency = 'CNY'): string {
  if (value === null || value === undefined || Number.isNaN(Number(value))) {
    return '—'
  }
  const num = Number(value)
  const symbol = currency === 'USD' ? '$' : currency === 'EUR' ? '€' : '¥'
  const sign = num < 0 ? '-' : ''
  const abs = Math.abs(num)
  return `${sign}${symbol}${abs.toFixed(abs % 1 === 0 ? 0 : 2)}`
}

export function formatPrice(value: number | null | undefined): string {
  return formatCurrency(value, 'CNY')
}

export function formatPercent(value: number | null | undefined, digits = 1): string {
  if (value === null || value === undefined || Number.isNaN(Number(value))) {
    return '—'
  }
  return `${Number(value).toFixed(digits)}%`
}

const EXPLICIT_TZ_RE = /(?:[Zz]|[+-]\d{2}:?\d{2})$/
const ISO_TIME_PART_RE = /T\d{2}:\d{2}/

export function parseApiDate(iso: string | null | undefined): Date | null {
  if (!iso) return null
  const raw = String(iso).trim()
  if (!raw) return null

  let normalized = raw.includes('T') ? raw : raw.replace(/^(\d{4}-\d{2}-\d{2})\s+/, '$1T')
  normalized = normalized.replace(/(\.\d{3})\d+/, '$1')

  if (ISO_TIME_PART_RE.test(normalized) && !EXPLICIT_TZ_RE.test(normalized)) {
    normalized = `${normalized}Z`
  }

  const date = new Date(normalized)
  return Number.isNaN(date.getTime()) ? null : date
}

export function parseApiTimestampMs(iso: string | null | undefined): number {
  const date = parseApiDate(iso)
  return date ? date.getTime() : 0
}

export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return '—'
  const date = parseApiDate(iso)
  if (!date) return iso
  try {
    return date.toLocaleString('zh-CN', {
      timeZone: 'Asia/Shanghai',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
  } catch {
    return date.toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    })
  }
}

export function formatShortDate(iso: string | null | undefined): string {
  if (!iso) return '—'
  const date = parseApiDate(iso)
  if (!date) return iso
  try {
    return date.toLocaleString('zh-CN', {
      timeZone: 'Asia/Shanghai',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
    })
  } catch {
    return date.toLocaleDateString('zh-CN')
  }
}

export function formatRelativeTime(iso: string | null | undefined): string {
  const date = parseApiDate(iso)
  if (!date) return '—'
  const diffSec = Math.floor((Date.now() - date.getTime()) / 1000)
  if (diffSec < 60) return '刚刚'
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`
  if (diffSec < 86400) return `${Math.floor(diffSec / 3600)} 小时前`
  if (diffSec < 86400 * 7) return `${Math.floor(diffSec / 86400)} 天前`
  return formatShortDate(iso)
}

export function resolveMediaUrl(urlOrPath: string | null | undefined): string {
  if (!urlOrPath) return ''
  if (
    urlOrPath.startsWith('data:') ||
    urlOrPath.startsWith('http://') ||
    urlOrPath.startsWith('https://')
  ) {
    return urlOrPath
  }
  if (urlOrPath.startsWith('//')) {
    return `https:${urlOrPath}`
  }
  const uploadsIdx = urlOrPath.lastIndexOf('/uploads/')
  if (uploadsIdx >= 0) {
    return urlOrPath.slice(uploadsIdx)
  }
  if (urlOrPath.startsWith('listing_images/') || urlOrPath.startsWith('/listing_images/')) {
    return `/${urlOrPath.replace(/^\/+/, '')}`
  }
  if (urlOrPath.startsWith('/')) {
    return urlOrPath
  }
  return `/uploads/${urlOrPath.replace(/^uploads\//, '')}`
}

export async function copyToClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    const textarea = document.createElement('textarea')
    textarea.value = text
    textarea.style.position = 'fixed'
    textarea.style.opacity = '0'
    document.body.appendChild(textarea)
    textarea.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(textarea)
    return ok
  }
}

export function errorMessage(err: unknown, fallback = '操作失败'): string {
  if (err instanceof Error && err.message) return err.message
  if (typeof err === 'string' && err.trim()) return err
  return fallback
}

export type ChannelBadgeVariant = 'default' | 'info' | 'success' | 'warning' | 'secondary'
export type ChannelBadgeTone = 'success' | 'warning' | 'danger' | 'neutral'

const CHANNEL_META_MAP: Record<
  string,
  { label: string; variant: ChannelBadgeVariant; tone: ChannelBadgeTone }
> = {
  xianyu: { label: '闲鱼', variant: 'secondary', tone: 'neutral' },
  ggsel: { label: 'GGSel', variant: 'secondary', tone: 'neutral' },
  digiseller: { label: 'GGSel', variant: 'secondary', tone: 'neutral' },
  sellauth: { label: 'SellAuth', variant: 'secondary', tone: 'neutral' },
  redeem: { label: '提卡页', variant: 'secondary', tone: 'neutral' },
  inbound: { label: 'Webhook', variant: 'secondary', tone: 'neutral' },
  webhook: { label: 'Webhook', variant: 'secondary', tone: 'neutral' },
}

export function getChannelMeta(
  code: string | null | undefined,
  fallbackLabel?: string
): { label: string; variant: ChannelBadgeVariant; tone: ChannelBadgeTone } {
  const key = (code || 'xianyu').toLowerCase()
  const found = CHANNEL_META_MAP[key]
  if (found) {
    return fallbackLabel ? { ...found, label: fallbackLabel } : found
  }
  return { label: fallbackLabel || code || '闲鱼', variant: 'secondary', tone: 'neutral' }
}
