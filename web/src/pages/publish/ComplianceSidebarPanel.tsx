import { useMemo, useState } from 'react'
import {
  BookOpen,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Loader2,
  Radar,
  ShieldAlert,
  ShieldCheck,
  ShieldPlus,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type { ComplianceHit, ComplianceScanResult, KeywordProbeResult } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { getCategoryMeta, getEvidenceMeta } from './publishHelpers'

export interface ComplianceSidebarPanelProps {
  title: string
  description: string
  accountId: string
  compliance: ComplianceScanResult | null
  scanning: boolean
  onRescan: () => void
  onApplySingleReplacement: (hit: ComplianceHit) => void
  onApplyAllSanitized: () => void
  onWhitelistTerm: (term: string, reason?: string) => Promise<void>
  onAddRuleTerm: (
    term: string,
    opts?: {
      category?: string
      replacement?: string
      reason?: string
      evidence_source?: string
    }
  ) => Promise<boolean>
  onOpenInsights: () => void
}

export function ComplianceSidebarPanel({
  title,
  description,
  accountId,
  compliance,
  scanning,
  onRescan,
  onApplySingleReplacement,
  onApplyAllSanitized,
  onWhitelistTerm,
  onAddRuleTerm,
  onOpenInsights,
}: ComplianceSidebarPanelProps) {
  const { isLocked, runLocked } = useActionLock()
  const [probeOpen, setProbeOpen] = useState(false)
  const [probeKeyword, setProbeKeyword] = useState('')
  const [probing, setProbing] = useState(false)
  const [probeResult, setProbeResult] = useState<KeywordProbeResult | null>(null)

  const complianceScore = useMemo(() => {
    if (!compliance) return null
    if (typeof (compliance as ComplianceScanResult & { score?: number }).score === 'number') {
      return (compliance as ComplianceScanResult & { score: number }).score
    }
    if (compliance.safe && compliance.hits.length === 0) return 100
    return Math.max(0, 100 - compliance.hits.length * 15)
  }, [compliance])

  const handleProbeKeyword = async () => {
    if (probing || isLocked('publish:probe')) return
    const kw = probeKeyword.trim()
    if (!kw) {
      toast.warning('请输入要探测的关键词')
      return
    }
    await runLocked('publish:probe', async () => {
      setProbing(true)
      try {
        const res = await apiClient.probeComplianceKeyword({
          keyword: kw,
          account_id: accountId ? Number(accountId) : undefined,
        })
        setProbeResult(res)
      } catch (err) {
        toast.error(errorMessage(err, '搜索探针检测失败'))
      } finally {
        setProbing(false)
      }
    })
  }

  const handleAddProbeRule = async () => {
    if (!probeResult) return
    const ok = await onAddRuleTerm(probeResult.keyword, {
      category: 'ai_search_blocked',
      replacement: '',
      reason: probeResult.message,
      evidence_source: 'search_verified',
    })
    if (ok) {
      setProbeResult((prev) => (prev ? { ...prev, already_in_rules: true } : prev))
    }
  }

  return (
    <div className="rounded-lg border bg-card p-4 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          {compliance?.safe ? (
            <ShieldCheck className="size-4 text-emerald-600 dark:text-emerald-400 shrink-0" />
          ) : compliance ? (
            <ShieldAlert className="size-4 text-amber-600 dark:text-amber-400 shrink-0" />
          ) : (
            <ShieldCheck className="size-4 text-muted-foreground shrink-0" />
          )}
          <h2 className="text-sm font-semibold text-foreground">违禁词合规体检</h2>
          {complianceScore !== null && (
            <span
              className={cn(
                'rounded px-1.5 py-0.5 font-mono text-[11px] font-medium tabular-nums',
                compliance?.safe
                  ? 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300'
                  : 'bg-amber-500/15 text-amber-800 dark:text-amber-300'
              )}
            >
              {complianceScore} 分
            </span>
          )}
          {scanning && <Loader2 className="size-3.5 animate-spin text-muted-foreground" />}
        </div>

        <div className="flex items-center gap-1">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
            onClick={onOpenInsights}
          >
            <BookOpen className="size-3.5" />
            词库
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-7 px-2 text-xs"
            disabled={scanning || (!title.trim() && !description.trim())}
            onClick={onRescan}
          >
            重检
          </Button>
        </div>
      </div>

      {!compliance ? (
        <p className="text-xs leading-relaxed text-muted-foreground">
          输入商品标题或描述时自动实时扫描站外引流词、官方违禁词与闲鱼搜索屏蔽词。
        </p>
      ) : compliance.safe && compliance.hits.length === 0 ? (
        <div className="flex items-center gap-2 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-xs text-emerald-800 dark:text-emerald-300">
          <CheckCircle2 className="size-3.5 shrink-0" />
          <span>检测通过，未命中违禁词或搜索屏蔽词。</span>
        </div>
      ) : (
        <div className="space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-amber-500/40 bg-amber-500/12 px-3 py-2 text-xs">
            <span className="font-medium text-amber-900 dark:text-amber-200">
              发现 {compliance.hits.length} 处易限流或卡审词条
            </span>
            <Button
              type="button"
              size="sm"
              className="h-7 px-2.5 text-xs"
              onClick={onApplyAllSanitized}
            >
              一键替换全部
            </Button>
          </div>

          <div className="max-h-64 space-y-2 overflow-y-auto pr-0.5">
            {compliance.hits.map((hit, idx) => {
              const meta = getCategoryMeta(hit.category)
              const evMeta = getEvidenceMeta(hit.evidence_source)
              const displayWord = hit.matched_text || hit.word
              return (
                <div
                  key={`${hit.word}-${idx}`}
                  className="rounded-md border bg-muted/20 p-2.5 space-y-1.5 text-xs"
                >
                  <div className="flex flex-wrap items-center justify-between gap-1.5">
                    <span className="font-mono font-semibold text-destructive">
                      「{displayWord}」
                    </span>
                    <div className="flex items-center gap-1">
                      <Badge variant={evMeta.variant} className="text-[10px] px-1.5 py-0">
                        {evMeta.label}
                      </Badge>
                      <Badge variant={meta.variant} className="text-[10px] px-1.5 py-0">
                        {meta.label}
                      </Badge>
                    </div>
                  </div>
                  {(hit.reason || hit.suggestion) && (
                    <p className="text-[11px] leading-snug text-muted-foreground">
                      {hit.reason || hit.suggestion}
                    </p>
                  )}
                  <div className="flex items-center justify-between gap-2 pt-0.5">
                    <span className="text-muted-foreground truncate">
                      建议：
                      <strong className="text-foreground">
                        {hit.replacement ? `改为「${hit.replacement}」` : '移除'}
                      </strong>
                    </span>
                    <div className="flex items-center gap-1 shrink-0">
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        className="h-6 px-1.5 text-[11px]"
                        onClick={() => void onWhitelistTerm(hit.word)}
                      >
                        加白
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        className="h-6 px-2 text-[11px]"
                        onClick={() => onApplySingleReplacement(hit)}
                      >
                        {hit.replacement ? '替换' : '移除'}
                      </Button>
                    </div>
                  </div>
                </div>
              )
            })}
          </div>
        </div>
      )}

      {/* Collapsible Live Keyword Visibility Probe */}
      <div className="border-t pt-2.5">
        <button
          type="button"
          aria-expanded={probeOpen}
          onClick={() => setProbeOpen((v) => !v)}
          className="flex w-full items-center justify-between gap-2 py-0.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
        >
          <span className="flex items-center gap-1.5">
            <Radar className="size-3.5 shrink-0" />
            <span>真机搜索屏蔽探针</span>
          </span>
          {probeOpen ? (
            <ChevronDown className="size-3.5 shrink-0" />
          ) : (
            <ChevronRight className="size-3.5 shrink-0" />
          )}
        </button>

        {probeOpen && (
          <div className="mt-2.5 space-y-2">
            <div className="flex gap-1.5">
              <Input
                aria-label="真机搜索探针关键词"
                value={probeKeyword}
                onChange={(e) => setProbeKeyword(e.target.value)}
                onKeyDown={(e) => e.key === 'Enter' && void handleProbeKeyword()}
                placeholder="输入词条实测是否被闲鱼屏蔽…"
                className="h-8 text-xs"
              />
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-8 px-2.5 shrink-0 text-xs"
                disabled={probing}
                onClick={() => void handleProbeKeyword()}
              >
                {probing ? '探测中…' : '实测'}
              </Button>
            </div>

            {probeResult && (
              <div className="rounded-md border bg-muted/20 p-2.5 space-y-1.5 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono font-semibold truncate">{probeResult.keyword}</span>
                  <Badge
                    variant={
                      probeResult.verdict === 'blocked'
                        ? 'destructive'
                        : probeResult.verdict === 'shadow_filtered'
                          ? 'warning'
                          : 'success'
                    }
                  >
                    {probeResult.verdict === 'blocked'
                      ? '0结果屏蔽'
                      : probeResult.verdict === 'shadow_filtered'
                        ? '折叠限流'
                        : '正常曝光'}
                  </Badge>
                </div>
                <p className="text-[11px] text-muted-foreground">{probeResult.message}</p>
                {(probeResult.verdict === 'blocked' ||
                  probeResult.verdict === 'shadow_filtered') && (
                  <Button
                    type="button"
                    size="sm"
                    variant={probeResult.already_in_rules ? 'ghost' : 'secondary'}
                    className="h-7 text-[11px]"
                    disabled={probeResult.already_in_rules}
                    onClick={() => void handleAddProbeRule()}
                  >
                    <ShieldPlus className="size-3" />
                    {probeResult.already_in_rules ? '已在屏蔽词库' : '加入屏蔽词库'}
                  </Button>
                )}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
