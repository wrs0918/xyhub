import * as React from 'react'
import {
  AlertTriangle,
  CalendarClock,
  CheckCircle2,
  Database,
  Loader2,
  RefreshCw,
  ShieldAlert,
  Tag,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatDateTime } from '@/lib/utils'
import type { DeliveryMode, StockImportDryRunResponse } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'

export interface StockPasteStats {
  rawLineCount: number
  blankLineCount: number
  trimmedWhitespaceCount: number
  intraDuplicateCount: number
  duplicateLineNumbers: number[]
  netValidCount: number
  dedupedLines: string[]
  anomalies: string[]
  existingConflicts: number | null
  existingAvailableConflicts: number | null
  existingLockedConflicts: number | null
  existingConsumedConflicts: number | null
  netDatabaseImportable: number | null
  isBlockedByRuleMode: boolean
}

export interface StockPasteAnalyzerProps {
  productId?: number | string | null
  deliveryMode?: DeliveryMode | string | null
  productName?: string
  value: string
  onChange: (nextValue: string) => void
  batchTag?: string
  expiresAt?: string
  onStatsChange?: (stats: StockPasteStats) => void
  placeholder?: string
  rows?: number
  textareaId?: string
  headerExtra?: React.ReactNode
  className?: string
}

const CSV_HEADER_RE =
  /^(?:card|code|codes|key|cdkey|cdk|account|username|user|email|卡号|卡密|激活码|兑换码|账号)\s*[,;\t|]\s*(?:password|pass|pwd|secret|pin|密码|密钥)/i

interface LocalPasteAnalysis {
  rawLineCount: number
  blankLineCount: number
  trimmedWhitespaceCount: number
  intraDuplicateCount: number
  duplicateLineNumbers: number[]
  netValidCount: number
  dedupedLines: string[]
  anomalies: string[]
  fingerprint: string
}

function analyzePastedText(raw: string): LocalPasteAnalysis {
  if (!raw) {
    return {
      rawLineCount: 0,
      blankLineCount: 0,
      trimmedWhitespaceCount: 0,
      intraDuplicateCount: 0,
      duplicateLineNumbers: [],
      netValidCount: 0,
      dedupedLines: [],
      anomalies: [],
      fingerprint: '',
    }
  }

  const rawLines = raw.split(/\r?\n/)
  let blankLineCount = 0
  let trimmedWhitespaceCount = 0
  let intraDuplicateCount = 0
  const duplicateLineNumbers: number[] = []
  const shortLineNumbers: number[] = []
  const seen = new Set<string>()
  const dedupedLines: string[] = []
  const anomalies: string[] = []

  for (let idx = 0; idx < rawLines.length; idx++) {
    const original = rawLines[idx] ?? ''
    const trimmed = original.trim()
    if (!trimmed) {
      blankLineCount++
      continue
    }
    if (trimmed.length !== original.length) {
      trimmedWhitespaceCount++
    }
    if (idx === 0 && CSV_HEADER_RE.test(trimmed)) {
      anomalies.push(`第 1 行疑似表头（“${trimmed.slice(0, 28)}”），请核对避免误发`)
    } else if (trimmed.length < 3) {
      shortLineNumbers.push(idx + 1)
    }

    if (seen.has(trimmed)) {
      intraDuplicateCount++
      if (duplicateLineNumbers.length < 8) {
        duplicateLineNumbers.push(idx + 1)
      }
    } else {
      seen.add(trimmed)
      dedupedLines.push(trimmed)
    }
  }

  if (shortLineNumbers.length > 0) {
    const sample = shortLineNumbers.slice(0, 5).join(', ')
    anomalies.push(
      `发现 ${shortLineNumbers.length} 行长度不足 3 个字符（第 ${sample} 行），请确认是否无误`
    )
  }

  const fingerprint =
    dedupedLines.length === 0
      ? ''
      : `${dedupedLines.length}:${dedupedLines[0]}:${dedupedLines[dedupedLines.length - 1]}:${raw.length}`

  return {
    rawLineCount: rawLines.length,
    blankLineCount,
    trimmedWhitespaceCount,
    intraDuplicateCount,
    duplicateLineNumbers,
    netValidCount: dedupedLines.length,
    dedupedLines,
    anomalies,
    fingerprint,
  }
}

export function StockPasteAnalyzer({
  productId,
  deliveryMode,
  productName,
  value,
  onChange,
  batchTag,
  expiresAt,
  onStatsChange,
  placeholder = '每行一条卡密，例如：\nVIP-CODE-1111-AAAA\nVIP-CODE-2222-BBBB\naccount_01----pass_123456',
  rows = 7,
  textareaId = 'import-lines',
  headerExtra,
  className,
}: StockPasteAnalyzerProps): React.JSX.Element {
  const deferredValue = React.useDeferredValue(value)
  const local = React.useMemo(() => analyzePastedText(deferredValue), [deferredValue])

  const normalizedMode = (deliveryMode ?? '').trim().toLowerCase()
  const isBlockedByRuleMode = Boolean(normalizedMode && normalizedMode !== 'stock')

  const numericProductId = React.useMemo(() => {
    if (productId === null || productId === undefined || productId === '') return 0
    const n = Number(productId)
    return Number.isFinite(n) && n > 0 ? n : 0
  }, [productId])

  const [conflictCheck, setConflictCheck] = React.useState<{
    loading: boolean
    fingerprint: string
    productId: number
    data: StockImportDryRunResponse | null
    error: string | null
  }>({
    loading: false,
    fingerprint: '',
    productId: 0,
    data: null,
    error: null,
  })

  const runConflictPreview = React.useCallback(
    async (pid: number, lines: string[], fp: string, showToast = false) => {
      if (pid <= 0 || lines.length === 0) return
      setConflictCheck((prev) => ({
        ...prev,
        loading: true,
        error: null,
      }))
      try {
        const res = await apiClient.previewProductStockImport(pid, lines)
        setConflictCheck({
          loading: false,
          fingerprint: fp,
          productId: pid,
          data: res,
          error: null,
        })
        if (showToast) {
          toast.success(
            res.existing_conflicts > 0
              ? `预检完成：与现有库存重复 ${res.existing_conflicts} 条，净可入库 ${res.net_importable} 条`
              : `预检通过：${res.net_importable} 条卡密均无库存冲突`
          )
        }
      } catch (err) {
        setConflictCheck((prev) => ({
          ...prev,
          loading: false,
          error: errorMessage(err, '库存冲突预检暂不可用'),
        }))
        if (showToast) {
          toast.error(errorMessage(err, '预检库存冲突失败'))
        }
      }
    },
    []
  )

  // Debounced dry-run conflict preview against database stock
  React.useEffect(() => {
    if (isBlockedByRuleMode || numericProductId <= 0 || local.dedupedLines.length === 0) {
      setConflictCheck({
        loading: false,
        fingerprint: '',
        productId: numericProductId,
        data: null,
        error: null,
      })
      return
    }

    let cancelled = false
    const timer = window.setTimeout(() => {
      if (cancelled) return
      void runConflictPreview(numericProductId, local.dedupedLines, local.fingerprint, false)
    }, 420)

    return () => {
      cancelled = true
      window.clearTimeout(timer)
    }
  }, [
    isBlockedByRuleMode,
    numericProductId,
    local.fingerprint,
    local.dedupedLines,
    runConflictPreview,
  ])

  const activeDryRun =
    conflictCheck.data &&
    conflictCheck.productId === numericProductId &&
    conflictCheck.fingerprint === local.fingerprint
      ? conflictCheck.data
      : null

  const stats = React.useMemo<StockPasteStats>(() => {
    const existingConflicts = activeDryRun ? activeDryRun.existing_conflicts : null
    const netDatabaseImportable = activeDryRun
      ? activeDryRun.net_importable
      : isBlockedByRuleMode
        ? 0
        : null
    return {
      rawLineCount: local.rawLineCount,
      blankLineCount: local.blankLineCount,
      trimmedWhitespaceCount: local.trimmedWhitespaceCount,
      intraDuplicateCount: local.intraDuplicateCount,
      duplicateLineNumbers: local.duplicateLineNumbers,
      netValidCount: isBlockedByRuleMode ? 0 : local.netValidCount,
      dedupedLines: local.dedupedLines,
      anomalies: local.anomalies,
      existingConflicts,
      existingAvailableConflicts: activeDryRun
        ? activeDryRun.existing_available_conflicts
        : null,
      existingLockedConflicts: activeDryRun ? activeDryRun.existing_locked_conflicts : null,
      existingConsumedConflicts: activeDryRun
        ? activeDryRun.existing_consumed_conflicts
        : null,
      netDatabaseImportable,
      isBlockedByRuleMode,
    }
  }, [activeDryRun, isBlockedByRuleMode, local])

  const onStatsChangeRef = React.useRef(onStatsChange)
  onStatsChangeRef.current = onStatsChange

  React.useEffect(() => {
    onStatsChangeRef.current?.(stats)
  }, [stats])

  const canCleanPaste =
    local.intraDuplicateCount > 0 ||
    local.blankLineCount > 0 ||
    local.trimmedWhitespaceCount > 0

  const handleCleanAndDedup = () => {
    const immediate = analyzePastedText(value)
    const cleaned = immediate.dedupedLines.join('\n')
    onChange(cleaned)
    toast.success(
      `已清理：剔除 ${immediate.intraDuplicateCount} 条重复、${immediate.blankLineCount} 行空行，保留 ${immediate.netValidCount} 条有效卡密`
    )
  }

  const formattedExpiryPreview = React.useMemo(() => {
    const trimmed = (expiresAt ?? '').trim()
    if (!trimmed) return null
    const parsed = new Date(trimmed)
    if (Number.isNaN(parsed.getTime())) return trimmed
    return formatDateTime(parsed.toISOString())
  }, [expiresAt])

  return (
    <div className={cn('space-y-2.5', className)}>
      {isBlockedByRuleMode && (
        <div
          role="alert"
          className="space-y-1 rounded-lg border border-rose-600/35 bg-rose-500/10 p-3 text-xs text-rose-800 dark:text-rose-200"
        >
          <div className="flex items-center gap-1.5 font-semibold">
            <ShieldAlert className="size-4 shrink-0" />
            <span>目标规则非「一单一码卡密」模式，已拦截导入</span>
          </div>
          <p className="leading-relaxed opacity-95">
            当前规则{productName ? `「${productName}」` : ''}为{' '}
            <strong>
              {normalizedMode === 'text'
                ? '固定内容 (text)'
                : normalizedMode === 'supplier'
                  ? '上游货源代发 (supplier)'
                  : `外部接口 (${normalizedMode})`}
            </strong>{' '}
            模式，发货时不读取本地卡密池。请切换为卡密模式规则后再导入。
          </p>
        </div>
      )}

      {headerExtra}

      <Textarea
        id={textareaId}
        rows={rows}
        spellCheck={false}
        autoComplete="off"
        disabled={isBlockedByRuleMode}
        className="font-mono text-xs leading-relaxed"
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />

      {/* 4 Live Tabular-Nums Stat Pills */}
      <div
        aria-live="polite"
        className="grid grid-cols-2 gap-2 sm:grid-cols-4"
      >
        <div className="rounded-md border border-border bg-muted/25 px-2.5 py-1.5 text-xs">
          <div className="text-[11px] text-muted-foreground">总行数</div>
          <div className="font-mono text-sm font-semibold text-foreground tabular-nums">
            {local.rawLineCount}
          </div>
        </div>

        <div className="rounded-md border border-border bg-muted/25 px-2.5 py-1.5 text-xs">
          <div className="text-[11px] text-muted-foreground">空行 / 首尾空格</div>
          <div className="font-mono text-sm font-semibold text-muted-foreground tabular-nums">
            {local.blankLineCount}
            {local.trimmedWhitespaceCount > 0 ? (
              <span className="ml-1 text-[11px] font-normal">
                (+{local.trimmedWhitespaceCount}空格)
              </span>
            ) : null}
          </div>
        </div>

        <div
          className={cn(
            'rounded-md border px-2.5 py-1.5 text-xs',
            local.intraDuplicateCount > 0
              ? 'border-amber-600/35 bg-amber-500/10 text-amber-800 dark:text-amber-300'
              : 'border-border bg-muted/25'
          )}
        >
          <div className="text-[11px] opacity-85">粘贴内重复</div>
          <div className="font-mono text-sm font-semibold tabular-nums">
            {local.intraDuplicateCount}
          </div>
        </div>

        <div
          className={cn(
            'rounded-md border px-2.5 py-1.5 text-xs',
            local.netValidCount > 0 && !isBlockedByRuleMode
              ? 'border-emerald-600/30 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300'
              : 'border-border bg-muted/25'
          )}
        >
          <div className="text-[11px] opacity-85">净有效数</div>
          <div className="font-mono text-sm font-semibold tabular-nums">
            {isBlockedByRuleMode
              ? 0
              : activeDryRun
                ? activeDryRun.net_importable
                : local.netValidCount}
          </div>
        </div>
      </div>

      {/* 1-Click Deduplicate & Trim Action Strip */}
      {canCleanPaste && !isBlockedByRuleMode && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-600/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-900 dark:text-amber-200">
          <div className="space-y-0.5">
            <div className="font-medium">
              检测到可清理项：
              {local.intraDuplicateCount > 0 && ` 重复 ${local.intraDuplicateCount} 条`}
              {local.blankLineCount > 0 && ` · 空行 ${local.blankLineCount} 行`}
              {local.trimmedWhitespaceCount > 0 &&
                ` · 首尾空格 ${local.trimmedWhitespaceCount} 行`}
            </div>
            {local.duplicateLineNumbers.length > 0 && (
              <div className="font-mono text-[11px] opacity-85 tabular-nums">
                重复行号：{local.duplicateLineNumbers.join(', ')}
                {local.intraDuplicateCount > local.duplicateLineNumbers.length ? '…' : ''}
              </div>
            )}
          </div>
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="h-7 shrink-0 bg-card text-xs font-medium"
            onClick={handleCleanAndDedup}
          >
            剔除重复与空行
          </Button>
        </div>
      )}

      {/* Format Anomaly Hints */}
      {local.anomalies.length > 0 && !isBlockedByRuleMode && (
        <div
          role="status"
          className="space-y-1 rounded-md border border-amber-600/30 bg-amber-500/8 px-3 py-2 text-xs text-amber-800 dark:text-amber-300"
        >
          {local.anomalies.map((msg, idx) => (
            <div key={idx} className="flex items-start gap-1.5">
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
              <span>{msg}</span>
            </div>
          ))}
        </div>
      )}

      {/* Pre-Import Database Stock Conflict Preview + Batch Metadata Preview */}
      {!isBlockedByRuleMode && numericProductId > 0 && local.netValidCount > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-muted/20 px-3 py-2 text-xs">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {conflictCheck.loading ? (
              <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                <Loader2 className="size-3.5 animate-spin text-foreground" />
                正在比对库存冲突…
              </span>
            ) : activeDryRun ? (
              activeDryRun.existing_conflicts > 0 ? (
                <span className="inline-flex flex-wrap items-center gap-1.5 font-medium text-amber-800 dark:text-amber-300">
                  <Database className="size-3.5 shrink-0" />
                  <span>
                    与现有库存重复{' '}
                    <strong className="font-mono tabular-nums">
                      {activeDryRun.existing_conflicts}
                    </strong>{' '}
                    条（可用 {activeDryRun.existing_available_conflicts}
                    {activeDryRun.existing_locked_conflicts > 0
                      ? ` / 锁定中 ${activeDryRun.existing_locked_conflicts}`
                      : ''}
                    {activeDryRun.existing_consumed_conflicts > 0
                      ? ` / 已核销 ${activeDryRun.existing_consumed_conflicts}`
                      : ''}
                    ，导入时自动跳过）· 净新增{' '}
                    <strong className="font-mono tabular-nums">
                      {activeDryRun.net_importable}
                    </strong>{' '}
                    条
                  </span>
                </span>
              ) : (
                <span className="inline-flex items-center gap-1.5 font-medium text-emerald-700 dark:text-emerald-300">
                  <CheckCircle2 className="size-3.5 shrink-0" />
                  <span>
                    库存冲突预检通过：
                    <strong className="font-mono tabular-nums">{activeDryRun.net_importable}</strong>{' '}
                    条均为新卡密（当前可用 {activeDryRun.available} 条）
                  </span>
                </span>
              )
            ) : (
              <span className="text-muted-foreground">
                点击右侧「预检库存冲突」核对是否与现有卡密重复
              </span>
            )}

            {batchTag?.trim() ? (
              <Badge variant="outline" className="gap-1 text-[11px]">
                <Tag className="size-3" />
                批次：{batchTag.trim()}
              </Badge>
            ) : null}

            {formattedExpiryPreview ? (
              <Badge variant="outline" className="gap-1 font-mono text-[11px]">
                <CalendarClock className="size-3" />
                到期：{formattedExpiryPreview}
              </Badge>
            ) : null}
          </div>

          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 shrink-0 px-2 text-xs"
            disabled={conflictCheck.loading}
            onClick={() => {
              const immediate = analyzePastedText(value)
              void runConflictPreview(
                numericProductId,
                immediate.dedupedLines,
                immediate.fingerprint,
                true
              )
            }}
          >
            <RefreshCw className={cn('size-3', conflictCheck.loading && 'animate-spin')} />
            预检库存冲突
          </Button>
        </div>
      )}
    </div>
  )
}
