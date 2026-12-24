import type { SectionSubNavItem } from '@/components/common/SectionSubNav'

export interface ItemWorkspaceNavCounts {
  itemsCount?: number
  unpolishedCount?: number
  candidateCount?: number
  templateCount?: number
}

/**
 * Shared sub-navigation configuration for the Item & Exposure workspace
 * (/items, /items?tab=exposure, /items?tab=autolist, and /cards) so all
 * four tabs remain consistently visible and accurately highlighted.
 */
export function buildItemWorkspaceNav({
  itemsCount = 0,
  unpolishedCount = 0,
  candidateCount = 0,
  templateCount = 0,
}: ItemWorkspaceNavCounts): SectionSubNavItem[] {
  return [
    {
      to: '/items',
      label: '在售商品',
      badge: itemsCount > 0 ? itemsCount : undefined,
    },
    {
      to: '/items?tab=exposure',
      label: '曝光擦亮',
      badge: unpolishedCount > 0 ? unpolishedCount : undefined,
    },
    {
      to: '/items?tab=autolist',
      label: '自动扩品',
      badge: candidateCount > 0 ? candidateCount : undefined,
    },
    {
      to: '/cards',
      label: '商品模板',
      badge: templateCount > 0 ? templateCount : undefined,
    },
    {
      to: '/items?tab=runs',
      label: '自动执行记录',
    },
  ]
}
