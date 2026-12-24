import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Activity, RefreshCw, Search } from 'lucide-react'
import { apiClient } from '@/lib/api'
import { cn, formatDateTime } from '@/lib/utils'
import { EmptyState } from '@/components/common/EmptyState'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

const TASK_TYPE_META: Record<string, { label: string }> = {
  polish: { label: '自动擦亮' },
  auto_rate: { label: '自动评价' },
  confirm_nudge: { label: '催收货好评' },
  zombie_relist: { label: '僵尸重发' },
  growth_experiment: { label: '增长实验' },
  item_removed_probe: { label: '平台移除探测' },
  image_ocr_gate: { label: '图片合规检测' },
  unpaid_reprice: { label: '待付款改价' },
  bargain_freeship: { label: '二人小刀免拼' },
  flower: { label: '自动求小红花' },
  rate_gift: { label: '评价赠品' },
  first_reply: { label: '首次咨询欢迎语' },
  agent_reply: { label: '外部Agent回复' },
}

const STATUS_FILTERS: Array<{ key: string; label: string }> = [
  { key: 'all', label: '全部状态' },
  { key: 'success', label: '成功' },
  { key: 'failed', label: '失败' },
  { key: 'skipped', label: '跳过' },
]

function renderStatusBadge(status: string) {
  switch ((status || '').toLowerCase()) {
    case 'success':
      return <StatusBadge tone="success" label="成功" dot />
    case 'failed':
      return <StatusBadge tone="danger" label="失败" dot />
    case 'skipped':
      return <StatusBadge tone="neutral" label="跳过" />
    case 'claimed':
      return <StatusBadge tone="warning" label="执行中" dot />
    default:
      return <StatusBadge tone="neutral" label={status || '未知'} />
  }
}

export function AutomationRunsPanel({
  accountId,
  accountNameMap,
}: {
  accountId?: number
  accountNameMap: Map<number, string>
}) {
  const [taskType, setTaskType] = useState<string>('all')
  const [status, setStatus] = useState<string>('all')
  const [searchText, setSearchText] = useState<string>('')

  const query = useQuery({
    queryKey: ['automation-runs', accountId ?? 'all', taskType, status],
    queryFn: () =>
      apiClient.listAutomationRuns({
        account_id: accountId,
        task_type: taskType !== 'all' ? taskType : undefined,
        status: status !== 'all' ? status : undefined,
        limit: 150,
      }),
    refetchInterval: 30_000,
  })

  const runs = query.data?.runs ?? []
  const summary = query.data?.summary ?? {
    total_24h: 0,
    success_24h: 0,
    failed_24h: 0,
    skipped_24h: 0,
  }

  const filtered = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    if (!kw) return runs
    return runs.filter((r) => {
      const label = TASK_TYPE_META[r.task_type]?.label ?? r.task_type
      const hay = `${label} ${r.task_type} ${r.target_id} ${r.target_title} ${r.message}`.toLowerCase()
      return hay.includes(kw)
    })
  }, [runs, searchText])

  return (
    <div className="space-y-4">
      <h2 className="sr-only">自动执行记录</h2>

      {/* 24h KPI Strip */}
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <div className="rounded-lg border bg-card px-4 py-3">
          <div className="text-xs text-muted-foreground">近 24h 总执行</div>
          <div className="mt-1 text-xl font-semibold tabular-nums text-foreground">
            {summary.total_24h}
          </div>
        </div>
        <div className="rounded-lg border bg-card px-4 py-3">
          <div className="text-xs text-muted-foreground">执行成功</div>
          <div className="mt-1 text-xl font-semibold tabular-nums text-emerald-700 dark:text-emerald-400">
            {summary.success_24h}
          </div>
        </div>
        <div className="rounded-lg border bg-card px-4 py-3">
          <div className="text-xs text-muted-foreground">执行失败</div>
          <div className="mt-1 text-xl font-semibold tabular-nums text-rose-700 dark:text-rose-400">
            {summary.failed_24h}
          </div>
        </div>
        <div className="rounded-lg border bg-card px-4 py-3">
          <div className="text-xs text-muted-foreground">已跳过</div>
          <div className="mt-1 text-xl font-semibold tabular-nums text-muted-foreground">
            {summary.skipped_24h}
          </div>
        </div>
      </div>

      {/* Filters */}
      <div className="flex flex-col gap-2.5 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-1.5">
          {STATUS_FILTERS.map((sf) => {
            const active = status === sf.key
            return (
              <button
                key={sf.key}
                type="button"
                aria-pressed={active}
                onClick={() => setStatus(sf.key)}
                className={cn(
                  'inline-flex h-8 items-center rounded-md border px-2.5 text-xs font-medium transition-colors cursor-pointer',
                  active
                    ? 'border-primary bg-primary/[0.08] font-semibold text-primary dark:border-blue-400 dark:bg-primary/20 dark:text-blue-200'
                    : 'border-border bg-card text-muted-foreground hover:text-foreground'
                )}
              >
                {sf.label}
              </button>
            )
          })}

          <select
            aria-label="按任务类型筛选"
            value={taskType}
            onChange={(e) => setTaskType(e.target.value)}
            className="h-8 rounded-md border border-input bg-card px-2.5 text-xs text-foreground"
          >
            <option value="all">全部任务类型</option>
            {Object.entries(TASK_TYPE_META).map(([key, meta]) => (
              <option key={key} value={key}>
                {meta.label}
              </option>
            ))}
          </select>
        </div>

        <div className="flex items-center gap-2">
          <div className="relative w-full sm:w-[220px]">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label="搜索目标 ID 或结果说明"
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder="搜索商品/订单/结果…"
              className="h-8 pl-8 text-xs"
            />
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-8 text-xs"
            disabled={query.isFetching}
            onClick={() => void query.refetch()}
          >
            <RefreshCw className={cn('size-3.5', query.isFetching && 'animate-spin')} />
            刷新
          </Button>
        </div>
      </div>

      {/* Results */}
      {query.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 5 }).map((_, idx) => (
            <Skeleton key={idx} className="h-14 w-full rounded-lg" />
          ))}
        </div>
      ) : filtered.length === 0 ? (
        <EmptyState
          icon={Activity}
          title="暂无自动执行记录"
          description="系统每次自动擦亮、自动评价、改价、免拼、求小红花、合规探测与外部 Agent 回复都会记录在这里。"
        />
      ) : (
        <>
          {/* Mobile Cards */}
          <div className="space-y-2.5 md:hidden">
            {filtered.map((r) => {
              const typeLabel = TASK_TYPE_META[r.task_type]?.label ?? r.task_type
              const accName =
                r.account_id > 0
                  ? accountNameMap.get(r.account_id) || `账号 #${r.account_id}`
                  : '全局'
              return (
                <div key={r.id} className="rounded-lg border bg-card p-3.5 space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-xs font-semibold text-foreground">{typeLabel}</span>
                    {renderStatusBadge(r.status)}
                  </div>
                  {(r.target_title || r.target_id) && (
                    <div className="text-xs text-foreground truncate">
                      {r.target_title || r.target_id}
                      {r.target_title && r.target_id ? ` (${r.target_id})` : ''}
                    </div>
                  )}
                  <div className="rounded bg-muted/50 px-2.5 py-1.5 text-xs text-muted-foreground break-words">
                    {r.message || '—'}
                  </div>
                  <div className="flex items-center justify-between text-[11px] text-muted-foreground tabular-nums">
                    <span>{accName}</span>
                    <span>
                      {r.duration_ms > 0 ? `${r.duration_ms}ms · ` : ''}
                      {formatDateTime(r.created_at)}
                    </span>
                  </div>
                </div>
              )
            })}
          </div>

          {/* Desktop Table */}
          <div className="hidden overflow-hidden rounded-lg border bg-card md:block">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-[155px]">时间</TableHead>
                  <TableHead className="w-[125px]">任务类型</TableHead>
                  <TableHead className="w-[110px]">账号</TableHead>
                  <TableHead className="w-[210px]">对象</TableHead>
                  <TableHead className="w-[90px]">状态</TableHead>
                  <TableHead>结果说明</TableHead>
                  <TableHead className="w-[80px] text-right">耗时</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {filtered.map((r) => {
                  const typeLabel = TASK_TYPE_META[r.task_type]?.label ?? r.task_type
                  const accName =
                    r.account_id > 0
                      ? accountNameMap.get(r.account_id) || `账号 #${r.account_id}`
                      : '全局'
                  return (
                    <TableRow key={r.id}>
                      <TableCell className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
                        {formatDateTime(r.created_at)}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs font-medium text-foreground">
                        {typeLabel}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-xs text-muted-foreground">
                        {accName}
                      </TableCell>
                      <TableCell className="max-w-[210px] truncate text-xs text-foreground" title={`${r.target_title} ${r.target_id}`}>
                        {r.target_title || r.target_id || '—'}
                      </TableCell>
                      <TableCell>{renderStatusBadge(r.status)}</TableCell>
                      <TableCell className="max-w-[420px] text-xs text-muted-foreground break-words">
                        {r.message || '—'}
                      </TableCell>
                      <TableCell className="whitespace-nowrap text-right text-xs text-muted-foreground tabular-nums">
                        {r.duration_ms > 0 ? `${r.duration_ms}ms` : '—'}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
        </>
      )}
    </div>
  )
}
