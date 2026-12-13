import { ChevronDown, ChevronRight, History, RefreshCw } from 'lucide-react'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { cn, formatDateTime } from '@/lib/utils'
import type { OrderOperationLogEntry, OrderRecord } from '@/types/index'
import {
  formatLogActorLabel,
  formatLogEventLabel,
  getConciseErrorTag,
  parseLogMetadata,
} from './orderHelpers'

export interface OrderLogsTimelineProps {
  order: OrderRecord
  logs: OrderOperationLogEntry[]
  isLoading: boolean
  isFetching: boolean
  expandedLogIds: Record<number, boolean>
  onToggleLogExpanded: (logId: number) => void
  onRefetch: () => void
}

export function OrderLogsTimeline({
  order,
  logs,
  isLoading,
  isFetching,
  expandedLogIds,
  onToggleLogExpanded,
  onRefetch,
}: OrderLogsTimelineProps) {
  return (
    <section
      aria-label="全链路操作日志"
      className="rounded-lg border border-border bg-card p-3.5 space-y-3 text-xs"
    >
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-xs font-semibold text-foreground tabular-nums">
          全链路操作日志 ({logs.length})
        </h3>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="h-7 px-2 text-[11px] text-muted-foreground hover:text-foreground"
          disabled={isFetching}
          onClick={onRefetch}
        >
          <RefreshCw className={cn('size-3', isFetching && 'animate-spin')} />
          刷新
        </Button>
      </div>

      {/* Compact Platform Milestone Strip */}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-border pb-2.5 text-[11px] text-muted-foreground">
        {order.order_created_at && (
          <span>
            拍下{' '}
            <span className="font-mono text-foreground tabular-nums">
              {formatDateTime(order.order_created_at)}
            </span>
          </span>
        )}
        {order.paid_at && (
          <span>
            付款{' '}
            <span className="font-mono text-foreground tabular-nums">
              {formatDateTime(order.paid_at)}
            </span>
          </span>
        )}
        {order.shipped_at && (
          <span>
            发货{' '}
            <span className="font-mono text-foreground tabular-nums">
              {formatDateTime(order.shipped_at)}
            </span>
          </span>
        )}
        {order.completed_at && (
          <span>
            收货{' '}
            <span className="font-mono text-foreground tabular-nums">
              {formatDateTime(order.completed_at)}
            </span>
          </span>
        )}
      </div>

      {isLoading ? (
        <div className="space-y-2 py-1">
          <Skeleton className="h-11 w-full rounded-md" />
          <Skeleton className="h-11 w-full rounded-md" />
        </div>
      ) : logs.length === 0 ? (
        <div className="flex items-center gap-2 py-4 text-muted-foreground">
          <History className="size-3.5 shrink-0" />
          <span>暂无操作日志记录</span>
        </div>
      ) : (
        <ol className="relative ml-2 space-y-3 border-l border-border pl-4">
          {logs.map((log) => {
            const statusNorm = (log.status || 'ok').toLowerCase()
            const dotCls =
              statusNorm === 'error'
                ? 'bg-rose-500'
                : statusNorm === 'warn'
                  ? 'bg-amber-500'
                  : 'bg-emerald-500'
            const metaObj = parseLogMetadata(log.metadata_json)
            const isMetaOpen = Boolean(expandedLogIds[log.id])
            const errTag = log.error_category ? getConciseErrorTag(log.error_category) : null

            return (
              <li key={log.id} className="relative space-y-1">
                <span
                  aria-hidden="true"
                  className={cn(
                    'absolute -left-[20.5px] top-1.5 size-2 rounded-full ring-2 ring-card',
                    dotCls
                  )}
                />
                <div className="flex flex-wrap items-center justify-between gap-1.5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-medium text-foreground">
                      {formatLogEventLabel(log.event_type)}
                    </span>
                    <Badge variant="secondary" className="h-4 px-1.5 text-[10px] font-normal">
                      {formatLogActorLabel(log.actor)}
                    </Badge>
                    {log.duration_ms > 0 && (
                      <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground tabular-nums">
                        {log.duration_ms}ms
                      </span>
                    )}
                    {errTag && (
                      <StatusBadge
                        tone="danger"
                        label={errTag}
                        className="px-1.5 py-0 text-[10px]"
                      />
                    )}
                  </div>
                  <span className="font-mono text-[11px] text-muted-foreground tabular-nums">
                    {formatDateTime(log.created_at)}
                  </span>
                </div>

                {log.summary && (
                  <p
                    className={cn(
                      'leading-relaxed break-words',
                      statusNorm === 'error'
                        ? 'font-medium text-rose-700 dark:text-rose-300'
                        : 'text-muted-foreground'
                    )}
                  >
                    {log.summary}
                  </p>
                )}

                {(metaObj || log.error_category) && (
                  <div>
                    <button
                      type="button"
                      aria-expanded={isMetaOpen}
                      onClick={() => onToggleLogExpanded(log.id)}
                      className="inline-flex items-center gap-0.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                    >
                      {isMetaOpen ? (
                        <ChevronDown className="size-3" />
                      ) : (
                        <ChevronRight className="size-3" />
                      )}
                      {isMetaOpen ? '收起参数' : '详情参数'}
                    </button>
                    {isMetaOpen && (
                      <pre className="mt-1 max-h-36 overflow-auto rounded-md border border-border bg-muted/35 p-2 font-mono text-[11px] text-foreground">
                        {JSON.stringify(
                          {
                            ...(log.error_category
                              ? {
                                  error_category: log.error_category,
                                  ...(log.error_code ? { error_code: log.error_code } : {}),
                                }
                              : {}),
                            ...(metaObj ?? {}),
                          },
                          null,
                          2
                        )}
                      </pre>
                    )}
                  </div>
                )}
              </li>
            )
          })}
        </ol>
      )}
    </section>
  )
}
