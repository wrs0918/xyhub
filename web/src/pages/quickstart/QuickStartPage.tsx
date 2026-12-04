import { useMemo } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  CheckCircle2,
  Circle,
  Globe,
  PackageCheck,
  RefreshCw,
  Rocket,
  Store,
  Truck,
  Zap,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import { PageHeader } from '@/components/common/PageHeader'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Progress } from '@/components/ui/progress'
import { Switch } from '@/components/ui/switch'

interface OnboardingStep {
  id: string
  stepNumber: number
  title: string
  description: string
  done: boolean
  summary: string
  ctaLabel: string
  to: string
  icon: typeof Store
}

export function QuickStartPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })
  const productsQuery = useQuery({
    queryKey: ['products'],
    queryFn: () => apiClient.listProducts(),
  })
  const listingsQuery = useQuery({
    queryKey: ['listings'],
    queryFn: () => apiClient.listListings(),
  })
  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: () => apiClient.getSettings(),
  })
  const channelsQuery = useQuery({
    queryKey: ['channels'],
    queryFn: () => apiClient.listChannels(),
    retry: 1,
  })

  const toggleAutomation = useMutation({
    mutationFn: (enabled: boolean) =>
      apiClient.patchSettings({ automation_enabled: enabled }),
    onSuccess: (updated) => {
      queryClient.setQueryData(['settings'], updated)
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success(updated.automation_enabled ? '已开启全局自动化引擎' : '已暂停全局自动化引擎')
    },
    onError: (err) => {
      toast.error(errorMessage(err, '切换自动化总开关失败'))
    },
  })

  const accounts = accountsQuery.data ?? []
  const products = productsQuery.data ?? []
  const listings = listingsQuery.data ?? []
  const settings = settingsQuery.data
  const channels = channelsQuery.data ?? []

  const onlineAccounts = accounts.filter((a) => a.enabled && a.ws_connected).length
  const automationEnabled = Boolean(settings?.automation_enabled)

  const steps: OnboardingStep[] = useMemo(
    () => [
      {
        id: 'account',
        stepNumber: 1,
        title: '连接闲鱼账号',
        description: '扫码登录或导入 Cookie，建立 WebSocket 在线心跳并同步历史商品与订单。',
        done: accounts.length > 0,
        summary:
          accounts.length > 0
            ? `已连接 ${accounts.length} 个账号（在线 ${onlineAccounts} 个）`
            : '尚未连接任何账号',
        ctaLabel: accounts.length > 0 ? '管理账号' : '去扫码连接',
        to: '/accounts',
        icon: Store,
      },
      {
        id: 'delivery',
        stepNumber: 2,
        title: '配置货源与发货规则',
        description: '接入上游供应商 API 或导入本地卡密库存，设置买家下单后的自动履约模板与倒挂熔断。',
        done: products.length > 0,
        summary:
          products.length > 0
            ? `已创建 ${products.length} 条发货规则`
            : '尚未创建发货规则或库存',
        ctaLabel: products.length > 0 ? '查看发货规则' : '配置货源与库存',
        to: '/delivery',
        icon: Truck,
      },
      {
        id: 'cards',
        stepNumber: 3,
        title: '创建商品卡片模板',
        description: '整理带 1:1 封面、合规扫描文案与比价建议的可复用商品卡片，随时一键克隆多号铺货。',
        done: listings.length > 0,
        summary:
          listings.length > 0
            ? `已有 ${listings.length} 个商品卡片/草稿`
            : '尚未创建商品卡片',
        ctaLabel: listings.length > 0 ? '管理商品卡片' : '创建商品卡片',
        to: '/cards',
        icon: PackageCheck,
      },
      {
        id: 'automation',
        stepNumber: 4,
        title: '开启自动化与全渠道中枢',
        description: '开启全局自动化引擎（自动发货 / 自动回复），并可接入 SellAuth、GGSel 或独立提卡页。',
        done: automationEnabled,
        summary: automationEnabled
          ? `全局自动化已开启 · 已配置 ${channels.length} 个扩展渠道`
          : '全局自动化尚未开启',
        ctaLabel: '配置多渠道',
        to: '/channels',
        icon: Globe,
      },
    ],
    [accounts.length, onlineAccounts, products.length, listings.length, automationEnabled, channels.length]
  )

  const completedCount = steps.filter((s) => s.done).length
  const progressPct = Math.round((completedCount / steps.length) * 100)
  const isFetching =
    accountsQuery.isFetching ||
    productsQuery.isFetching ||
    listingsQuery.isFetching ||
    settingsQuery.isFetching

  const handleRefresh = async () => {
    await Promise.all([
      accountsQuery.refetch(),
      productsQuery.refetch(),
      listingsQuery.refetch(),
      settingsQuery.refetch(),
      channelsQuery.refetch(),
    ])
    toast.success('初始化进度已刷新')
  }

  return (
    <div className="space-y-6">
      <PageHeader
        title="新手引导"
        description="按 4 个步骤完成 xyhub 首次配置，即可开启全自动闲鱼与多渠道履约"
        badge={
          <Badge variant={completedCount === steps.length ? 'success' : 'info'}>
            已完成 {completedCount} / {steps.length}
          </Badge>
        }
        actions={
          <>
            <Button
              variant="outline"
              size="sm"
              disabled={isFetching}
              onClick={() => void handleRefresh()}
            >
              <RefreshCw className={cn('size-4', isFetching && 'animate-spin')} />
              刷新状态
            </Button>
            <Button size="sm" onClick={() => navigate('/dashboard')}>
              进入今日待办
              <ArrowRight className="size-4" />
            </Button>
          </>
        }
      />

      {/* Overall Progress Card */}
      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div className="flex items-center gap-2.5">
              <div className="flex size-9 items-center justify-center rounded-lg bg-primary/12 text-primary">
                <Rocket className="size-4" />
              </div>
              <div>
                <CardTitle className="text-base">
                  {completedCount === steps.length
                    ? '恭喜！基础配置已全部就绪'
                    : `当前配置进度 ${progressPct}%`}
                </CardTitle>
                <CardDescription>
                  {completedCount === steps.length
                    ? '你的多渠道自动履约环境已就绪，可随时前往今日待办监控经营数据。'
                    : '完成下方剩余步骤，建议在正式放量前先使用试运行（Dry-Run）验证。'}
                </CardDescription>
              </div>
            </div>
            <div className="flex items-center gap-2.5 rounded-lg border bg-muted/40 px-3 py-2">
              <Zap
                className={cn(
                  'size-4',
                  automationEnabled ? 'text-emerald-500' : 'text-muted-foreground'
                )}
              />
              <span className="text-xs font-medium">全局自动化总开关</span>
              <Switch
                checked={automationEnabled}
                disabled={toggleAutomation.isPending}
                onCheckedChange={(checked) => toggleAutomation.mutate(checked)}
              />
            </div>
          </div>
        </CardHeader>
        <CardContent>
          <Progress value={progressPct} />
        </CardContent>
      </Card>

      {/* 4-Step Checklist */}
      <div className="grid gap-4 md:grid-cols-2">
        {steps.map((step) => {
          const Icon = step.icon
          return (
            <Card
              key={step.id}
              className={cn(
                'transition-colors',
                step.done ? 'border-emerald-500/30 bg-emerald-500/[0.02]' : 'hover:border-primary/40'
              )}
            >
              <CardHeader className="pb-3">
                <div className="flex items-start justify-between gap-3">
                  <div className="flex items-center gap-3">
                    <div
                      className={cn(
                        'flex size-10 shrink-0 items-center justify-center rounded-lg',
                        step.done
                          ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                          : 'bg-primary/12 text-primary'
                      )}
                    >
                      <Icon className="size-5" />
                    </div>
                    <div>
                      <div className="flex items-center gap-2">
                        <span className="text-xs font-semibold text-muted-foreground">
                          步骤 {step.stepNumber}
                        </span>
                        <Badge variant={step.done ? 'success' : 'secondary'}>
                          {step.done ? '已完成' : '待完成'}
                        </Badge>
                      </div>
                      <CardTitle className="mt-0.5 text-base">{step.title}</CardTitle>
                    </div>
                  </div>
                  {step.done ? (
                    <CheckCircle2 className="size-5 shrink-0 text-emerald-500" />
                  ) : (
                    <Circle className="size-5 shrink-0 text-muted-foreground/40" />
                  )}
                </div>
              </CardHeader>
              <CardContent className="space-y-4">
                <p className="text-sm leading-relaxed text-muted-foreground">
                  {step.description}
                </p>
                <div className="flex items-center justify-between gap-3 pt-1">
                  <span className="text-xs font-medium text-muted-foreground truncate">
                    {step.summary}
                  </span>
                  <Button
                    size="sm"
                    variant={step.done ? 'outline' : 'default'}
                    onClick={() => navigate(step.to)}
                  >
                    {step.ctaLabel}
                    <ArrowRight className="size-3.5" />
                  </Button>
                </div>
              </CardContent>
            </Card>
          )
        })}
      </div>
    </div>
  )
}
