import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Loader2,
  MessageCircle,
  RefreshCw,
  Wrench,
} from 'lucide-react'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import type { OrderActionResponse } from '@/types/index'
import type { ErrorCategoryDiagnosis, FulfillmentStatusMeta } from './orderHelpers'

export interface OrderDiagnosisPanelProps {
  showDiagnosticCard: boolean
  fsLower: string
  diagnosis: ErrorCategoryDiagnosis | null
  fulfillmentMeta: FulfillmentStatusMeta | null
  canOpenChat: boolean
  isFulfillDisabled: boolean
  isLiveFulfillBusy: boolean
  showDiagRaw: boolean
  onToggleDiagRaw: () => void
  onDiagnosisFixAction: (kind?: ErrorCategoryDiagnosis['ctaKind']) => void
  onOpenBuyerChat: () => void
  onRequestLiveFulfill: () => void
  dryRunResult: OrderActionResponse | null
}

export function OrderDiagnosisPanel({
  showDiagnosticCard,
  fsLower,
  diagnosis,
  fulfillmentMeta,
  canOpenChat,
  isFulfillDisabled,
  isLiveFulfillBusy,
  showDiagRaw,
  onToggleDiagRaw,
  onDiagnosisFixAction,
  onOpenBuyerChat,
  onRequestLiveFulfill,
  dryRunResult,
}: OrderDiagnosisPanelProps) {
  return (
    <>
      {showDiagnosticCard && (
        <section
          aria-label="异常诊断"
          className={cn(
            'rounded-lg border border-l-2 p-3.5 space-y-2.5 text-xs',
            fsLower === 'failed'
              ? 'border-rose-200/90 border-l-rose-500 bg-rose-50/60 dark:border-rose-500/30 dark:border-l-rose-400 dark:bg-rose-500/10'
              : 'border-amber-200/90 border-l-amber-500 bg-amber-50/70 dark:border-amber-500/30 dark:border-l-amber-400 dark:bg-amber-500/10'
          )}
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 font-semibold text-foreground">
              <AlertTriangle
                className={cn(
                  'size-3.5 shrink-0',
                  fsLower === 'failed'
                    ? 'text-rose-700 dark:text-rose-400'
                    : 'text-amber-700 dark:text-amber-400'
                )}
              />
              <span>{diagnosis?.title || fulfillmentMeta?.label || '履约异常'}</span>
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {diagnosis && (
                <StatusBadge
                  tone={diagnosis.retryable ? 'warning' : 'danger'}
                  label={diagnosis.retryable ? '可自动重试' : '需修复后补发'}
                />
              )}
              {diagnosis && diagnosis.retryCount > 0 && (
                <span className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground tabular-nums">
                  重试 {diagnosis.retryCount} 次
                </span>
              )}
            </div>
          </div>

          <p className="leading-relaxed text-muted-foreground">
            {diagnosis?.guidance || fulfillmentMeta?.stageSummary}
          </p>

          <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
            <div className="flex flex-wrap items-center gap-2">
              {diagnosis?.ctaLabel && diagnosis?.ctaKind && (
                <Button
                  type="button"
                  size="sm"
                  variant="default"
                  className="h-7 px-2.5 text-xs"
                  onClick={() => onDiagnosisFixAction(diagnosis.ctaKind)}
                >
                  <Wrench className="size-3" />
                  {diagnosis.ctaLabel}
                </Button>
              )}

              {diagnosis?.category === 'IM_SEND_REJECTED' && canOpenChat && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 px-2.5 text-xs"
                  onClick={onOpenBuyerChat}
                >
                  <MessageCircle className="size-3" />
                  手动私信
                </Button>
              )}

              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 px-2.5 text-xs"
                disabled={isFulfillDisabled}
                onClick={onRequestLiveFulfill}
              >
                {isLiveFulfillBusy ? (
                  <Loader2 className="size-3 animate-spin" />
                ) : (
                  <RefreshCw className="size-3" />
                )}
                立即补发
              </Button>
            </div>

            {(diagnosis?.category || diagnosis?.rawDetail) && (
              <button
                type="button"
                onClick={onToggleDiagRaw}
                className="inline-flex items-center gap-0.5 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
              >
                {showDiagRaw ? (
                  <ChevronDown className="size-3" />
                ) : (
                  <ChevronRight className="size-3" />
                )}
                技术错误码
              </button>
            )}
          </div>

          {showDiagRaw && (diagnosis?.category || diagnosis?.rawDetail) && (
            <div className="rounded border border-border bg-background/90 px-2.5 py-2 font-mono text-[11px] text-muted-foreground space-y-0.5 break-all">
              {diagnosis?.category && (
                <div>
                  分类：{diagnosis.category}
                  {diagnosis.code && diagnosis.code !== diagnosis.category
                    ? ` (${diagnosis.code})`
                    : ''}
                  {diagnosis.failedStage ? ` · 阶段 ${diagnosis.failedStage}` : ''}
                </div>
              )}
              {diagnosis?.rawDetail && <div>详情：{diagnosis.rawDetail}</div>}
            </div>
          )}
        </section>
      )}

      {dryRunResult && (
        <div className="rounded-lg border border-border bg-muted/25 p-3 text-xs space-y-1.5">
          <div className="flex items-center justify-between font-medium">
            <span>{dryRunResult.dry_run ? '模拟预览结果' : '执行结果'}</span>
            <StatusBadge
              tone={dryRunResult.ok ? 'success' : 'danger'}
              label={dryRunResult.ok ? '成功' : '异常'}
            />
          </div>
          <p className="text-muted-foreground">{dryRunResult.message}</p>
          {dryRunResult.preview && (
            <pre className="max-h-36 overflow-auto rounded border border-border bg-background p-2 font-mono text-[11px]">
              {JSON.stringify(dryRunResult.preview, null, 2)}
            </pre>
          )}
        </div>
      )}
    </>
  )
}
