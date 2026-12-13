import * as React from 'react'
import { useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { apiClient } from '@/lib/api'

export const ONBOARDING_STORAGE_KEY = 'xyhub_onboarding_completed'
const ONBOARDING_SYNC_EVENT = 'xyhub-onboarding-change'

export interface OnboardingStepStatus {
  id: 'account' | 'delivery' | 'notify' | 'automation'
  num: string
  title: string
  shortLabel: string
  description: string
  done: boolean
  to: string
  ctaLabel: string
}

export interface UseOnboardingOptions {
  enabled?: boolean
  forceFetch?: boolean
}

export interface UseOnboardingResult {
  steps: OnboardingStepStatus[]
  step1Done: boolean
  step2Done: boolean
  step3Done: boolean
  step4Done: boolean
  completedCount: number
  remainingCount: number
  totalSteps: 4
  progressPct: number
  allStepsDone: boolean
  isLatched: boolean
  isCompleted: boolean
  isLoading: boolean
  accountsCount: number
  onlineAccountsCount: number
  productsCount: number
  activeProductsCount: number
  onlineItemsCount: number
  boundOnlineItemsCount: number
  unboundOnlineItemsCount: number
  notifyActiveCount: number
  notifyActiveChannels: string[]
  automationEnabled: boolean
  dismissOnboarding: () => void
  reopenOnboarding: () => void
}

function readOnboardingLatch(): boolean {
  if (typeof window === 'undefined') return false
  try {
    return window.localStorage.getItem(ONBOARDING_STORAGE_KEY) === '1'
  } catch {
    return false
  }
}

function writeOnboardingLatch(completed: boolean): void {
  if (typeof window === 'undefined') return
  try {
    if (completed) {
      window.localStorage.setItem(ONBOARDING_STORAGE_KEY, '1')
    } else {
      window.localStorage.removeItem(ONBOARDING_STORAGE_KEY)
    }
  } catch {
    // ignore private-browsing or quota errors
  }
  window.dispatchEvent(
    new CustomEvent<boolean>(ONBOARDING_SYNC_EVENT, { detail: completed })
  )
}

export function useOnboarding(options?: UseOnboardingOptions): UseOnboardingResult {
  const enabled = options?.enabled ?? true
  const forceFetch = options?.forceFetch ?? false
  const navigate = useNavigate()
  const [isLatched, setIsLatched] = React.useState<boolean>(() => readOnboardingLatch())

  React.useEffect(() => {
    setIsLatched(readOnboardingLatch())

    const onSync = (event: Event) => {
      const detail = (event as CustomEvent<boolean | undefined>).detail
      setIsLatched(typeof detail === 'boolean' ? detail : readOnboardingLatch())
    }

    const onStorage = (event: StorageEvent) => {
      if (event.key === null || event.key === ONBOARDING_STORAGE_KEY) {
        setIsLatched(event.newValue === '1')
      }
    }

    window.addEventListener(ONBOARDING_SYNC_EVENT, onSync)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(ONBOARDING_SYNC_EVENT, onSync)
      window.removeEventListener('storage', onStorage)
    }
  }, [])

  const shouldFetch = enabled && (forceFetch || !isLatched)

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: apiClient.listAccounts,
    enabled: shouldFetch,
    staleTime: 15_000,
  })

  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: apiClient.listProducts,
    enabled: shouldFetch,
    staleTime: 15_000,
  })

  const itemsQuery = useQuery({
    queryKey: ['items'],
    queryFn: () => apiClient.listItems(),
    enabled: shouldFetch,
    staleTime: 15_000,
  })

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
    enabled: shouldFetch,
    staleTime: 15_000,
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const items = itemsQuery.data ?? []
  const settings = settingsQuery.data

  const accountsCount = accounts.length
  const onlineAccountsCount = React.useMemo(
    () => accounts.filter((a) => a.enabled && a.ws_connected).length,
    [accounts]
  )

  const productsCount = products.length
  const activeProductsCount = React.useMemo(
    () => products.filter((p) => p.active !== false).length,
    [products]
  )

  const onlineItems = React.useMemo(
    () => items.filter((i) => i.status === 'online'),
    [items]
  )
  const onlineItemsCount = onlineItems.length
  const boundOnlineItemsCount = React.useMemo(
    () => onlineItems.filter((i) => Boolean(i.product_id)).length,
    [onlineItems]
  )
  const unboundOnlineItemsCount = Math.max(0, onlineItemsCount - boundOnlineItemsCount)

  const notifyActiveCount = settings?.notify_active_count ?? 0
  const notifyActiveChannels = settings?.notify_active_channels ?? []
  const notifyConfigured =
    notifyActiveCount > 0 ||
    Boolean(settings?.notify_webhook_url || settings?.notify_wecom_bot_id)
  const automationEnabled = settings?.automation_enabled === true

  // Step 1: 绑定闲鱼账号
  const step1Done = accountsCount > 0
  // Step 2: 配好自动发货规则并绑定在售宝贝
  const step2Done =
    activeProductsCount > 0 && (onlineItemsCount === 0 || boundOnlineItemsCount > 0)
  // Step 3: 开启至少 1 个手机通知渠道
  const step3Done = notifyConfigured
  // Step 4: 开启 24 小时自动发货总开关
  const step4Done = automationEnabled

  const allQueriesResolved =
    accountsQuery.isSuccess &&
    productsQuery.isSuccess &&
    itemsQuery.isSuccess &&
    settingsQuery.isSuccess

  const allStepsDone =
    allQueriesResolved && step1Done && step2Done && step3Done && step4Done

  // Auto-latch completion in localStorage once all 4 steps are completed
  React.useEffect(() => {
    if (allStepsDone && !isLatched) {
      setIsLatched(true)
      writeOnboardingLatch(true)
    }
  }, [allStepsDone, isLatched])

  const completedCount = [step1Done, step2Done, step3Done, step4Done].filter(Boolean).length
  const remainingCount = 4 - completedCount
  const progressPct = Math.round((completedCount / 4) * 100)

  const queriesInitialLoading =
    !enabled ||
    accountsQuery.isLoading ||
    productsQuery.isLoading ||
    itemsQuery.isLoading ||
    settingsQuery.isLoading

  // If already latched in localStorage (and not force-fetching), we immediately know onboarding is completed (zero sidebar flash)
  const isLoading = isLatched && !forceFetch ? false : queriesInitialLoading
  const isCompleted = isLatched || allStepsDone

  const steps = React.useMemo<OnboardingStepStatus[]>(
    () => [
      {
        id: 'account',
        num: '①',
        title: '绑定闲鱼账号',
        shortLabel: '扫码绑闲鱼号',
        description:
          accountsCount > 0
            ? `已绑定 ${accountsCount} 个闲鱼号（${onlineAccountsCount} 个在线）`
            : '用手机闲鱼 App 扫一扫二维码，10 秒连上店铺',
        done: step1Done,
        to: '/accounts',
        ctaLabel: step1Done ? '管理账号' : '立即扫码绑号',
      },
      {
        id: 'delivery',
        num: '②',
        title: '配好自动发货规则并绑定在售宝贝',
        shortLabel: '配自动发货并绑宝贝',
        description:
          activeProductsCount === 0
            ? '创建买家付款后自动发送的网盘链接、卡密或代发规则'
            : onlineItemsCount > 0 && boundOnlineItemsCount === 0
              ? `已有 ${activeProductsCount} 条规则，还需绑定到在售宝贝`
              : `已启用 ${activeProductsCount} 条规则 · 已绑 ${boundOnlineItemsCount}/${onlineItemsCount} 件在售宝贝`,
        done: step2Done,
        to:
          activeProductsCount > 0 && onlineItemsCount > 0 && boundOnlineItemsCount === 0
            ? '/items?unbound=1'
            : '/delivery/rules',
        ctaLabel:
          activeProductsCount === 0
            ? '去配发货规则'
            : onlineItemsCount > 0 && boundOnlineItemsCount === 0
              ? '去给宝贝绑发货'
              : '查看发货规则',
      },
      {
        id: 'notify',
        num: '③',
        title: '开启至少 1 个手机通知渠道',
        shortLabel: '开启手机通知',
        description: step3Done
          ? `已接通 ${notifyActiveCount > 0 ? `${notifyActiveCount} 个` : ''}手机提醒渠道`
          : '0 成本开启 QQ邮箱微信弹窗或苹果 Bark，掉线/出单秒提醒',
        done: step3Done,
        to: '/settings?tab=notify',
        ctaLabel: step3Done ? '测试手机通知' : '去开免费提醒',
      },
      {
        id: 'automation',
        num: '④',
        title: '开启 24 小时自动发货总开关',
        shortLabel: '开启自动发货总开关',
        description: step4Done
          ? '🟢 24 小时自动发货与防掉线值守运行中'
          : '打开总开关后，关掉电脑和浏览器也能 24 小时全自动卖货',
        done: step4Done,
        to: '/quickstart',
        ctaLabel: step4Done ? '已开启值守' : '一键开启总开关',
      },
    ],
    [
      accountsCount,
      onlineAccountsCount,
      step1Done,
      activeProductsCount,
      onlineItemsCount,
      boundOnlineItemsCount,
      step2Done,
      step3Done,
      notifyActiveCount,
      step4Done,
    ]
  )

  const dismissOnboarding = React.useCallback(() => {
    setIsLatched(true)
    writeOnboardingLatch(true)
  }, [])

  const reopenOnboarding = React.useCallback(() => {
    setIsLatched(false)
    writeOnboardingLatch(false)
    navigate('/quickstart')
  }, [navigate])

  return {
    steps,
    step1Done,
    step2Done,
    step3Done,
    step4Done,
    completedCount,
    remainingCount,
    totalSteps: 4,
    progressPct,
    allStepsDone,
    isLatched,
    isCompleted,
    isLoading,
    accountsCount,
    onlineAccountsCount,
    productsCount,
    activeProductsCount,
    onlineItemsCount,
    boundOnlineItemsCount,
    unboundOnlineItemsCount,
    notifyActiveCount,
    notifyActiveChannels,
    automationEnabled,
    dismissOnboarding,
    reopenOnboarding,
  }
}
