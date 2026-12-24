import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Check,
  Clock,
  Eye,
  Heart,
  Loader2,
  RefreshCw,
  ShoppingBag,
  Sparkles,
  TrendingDown,
} from 'lucide-react'
import { toast } from 'sonner'
import { EmptyState } from '@/components/common/EmptyState'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { StatCard, type StatCardProps } from '@/components/common/StatCard'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { getExposureDiagnosisToneMeta } from '@/lib/status-tokens'
import { cn, errorMessage, formatPercent, formatPrice } from '@/lib/utils'
import type { ExposureItemInsight } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { ZombieRelistDialog } from './ZombieRelistDialog'

const GOLDEN_HOURS = [
  { hour: 8, clock: '08:00' },
  { hour: 9, clock: '09:00' },
  { hour: 12, clock: '12:00' },
  { hour: 13, clock: '13:00' },
  { hour: 18, clock: '18:00' },
  { hour: 20, clock: '20:00' },
  { hour: 21, clock: '21:00' },
]

const RECOMMENDED_HOURS = [9, 13, 20]

function parseHours(raw?: string): number[] {
  if (!raw) return []
  return Array.from(
    new Set(
      raw
        .split(/[,，\s]+/)
        .map((s) => Number(s.trim()))
        .filter((n) => Number.isInteger(n) && n >= 0 && n <= 23)
    )
  ).sort((a, b) => a - b)
}

function formatHourClock(hour: number): string {
  return `${String(hour).padStart(2, '0')}:00`
}

export interface ExposurePanelProps {
  accountId?: number
  accountNameMap?: Map<number, string>
}

export function ExposurePanel({ accountId, accountNameMap }: ExposurePanelProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [diagFilter, setDiagFilter] = React.useState<
    'all' | 'exposure_drop' | 'hot' | 'low_conversion' | 'zombie'
  >('all')
  const [unpolishedOnly, setUnpolishedOnly] = React.useState(false)
  const [selectedHours, setSelectedHours] = React.useState<number[]>(RECOMMENDED_HOURS)
  const [polishingItemId, setPolishingItemId] = React.useState<string | null>(null)
  const [relistItem, setRelistItem] = React.useState<ExposureItemInsight | null>(null)

  const insightsQuery = useQuery({
    queryKey: ['exposure-insights', accountId ?? 'all'],
    queryFn: () => apiClient.getExposureInsights(accountId),
  })

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
  })

  React.useEffect(() => {
    const raw = insightsQuery.data?.summary?.polish_hours ?? settingsQuery.data?.polish_hours
    if (raw !== undefined) {
      const parsed = parseHours(raw)
      if (parsed.length > 0) setSelectedHours(parsed)
    } else if (settingsQuery.data?.polish_hour !== undefined) {
      setSelectedHours([settingsQuery.data.polish_hour])
    }
  }, [
    insightsQuery.data?.summary?.polish_hours,
    settingsQuery.data?.polish_hours,
    settingsQuery.data?.polish_hour,
  ])

  const saveHoursMutation = useMutation({
    mutationFn: (hours: number[]) => {
      const sorted = [...hours].sort((a, b) => a - b)
      return apiClient.patchSettings({
        polish_hours: sorted.join(','),
        ...(sorted[0] !== undefined ? { polish_hour: sorted[0] } : {}),
      })
    },
    onSuccess: (_, hours) => {
      toast.success(
        hours.length > 0
          ? `自动擦亮时段已更新：${hours.map(formatHourClock).join(' / ')}`
          : '已暂停每日自动擦亮'
      )
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存自动擦亮时段失败')),
  })

  const toggleGrowthMutation = useMutation({
    mutationFn: (enabled: boolean) =>
      apiClient.patchSettings({ growth_autopilot_enabled: enabled }),
    onSuccess: (_, enabled) => {
      toast.success(enabled ? '已开启数据驱动优化实验' : '已暂停数据驱动优化实验')
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换数据驱动优化实验失败')),
  })

  const toggleZombieRelistMutation = useMutation({
    mutationFn: (enabled: boolean) =>
      apiClient.patchSettings({ auto_zombie_relist_enabled: enabled }),
    onSuccess: (_, enabled) => {
      toast.success(enabled ? '已开启 7 天零曝光自动重发' : '已关闭 7 天零曝光自动重发')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换 7 天零曝光自动重发失败')),
  })

  const batchPolishMutation = useMutation({
    mutationFn: (itemIds?: string[]) =>
      apiClient.polishExposureBatch(itemIds && itemIds.length > 0 ? { item_ids: itemIds } : {}),
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
      void qc.invalidateQueries({ queryKey: ['items'] })
      if (res.polished > 0 && res.failed === 0) {
        toast.success(`已擦亮 ${res.polished} 件在售商品`)
      } else if (res.polished > 0) {
        const titleMap = new Map(
          (insightsQuery.data?.items ?? []).map((it) => [it.item_id, it.title])
        )
        const failDesc = (res.results ?? [])
          .filter((r) => !r.success)
          .slice(0, 3)
          .map((r) => {
            const label = titleMap.get(r.item_id)?.slice(0, 18) || r.item_id
            return `「${label}」：${r.message || '擦亮失败'}`
          })
          .join('；')
        toast.warning(`擦亮完成：成功 ${res.polished} 件，失败 ${res.failed} 件`, {
          description: failDesc || undefined,
        })
      } else if (res.failed > 0) {
        const titleMap = new Map(
          (insightsQuery.data?.items ?? []).map((it) => [it.item_id, it.title])
        )
        const failDesc = (res.results ?? [])
          .filter((r) => !r.success)
          .slice(0, 3)
          .map((r) => {
            const label = titleMap.get(r.item_id)?.slice(0, 18) || r.item_id
            return `「${label}」：${r.message || '擦亮失败'}`
          })
          .join('；')
        toast.error(`擦亮失败 ${res.failed} 件`, {
          description: failDesc || '请检查商品状态或稍后重试',
        })
      } else {
        toast.info('今日在售商品均已擦亮')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '一键擦亮失败')),
  })

  const handleToggleHour = (hour: number) => {
    if (saveHoursMutation.isPending || isLocked('polish:schedule')) return
    const next = selectedHours.includes(hour)
      ? selectedHours.filter((h) => h !== hour)
      : [...selectedHours, hour].sort((a, b) => a - b)
    setSelectedHours(next)
    void runLocked('polish:schedule', () => saveHoursMutation.mutateAsync(next))
  }

  const handleResetRecommendedHours = () => {
    if (saveHoursMutation.isPending || isLocked('polish:schedule')) return
    setSelectedHours(RECOMMENDED_HOURS)
    void runLocked('polish:schedule', () => saveHoursMutation.mutateAsync(RECOMMENDED_HOURS))
  }

  const handleBatchPolish = () => {
    if (batchPolishMutation.isPending || isLocked('polish:batch')) return
    void runLocked('polish:batch', () => batchPolishMutation.mutateAsync(undefined))
  }

  const handlePolishSingle = async (item: ExposureItemInsight) => {
    if (
      polishingItemId === item.item_id ||
      isLocked(`polish:${item.item_id}`) ||
      isLocked('polish:batch')
    ) {
      return
    }
    await runLocked(`polish:${item.item_id}`, async () => {
      setPolishingItemId(item.item_id)
      try {
        const res = await apiClient.polishItem(item.item_id, item.account_id)
        toast.success(res.message || `已擦亮「${item.title.slice(0, 18)}」`)
        void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
        void qc.invalidateQueries({ queryKey: ['items'] })
      } catch (err) {
        toast.error(errorMessage(err, '擦亮失败'))
      } finally {
        setPolishingItemId(null)
      }
    })
  }

  const data = insightsQuery.data
  const summary = data?.summary
  const items = data?.items ?? []

  const filteredItems = React.useMemo(() => {
    return items.filter((item) => {
      if (diagFilter !== 'all' && item.diagnosis !== diagFilter) return false
      if (unpolishedOnly && !item.can_polish_now) return false
      return true
    })
  }, [items, diagFilter, unpolishedOnly])

  const counts = React.useMemo(() => {
    const c = { all: items.length, exposure_drop: 0, hot: 0, low_conversion: 0, zombie: 0 }
    for (const item of items) {
      if (item.diagnosis === 'exposure_drop') c.exposure_drop += 1
      else if (item.diagnosis === 'hot') c.hot += 1
      else if (item.diagnosis === 'low_conversion') c.low_conversion += 1
      else if (item.diagnosis === 'zombie') c.zombie += 1
    }
    return c
  }, [items])

  const isRecommendedSchedule =
    selectedHours.length === 3 &&
    selectedHours[0] === 9 &&
    selectedHours[1] === 13 &&
    selectedHours[2] === 20

  if (insightsQuery.isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-14 w-full rounded-lg" />
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          {Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-24 rounded-lg" />
          ))}
        </div>
        <Skeleton className="h-64 w-full rounded-lg" />
      </div>
    )
  }

  const totalOnline = summary?.total_online ?? items.length
  const unpolishedCount = summary?.unpolished_online ?? 0
  const polishedToday = summary?.polished_today ?? 0

  const metricCards: Array<{
    id: 'all' | 'hot' | 'low_conversion' | 'zombie'
    label: string
    value: number
    hint: string
    icon: NonNullable<StatCardProps['icon']>
    tone: NonNullable<StatCardProps['tone']>
  }> = [
    {
      id: 'all',
      label: '全部在售',
      value: counts.all,
      hint: `浏览 ${(summary?.total_views ?? 0).toLocaleString()} · 想要 ${(summary?.total_wants ?? 0).toLocaleString()} · 转化 ${formatPercent(summary?.avg_want_rate ?? 0, 1)}`,
      icon: ShoppingBag,
      tone: 'primary',
    },
    {
      id: 'hot',
      label: '表现良好',
      value: counts.hot,
      hint: '曝光与想要表现稳定，保持每日定时擦亮',
      icon: Sparkles,
      tone: 'success',
    },
    {
      id: 'low_conversion',
      label: '有浏览少转化',
      value: counts.low_conversion,
      hint: '有点击但想要率偏低，建议优化首图或价格',
      icon: TrendingDown,
      tone: 'warning',
    },
    {
      id: 'zombie',
      label: '低曝光滞销',
      value: counts.zombie,
      hint: '连续多日低浏览，建议翻新标题重发获取新流量',
      icon: AlertTriangle,
      tone: counts.zombie > 0 ? 'destructive' : 'default',
    },
  ]

  return (
    <div className="space-y-4 min-w-0">
      <h2 className="sr-only">曝光擦亮与流量诊断</h2>

      {/* Sleek 1-Row Schedule & Batch Polish Control Bar */}
      <div className="flex flex-col gap-3 rounded-lg border bg-card px-4 py-3 xl:flex-row xl:items-center xl:justify-between">
        <div className="flex flex-wrap items-center gap-2">
          <span className="inline-flex items-center gap-1.5 text-xs font-medium text-muted-foreground mr-1">
            <Clock className="size-3.5" />
            每日自动擦亮时段
          </span>
          <div className="flex flex-wrap items-center gap-1.5">
            {GOLDEN_HOURS.map((slot) => {
              const active = selectedHours.includes(slot.hour)
              return (
                <button
                  key={slot.hour}
                  type="button"
                  aria-pressed={active}
                  disabled={saveHoursMutation.isPending || isLocked('polish:schedule')}
                  onClick={() => handleToggleHour(slot.hour)}
                  className={cn(
                    'inline-flex h-8 min-w-[3.5rem] items-center justify-center rounded-md border px-2.5 font-mono text-xs tabular-nums transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    active
                      ? 'border-primary bg-primary/[0.08] font-semibold text-primary dark:border-blue-400 dark:bg-primary/20 dark:text-blue-200'
                      : 'border-border bg-background text-muted-foreground hover:bg-accent hover:text-foreground'
                  )}
                >
                  {slot.clock}
                </button>
              )
            })}
          </div>
          {!isRecommendedSchedule && (
            <button
              type="button"
              disabled={saveHoursMutation.isPending || isLocked('polish:schedule')}
              onClick={handleResetRecommendedHours}
              className="text-xs text-muted-foreground underline-offset-4 hover:text-foreground hover:underline cursor-pointer px-1"
            >
              恢复默认
            </button>
          )}
          {saveHoursMutation.isPending && (
            <Loader2 className="size-3.5 animate-spin text-muted-foreground" />
          )}
          <span className="w-full text-[11px] text-muted-foreground">
            每件在售商品每天擦亮 1 次，时间随机分散在你选的时段内（闲鱼每天每件只能擦亮一次）
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-2 shrink-0">
          <span className="text-xs text-muted-foreground tabular-nums mr-1">
            今日已擦 <strong className="font-medium text-foreground">{polishedToday}</strong> / {totalOnline}
            {summary?.polish_daily_cap ? `（上限 ${summary.polish_daily_cap}/日）` : ''}
          </span>
          {counts.exposure_drop > 0 && (
            <Button
              type="button"
              variant={diagFilter === 'exposure_drop' ? 'destructive' : 'outline'}
              size="sm"
              className="h-8 px-2.5 text-xs"
              onClick={() =>
                setDiagFilter(diagFilter === 'exposure_drop' ? 'all' : 'exposure_drop')
              }
            >
              曝光腰斩 ({counts.exposure_drop})
            </Button>
          )}
          {unpolishedCount > 0 && (
            <Button
              type="button"
              variant={unpolishedOnly ? 'secondary' : 'ghost'}
              size="sm"
              className="h-8 px-2.5 text-xs"
              onClick={() => setUnpolishedOnly((v) => !v)}
            >
              {unpolishedOnly ? '显示全部' : `仅看未擦 (${unpolishedCount})`}
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 px-3 text-xs"
            onClick={() => void insightsQuery.refetch()}
            disabled={insightsQuery.isFetching}
          >
            <RefreshCw className={cn('size-3.5', insightsQuery.isFetching && 'animate-spin')} />
            刷新
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-8 px-3.5 text-xs font-medium"
            disabled={
              batchPolishMutation.isPending ||
              isLocked('polish:batch') ||
              totalOnline === 0
            }
            onClick={handleBatchPolish}
          >
            {(batchPolishMutation.isPending || isLocked('polish:batch')) && (
              <Loader2 className="size-3.5 animate-spin" />
            )}
            <span>一键擦亮全部</span>
            {unpolishedCount > 0 && (
              <span className="ml-0.5 font-mono tabular-nums opacity-90">
                ({unpolishedCount})
              </span>
            )}
          </Button>
        </div>
      </div>

      {/* Compact P1 Growth & Zombie Relist Automation Toggles */}
      <div className="flex flex-col gap-3 rounded-lg border bg-card px-4 py-3 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-x-6 gap-y-2.5">
          <div className="flex items-center gap-2.5">
            <Switch
              id="exp-growth-toggle"
              checked={Boolean(settingsQuery.data?.growth_autopilot_enabled)}
              disabled={toggleGrowthMutation.isPending || isLocked('exposure:growth')}
              onCheckedChange={(checked) => {
                if (toggleGrowthMutation.isPending || isLocked('exposure:growth')) return
                void runLocked('exposure:growth', () =>
                  toggleGrowthMutation.mutateAsync(checked)
                )
              }}
              aria-label="数据驱动优化实验"
            />
            <Label
              htmlFor="exp-growth-toggle"
              className="text-xs font-medium text-foreground cursor-pointer"
            >
              数据驱动优化实验
            </Label>
            <span className="text-[11px] text-muted-foreground">
              低曝光/低转化自动改稿与 7 天对照回滚
            </span>
          </div>

          <div className="flex items-center gap-2.5">
            <Switch
              id="exp-zombie-relist-toggle"
              checked={settingsQuery.data?.auto_zombie_relist_enabled ?? true}
              disabled={
                toggleZombieRelistMutation.isPending || isLocked('exposure:zombie-relist')
              }
              onCheckedChange={(checked) => {
                if (
                  toggleZombieRelistMutation.isPending ||
                  isLocked('exposure:zombie-relist')
                ) {
                  return
                }
                void runLocked('exposure:zombie-relist', () =>
                  toggleZombieRelistMutation.mutateAsync(checked)
                )
              }}
              aria-label="7天零曝光自动重发"
            />
            <Label
              htmlFor="exp-zombie-relist-toggle"
              className="text-xs font-medium text-foreground cursor-pointer"
            >
              7天零曝光自动重发
            </Label>
            <span className="text-[11px] text-muted-foreground">
              满 2 轮无起色自动归档
            </span>
          </div>
        </div>

        {data?.growth_experiments && (
          <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground tabular-nums shrink-0">
            <span>实验进行中 {data.growth_experiments.running}</span>
            <span>·</span>
            <span>胜出 {data.growth_experiments.won}</span>
            <span>·</span>
            <span>已回滚 {data.growth_experiments.rolled_back}</span>
            <span>·</span>
            <span>生效策略 {data.growth_experiments.playbooks_active}</span>
          </div>
        )}
      </div>

      {/* Risk-Pause Disclosure Banner */}
      {summary?.polish_risk_paused && (
        <div className="flex items-start gap-2 rounded-lg border border-rose-500/40 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-800 dark:text-rose-200">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-rose-600 dark:text-rose-400" />
          <div className="space-y-0.5 leading-relaxed">
            <div className="font-semibold">自动擦亮已触发风控自停保护（仅停擦亮，不影响同步与自动发货）</div>
            <div className="opacity-90">
              {summary.polish_risk_reason || '检测到风控/滑块或连续失败信号，已自动暂停 24 小时。'}
            </div>
          </div>
        </div>
      )}

      {/* 4 Harmonious Metric Filter Cards */}
      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4 min-w-0">
        {metricCards.map((card) => {
          const active = diagFilter === card.id
          return (
            <StatCard
              key={card.id}
              label={card.label}
              value={card.value}
              hint={card.hint}
              icon={card.icon}
              tone={card.tone}
              onClick={() =>
                setDiagFilter(card.id !== 'all' && active ? 'all' : card.id)
              }
              className={cn(
                active &&
                  'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/12'
              )}
            />
          )
        })}
      </div>

      {/* Direct Table / Mobile Cards (No duplicate filter pill row!) */}
      {filteredItems.length === 0 ? (
        <EmptyState
          title={
            items.length === 0
              ? '暂无在售商品可擦亮'
              : '当前筛选下没有商品'
          }
          description={
            items.length === 0
              ? '请先在「在售商品」同步闲鱼商品，或发布新商品上架。'
              : '点击上方「全部在售」卡片可查看全部在售商品。'
          }
          action={
            diagFilter !== 'all' || unpolishedOnly ? (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  setDiagFilter('all')
                  setUnpolishedOnly(false)
                }}
              >
                查看全部在售商品
              </Button>
            ) : undefined
          }
        />
      ) : (
        <>
          {/* Mobile Exposure Cards (< md) */}
          <div className="space-y-2.5 md:hidden">
            {filteredItems.map((item) => {
              const diag = getExposureDiagnosisToneMeta(item.diagnosis)
              const accName = accountNameMap?.get(item.account_id)
              return (
                <div
                  key={`${item.account_id}-${item.item_id}`}
                  className="rounded-lg border bg-card p-3.5 space-y-3"
                >
                  <div className="space-y-1">
                    <div className="line-clamp-2 text-sm font-medium leading-snug">
                      {item.title}
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                      <span className="text-sm font-semibold text-foreground tabular-nums">
                        {formatPrice(item.price_cny)}
                      </span>
                      <span className="tabular-nums">
                        {accName ? `${accName} · ` : ''}在售 {item.days_online} 天 · 浏览{' '}
                        {item.view_count} · 想要 {item.want_count}
                        {(item.delta_exposure_today ?? 0) > 0 || (item.delta_view_today ?? 0) > 0
                          ? ` · 今日+${item.delta_exposure_today ?? 0}曝/+${item.delta_view_today ?? 0}览`
                          : ''}
                        {(item.consult_count_7d ?? 0) > 0 || (item.order_count_7d ?? 0) > 0
                          ? ` · 7日${item.consult_count_7d ?? 0}咨/${item.order_count_7d ?? 0}单`
                          : ''}
                      </span>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <StatusBadge
                      tone={diag.tone}
                      label={diag.shortLabel || diag.label}
                      dot={diag.dot}
                      pulse={diag.pulse}
                    />
                    {item.oos_protected && (
                      <StatusBadge tone="warning" label="缺货改价保护中" dot />
                    )}
                    {(item.relist_round ?? 0) > 0 && (
                      <StatusBadge tone="neutral" label={`第 ${item.relist_round} 轮重发`} />
                    )}
                    {(item.cooldown_days_left ?? 0) > 0 && (
                      <StatusBadge tone="neutral" label={`改价冷却 ${item.cooldown_days_left}天`} />
                    )}
                  </div>

                  <p className="rounded-md bg-muted/40 px-3 py-2 text-xs leading-relaxed text-muted-foreground">
                    {item.suggestion || diag.plainAdvice}
                  </p>

                  <div className="flex items-center gap-2 pt-0.5">
                    <Button
                      type="button"
                      variant={item.diagnosis === 'zombie' ? 'default' : 'outline'}
                      size="sm"
                      className="flex-1 min-h-9 text-xs"
                      onClick={() => setRelistItem(item)}
                    >
                      翻新重发
                    </Button>

                    {item.can_polish_now ? (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="min-h-9 px-3.5 text-xs"
                        disabled={
                          polishingItemId === item.item_id ||
                          isLocked(`polish:${item.item_id}`) ||
                          isLocked('polish:batch')
                        }
                        onClick={() => void handlePolishSingle(item)}
                      >
                        {(polishingItemId === item.item_id ||
                          isLocked(`polish:${item.item_id}`)) && (
                          <Loader2 className="size-3.5 animate-spin" />
                        )}
                        擦亮
                      </Button>
                    ) : (
                      <span className="inline-flex min-h-9 items-center gap-1 px-2.5 text-xs text-muted-foreground">
                        <Check className="size-3.5 text-emerald-600 dark:text-emerald-400" />
                        今日已擦
                      </span>
                    )}
                  </div>
                </div>
              )
            })}
          </div>

          {/* Desktop Table (>= md) */}
          <div className="hidden md:block min-w-0 max-w-full overflow-hidden rounded-lg border bg-card">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>在售商品</TableHead>
                  <TableHead className="text-right">售价</TableHead>
                  <TableHead className="text-right">浏览 / 想要</TableHead>
                  <TableHead>状态诊断</TableHead>
                  <TableHead>优化建议</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filteredItems.map((item) => {
                  const diag = getExposureDiagnosisToneMeta(item.diagnosis)
                  const accName = accountNameMap?.get(item.account_id)
                  return (
                    <TableRow key={`${item.account_id}-${item.item_id}`}>
                      <TableCell>
                        <div className="max-w-[260px] space-y-0.5 whitespace-normal">
                          <div className="line-clamp-2 text-sm font-medium leading-snug">
                            {item.title}
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                            {accName && <span>{accName}</span>}
                            {accName && <span>·</span>}
                            <span>上架 {item.days_online} 天</span>
                            {item.polished_at && (
                              <>
                                <span>·</span>
                                <RelativeTimeTicker
                                  value={item.polished_at}
                                  prefix="擦亮 "
                                />
                              </>
                            )}
                          </div>
                        </div>
                      </TableCell>
                      <TableCell className="text-right font-medium tabular-nums">
                        {formatPrice(item.price_cny)}
                      </TableCell>
                      <TableCell className="text-right tabular-nums">
                        <div className="space-y-1 text-right">
                          <div className="flex items-center justify-end gap-2.5 text-xs">
                            <span
                              className="inline-flex items-center gap-1 text-muted-foreground"
                              title="浏览人数"
                            >
                              <Eye className="size-3.5" /> {item.view_count}
                            </span>
                            <span
                              className="inline-flex items-center gap-1 text-muted-foreground"
                              title="想要人数"
                            >
                              <Heart className="size-3.5" /> {item.want_count}
                            </span>
                            <span className="font-medium text-foreground">
                              {formatPercent(item.want_rate, 1)}
                            </span>
                          </div>
                          <div className="text-[11px] text-muted-foreground tabular-nums">
                            今日+{item.delta_exposure_today ?? 0}曝/+
                            {item.delta_view_today ?? 0}览 · 7日{item.consult_count_7d ?? 0}咨/
                            {item.order_count_7d ?? 0}单
                          </div>
                        </div>
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-col items-start gap-1">
                          <StatusBadge
                            tone={diag.tone}
                            label={diag.shortLabel}
                            dot={diag.dot}
                            pulse={diag.pulse}
                            title={diag.label}
                          />
                          {item.oos_protected && (
                            <StatusBadge
                              tone="warning"
                              label="缺货保护中"
                              dot
                              className="text-[11px]"
                            />
                          )}
                          {(item.relist_round ?? 0) > 0 && (
                            <StatusBadge
                              tone="neutral"
                              label={`第 ${item.relist_round} 轮重发`}
                              className="text-[11px]"
                            />
                          )}
                          {(item.cooldown_days_left ?? 0) > 0 && (
                            <StatusBadge
                              tone="neutral"
                              label={`冷却 ${item.cooldown_days_left}天`}
                              className="text-[11px]"
                            />
                          )}
                        </div>
                      </TableCell>
                      <TableCell>
                        <p className="max-w-[260px] whitespace-normal text-xs leading-relaxed text-muted-foreground">
                          {item.suggestion || diag.plainAdvice}
                        </p>
                      </TableCell>
                      <TableCell className="text-right">
                        <div className="flex items-center justify-end gap-1.5 whitespace-nowrap">
                          <Button
                            type="button"
                            size="sm"
                            variant={item.diagnosis === 'zombie' ? 'default' : 'outline'}
                            className="h-8 px-2.5 text-xs"
                            onClick={() => setRelistItem(item)}
                          >
                            翻新重发
                          </Button>
                          {item.can_polish_now ? (
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              className="h-8 px-2.5 text-xs"
                              disabled={
                                polishingItemId === item.item_id ||
                                isLocked(`polish:${item.item_id}`) ||
                                isLocked('polish:batch')
                              }
                              onClick={() => void handlePolishSingle(item)}
                            >
                              {(polishingItemId === item.item_id ||
                                isLocked(`polish:${item.item_id}`)) && (
                                <Loader2 className="size-3.5 animate-spin" />
                              )}
                              擦亮
                            </Button>
                          ) : (
                            <span className="inline-flex items-center gap-1 px-2 text-xs text-muted-foreground">
                              <Check className="size-3.5 text-emerald-600 dark:text-emerald-400" />
                              已擦亮
                            </span>
                          )}
                        </div>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        </>
      )}

      <ZombieRelistDialog
        item={relistItem}
        open={Boolean(relistItem)}
        onOpenChange={(open) => !open && setRelistItem(null)}
      />
    </div>
  )
}
