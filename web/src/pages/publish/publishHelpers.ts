import type { DeliveryMode } from '@/types/index'

export const COMPLIANCE_CATEGORY_META: Record<
  string,
  { label: string; variant: 'destructive' | 'warning' | 'info' | 'secondary' }
> = {
  redline: { label: '闲鱼违禁词', variant: 'destructive' },
  traffic_diversion: { label: '站外引流词', variant: 'destructive' },
  exaggeration: { label: '夸大敏感词', variant: 'warning' },
  ai_search_blocked: { label: '搜索屏蔽词', variant: 'info' },
}

export const DELIVERY_MODE_LABEL: Record<DeliveryMode | string, string> = {
  text: '固定内容',
  stock: '卡密库存',
  supplier: '货源代发',
  webhook: 'Webhook',
}

export const BEGINNER_DESC_TEMPLATE = `【发货方式】拍下付款后 24 小时系统全自动秒发，无需询问在线状态，直接拍下即可。
【商品说明】正版可用，附完整图文使用步骤，快速上手。
【售后保障】虚拟数字商品发货后不支持无理由退款；使用中遇到问题可随时留言处理。`

export function runeLength(str: string): number {
  return Array.from(str).length
}

export function getCategoryMeta(cat: string) {
  const key = cat.toLowerCase()
  return (
    COMPLIANCE_CATEGORY_META[key] ?? {
      label: cat || '敏感词提醒',
      variant: 'warning' as const,
    }
  )
}

export function getEvidenceMeta(source?: string): {
  label: string
  variant: 'destructive' | 'warning' | 'info' | 'secondary'
} {
  switch ((source || '').toLowerCase()) {
    case 'official_rule':
      return { label: '官方红线', variant: 'destructive' }
    case 'search_verified':
      return { label: '搜索屏蔽', variant: 'info' }
    case 'audit_learned':
      return { label: '易卡审词', variant: 'warning' }
    default:
      return { label: '自定义', variant: 'secondary' }
  }
}
