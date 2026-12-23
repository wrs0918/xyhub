import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Ban,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Info,
  Loader2,
  RefreshCw,
  ShieldAlert,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice } from '@/lib/utils'
import type { AutopilotOpportunity } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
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

const STATUS_FILTERS = [
  { key: 'all', label: '全部' },
  { key: 'candidate', label: '待上架候选' },
  { key: 'probation', label: '试水观察' },
  { key: 'listed', label: '已上架' },
  { key: 'rejected', label: '已拦截' },
  { key: 'blacklisted', label: '已拉黑' },
] as const

const RISK_LABEL: Record<string, { label: string; className: string }> = {
  safe: {
    label: '低风险',
    className: 'border-emerald-200 bg-emerald-50 text-emerald-700 dark:border-emerald-500/30 dark:bg-emerald-950/40 dark:text-emerald-300',
  },
  account: {
    label: '账号类(先试1件)',
    className: 'border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/40 dark:text-amber-300',
  },
  edu: {
    label: '教育权益(先试1件)',
    className: 'border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/40 dark:text-amber-300',
  },
  unknown: {
    label: '未分类(先试1件)',
    className: 'border-border bg-muted text-muted-foreground',
  },
}

const STATUS_META: Record<string, { label: string; className: string }> = {
  candidate: {
    label: '候选好货',
    className: 'border-blue-200 bg-blue-50 text-blue-700 dark:border-blue-500/30 dark:bg-blue-950/40 dark:text-blue-300',
  },
  probation: {
    label: '试水观察',
    className: 'border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/40 dark:text-amber-300',
  },
  listed: {
    label: '已上架',
    className: 'border-emerald-200 bg-emerald-50 text-emerald-700 dark:border-emerald-500/30 dark:bg-emerald-950/40 dark:text-emerald-300',
  },
  rejected: {
    label: '已拦截',
    className: 'border-border bg-muted text-muted-foreground',
  },
  blacklisted: {
    label: '已拉黑',
    className: 'border-rose-200 bg-rose-50 text-rose-700 dark:border-rose-500/30 dark:bg-rose-950/40 dark:text-rose-300',
  },
}

function ComplianceTag({ status }: { status: string }) {
  if (status === 'pass') {
    return (
      <span className="inline-flex items-center gap-1 text-xs text-emerald-700 dark:text-emerald-300">
        <CheckCircle2 className="size-3.5" />
        通过
      </span>
    )
  }
  if (status === 'warn') {
    return (
      <span className="inline-flex items-center gap-1 text-xs text-amber-700 dark:text-amber-300">
        <AlertTriangle className="size-3.5" />
        需改词
      </span>
    )
  }
  return (
    <span className="inline-flex items-center gap-1 text-xs text-rose-700 dark:text-rose-300">
      <Ban className="size-3.5" />
      拦截
    </span>
  )
}

function OpportunityBadges({ item }: { item: AutopilotOpportunity }) {
  const risk = RISK_LABEL[item.category_risk] ?? RISK_LABEL.unknown
  const st = STATUS_META[item.status] ?? STATUS_META.rejected
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      <Badge variant="outline" className={cn('text-[11px] font-medium', st.className)}>
        {st.label}
      </Badge>
      <Badge variant="outline" className={cn('text-[11px] font-normal', risk.className)}>
        {risk.label}
      </Badge>
    </div>
  )
}

function formatLocalTime(iso?: string | null): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '—'
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  })
}

export function AutolistPanel() {
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [statusFilter, setStatusFilter] = useState<string>('all')
  const [dailyCap, setDailyCap] = useState('2')
  const [onlineCap, setOnlineCap] = useState('25')
  const [minProfit, setMinProfit] = useState('5')
  const [minMargin, setMinMargin] = useState('30')
  const [ocrConfigOpen, setOcrConfigOpen] = useState(false)
  const [ocrBaseUrl, setOcrBaseUrl] = useState('')
  const [ocrModel, setOcrModel] = useState('')
  const [ocrApiKey, setOcrApiKey] = useState('')

  const oppsQuery = useQuery({
    queryKey: ['autopilot-opportunities', statusFilter],
    queryFn: () =>
      apiClient.getAutopilotOpportunities({
        status: statusFilter === 'all' ? undefined : statusFilter,
        limit: 100,
      }),
  })

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: apiClient.getSettings,
  })

  const settingsData = settingsQuery.data
  useEffect(() => {
    if (!settingsData) return
    setOcrBaseUrl(settingsData.image_ocr_base_url || '')
    setOcrModel(settingsData.image_ocr_model || '')
  }, [settingsData])

  const summary = oppsQuery.data?.summary
  const items = oppsQuery.data?.items ?? []
  const blacklistedCategories = oppsQuery.data?.blacklisted_categories ?? []

  useEffect(() => {
    if (!summary) return
    setDailyCap(String(summary.daily_cap))
    setOnlineCap(String(summary.online_cap))
    setMinProfit(String(summary.min_profit_cny))
    setMinMargin(String(summary.min_margin_pct))
  }, [summary])

  const toggleMutation = useMutation({
    mutationFn: (enabled: boolean) => apiClient.patchSettings({ autolist_enabled: enabled }),
    onSuccess: (updated) => {
      toast.success(
        updated.autolist_enabled
          ? '已开启自动扩品（仅在白天时段且未达上限时限速上架）'
          : '已暂停自动扩品，不影响订单同步与自动发货'
      )
      void queryClient.invalidateQueries({ queryKey: ['autopilot-opportunities'] })
      void queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '切换自动扩品开关失败')),
  })

  const saveParamsMutation = useMutation({
    mutationFn: () =>
      apiClient.patchSettings({
        autolist_daily_cap: Math.min(25, Math.max(1, Math.floor(Number(dailyCap) || 2))),
        autolist_online_cap: Math.min(50, Math.max(1, Math.floor(Number(onlineCap) || 25))),
        autolist_min_profit_cny: Math.max(0, Number(minProfit) || 0),
        autolist_min_margin_pct: Math.min(95, Math.max(0, Number(minMargin) || 0)),
      }),
    onSuccess: () => {
      toast.success('自动扩品参数已保存')
      void queryClient.invalidateQueries({ queryKey: ['autopilot-opportunities'] })
      void queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存自动扩品参数失败')),
  })

  const toggleRulesMutation = useMutation({
    mutationFn: (patch: { rules_autoclean_enabled?: boolean; rules_autogen_enabled?: boolean }) =>
      apiClient.patchSettings(patch),
    onSuccess: (_updated, vars) => {
      if (vars.rules_autogen_enabled !== undefined) {
        toast.success(
          vars.rules_autogen_enabled
            ? '已开启自动建规则与模板（扫描时限量生成，不盗图、不自动上架）'
            : '已关闭自动建规则与模板'
        )
      }
      if (vars.rules_autoclean_enabled !== undefined) {
        toast.success(
          vars.rules_autoclean_enabled
            ? '已开启孤儿规则自动清理（上游消失≥3次且超24h无绑定才归档/删除）'
            : '已关闭孤儿规则自动清理'
        )
      }
      void queryClient.invalidateQueries({ queryKey: ['autopilot-opportunities'] })
      void queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '更新规则自动化开关失败')),
  })

  const toggleImageGuardMutation = useMutation({
    mutationFn: (patch: {
      image_ocr_enabled?: boolean
      autolist_ai_image_fallback_enabled?: boolean
    }) => apiClient.patchSettings(patch),
    onSuccess: (_updated, vars) => {
      if (vars.image_ocr_enabled !== undefined) {
        toast.success(
          vars.image_ocr_enabled
            ? '已开启发布/重发前主图 OCR 合规扫描'
            : '已关闭主图 OCR 合规扫描'
        )
      }
      if (vars.autolist_ai_image_fallback_enabled !== undefined) {
        toast.success(
          vars.autolist_ai_image_fallback_enabled
            ? '已开启无本地图时的 AI 生图兜底'
            : '已关闭 AI 生图兜底'
        )
      }
      void queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '更新主图保护设置失败')),
  })

  const saveOcrConfigMutation = useMutation({
    mutationFn: () =>
      apiClient.patchSettings({
        image_ocr_base_url: ocrBaseUrl.trim(),
        image_ocr_model: ocrModel.trim(),
        ...(ocrApiKey.trim() ? { image_ocr_api_key: ocrApiKey.trim() } : {}),
      }),
    onSuccess: () => {
      setOcrApiKey('')
      toast.success('主图 OCR 模型配置已保存')
      void queryClient.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存主图 OCR 配置失败')),
  })

  const scanMutation = useMutation({
    mutationFn: () => apiClient.runAutopilotScan(),
    onSuccess: (res) => {
      const extra =
        (res.rules_created ?? 0) > 0 || (res.presets_created ?? 0) > 0
          ? `，新建规则 ${res.rules_created ?? 0} 条、模板 ${res.presets_created ?? 0} 份`
          : ''
      toast.success(
        `扫描完成：共 ${res.scanned} 个，候选 ${res.candidates} 个，拦截 ${res.rejected} 个${extra}`
      )
      void queryClient.invalidateQueries({ queryKey: ['autopilot-opportunities'] })
      void queryClient.invalidateQueries({ queryKey: ['products'] })
      void queryClient.invalidateQueries({ queryKey: ['listings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '扫描上游选品失败')),
  })

  if (oppsQuery.isLoading) {
    return (
      <div className="space-y-3">
        <Skeleton className="h-24 w-full rounded-lg" />
        <Skeleton className="h-64 w-full rounded-lg" />
      </div>
    )
  }

  const autolistEnabled = Boolean(summary?.autolist_enabled)
  const autoEnabled = Boolean(summary?.automation_enabled)

  return (
    <div className="space-y-4">
      {/* Control Card */}
      <section className="rounded-lg border border-border bg-card p-4 sm:p-5 space-y-4">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="space-y-1 min-w-0">
            <div className="flex flex-wrap items-center gap-2.5">
              <h2 className="text-sm font-semibold text-foreground">自动扩品飞轮</h2>
              <Badge
                variant="outline"
                className={cn(
                  'text-[11px] font-medium',
                  autolistEnabled
                    ? 'border-emerald-200 bg-emerald-50 text-emerald-700 dark:border-emerald-500/30 dark:bg-emerald-950/40 dark:text-emerald-300'
                    : 'border-border bg-muted text-muted-foreground'
                )}
              >
                {autolistEnabled ? '自动扩品：开启中' : '自动扩品：已暂停'}
              </Badge>
            </div>
            <p className="text-xs text-muted-foreground">
              每天自动从上游挑高净利合规好货，在 08:30–22:30 限速上架，与「主动增长实验」开关完全独立。
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-3 shrink-0">
            <div className="flex items-center gap-2">
              <Label htmlFor="autolist-switch" className="text-xs font-medium cursor-pointer">
                开启扩品
              </Label>
              <Switch
                id="autolist-switch"
                checked={autolistEnabled}
                disabled={toggleMutation.isPending}
                onCheckedChange={(checked) => toggleMutation.mutate(checked)}
                aria-label="自动扩品开关"
              />
            </div>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="min-h-9 px-3 text-xs font-medium"
              disabled={scanMutation.isPending}
              onClick={() => scanMutation.mutate()}
            >
              {scanMutation.isPending ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <RefreshCw className="size-3.5" />
              )}
              {scanMutation.isPending ? '扫描中…' : '立即扫描选品'}
            </Button>
          </div>
        </div>

        {/* Warning Banners */}
        {!autoEnabled && (
          <div className="flex items-start gap-2 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/40 dark:text-amber-300">
            <AlertTriangle className="size-4 shrink-0 mt-0.5" />
            <span>「24 小时自动发货」总开关当前已关闭，即使开启自动扩品也不会自动上架。</span>
          </div>
        )}
        {summary?.paused_reason && (
          <div className="flex items-start gap-2 rounded-md border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-950/40 dark:text-rose-300">
            <ShieldAlert className="size-4 shrink-0 mt-0.5" />
            <span>上次风控自动暂停原因：{summary.paused_reason}</span>
          </div>
        )}

        {/* Summary Counters */}
        <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
          <div className="rounded-md border border-border/70 bg-background/60 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">今日已上 / 剩余额度</div>
            <div className="mt-0.5 text-base font-semibold tabular-nums">
              {summary?.listed_today ?? 0} / {summary?.daily_cap ?? 2}
              <span className="ml-1.5 text-xs font-normal text-muted-foreground">
                (余 {summary?.remaining_today ?? Math.max(0, (summary?.daily_cap ?? 2) - (summary?.listed_today ?? 0))})
              </span>
            </div>
          </div>
          <div className="rounded-md border border-border/70 bg-background/60 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">在售商品数</div>
            <div className="mt-0.5 text-base font-semibold tabular-nums">
              {summary?.online_count ?? 0} / {summary?.online_cap ?? 25}
            </div>
          </div>
          <div className="rounded-md border border-border/70 bg-background/60 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">待上架候选</div>
            <div className="mt-0.5 text-base font-semibold tabular-nums">
              {summary?.candidate_count ?? 0}
            </div>
          </div>
          <div className="rounded-md border border-border/70 bg-background/60 px-3 py-2">
            <div className="text-[11px] text-muted-foreground">已拉黑品类</div>
            <div className="mt-0.5 text-base font-semibold tabular-nums">
              {summary?.blacklisted_categories_count ?? 0}
            </div>
          </div>
        </div>

        {/* Plain-Chinese Schedule, Criteria & Rule Automation Card (Req 3) */}
        <div className="grid gap-3 border-t border-border/60 pt-3 md:grid-cols-2">
          <div className="rounded-md border border-border/70 bg-muted/30 p-3 space-y-1.5 text-xs">
            <div className="flex items-center gap-1.5 font-medium text-foreground">
              <Info className="size-3.5 text-primary" />
              什么时候会自动扩品 & 选品硬标准
            </div>
            <p className="text-muted-foreground leading-relaxed">
              仅在 <strong className="text-foreground">08:30–22:30</strong> 自动扫货并限速上架，同一账号两次发品至少间隔 1 小时（随机抖动）。
              候选须同时满足：合规通过 + 上游实时有货 + 扣费与历史退款风险后净利 ≥ ¥{summary?.min_profit_cny ?? 5} 且毛利率 ≥ {summary?.min_margin_pct ?? 30}% + 同行有真实在售/想要信号 + 不在黑名单。
              账号/教育/未分类品类首件先「试水观察」，出单且无违规才放量。自动上架时会同时自动建好发货规则和商品模板。
            </p>
          </div>
          <div className="rounded-md border border-border/70 bg-muted/30 p-3 space-y-2 text-xs">
            <div className="flex items-center gap-1.5 font-medium text-foreground">
              <Clock className="size-3.5 text-primary" />
              实时排期与当前状态
            </div>
            <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground tabular-nums">
              <span>下次扫货：<strong className="text-foreground">{formatLocalTime(summary?.next_scan_at)}</strong></span>
              <span>最早上架：<strong className="text-foreground">{formatLocalTime(summary?.next_publish_earliest_at)}</strong></span>
            </div>
            {(summary?.blocked_reasons?.length ?? 0) > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {summary?.blocked_reasons?.map((r) => (
                  <Badge
                    key={r}
                    variant="outline"
                    className="border-amber-200 bg-amber-50/80 text-[11px] font-normal text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/30 dark:text-amber-300"
                  >
                    暂不可上：{r}
                  </Badge>
                ))}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-4 pt-1 border-t border-border/50">
              <div className="flex items-center gap-2">
                <Switch
                  id="rules-autogen-switch"
                  checked={Boolean(summary?.rules_autogen_enabled)}
                  disabled={toggleRulesMutation.isPending}
                  onCheckedChange={(checked) =>
                    toggleRulesMutation.mutate({ rules_autogen_enabled: checked })
                  }
                  aria-label="自动生成规则与模板开关"
                />
                <Label htmlFor="rules-autogen-switch" className="text-[11px] cursor-pointer">
                  扫描时自动建规则+模板（每批≤{summary?.rules_autogen_batch_cap ?? 20} / 上限{summary?.rules_autogen_total_cap ?? 200}）
                </Label>
              </div>
              <div className="flex items-center gap-2">
                <Switch
                  id="rules-autoclean-switch"
                  checked={summary?.rules_autoclean_enabled ?? true}
                  disabled={toggleRulesMutation.isPending}
                  onCheckedChange={(checked) =>
                    toggleRulesMutation.mutate({ rules_autoclean_enabled: checked })
                  }
                  aria-label="孤儿规则自动清理开关"
                />
                <Label htmlFor="rules-autoclean-switch" className="text-[11px] cursor-pointer">
                  自动清理孤儿规则
                </Label>
              </div>
            </div>
          </div>
        </div>

        {/* Image OCR Gate & AI Image Fallback Controls */}
        {(() => {
          const normBase = (raw?: string) =>
            (raw || '')
              .trim()
              .replace(/\/+$/, '')
              .replace(/\/(?:chat\/completions|models)$/i, '')
              .toLowerCase()
          const aiBaseNorm = normBase(settingsData?.ai_base_url)

          const ocrEnabled = Boolean(settingsData?.image_ocr_enabled)
          const ocrRawBase = (settingsData?.image_ocr_base_url || '').trim()
          const ocrEffBase = ocrRawBase || (settingsData?.ai_base_url || '').trim()
          const ocrEffModel = (settingsData?.image_ocr_model || settingsData?.ai_model || '').trim()
          const ocrCanInheritKey =
            !ocrRawBase || (aiBaseNorm !== '' && normBase(ocrRawBase) === aiBaseNorm)
          const ocrHasKey = Boolean(
            settingsData?.image_ocr_api_key_set || (ocrCanInheritKey && settingsData?.ai_api_key_set)
          )
          const ocrConfigured = Boolean(ocrEffBase && ocrEffModel && ocrHasKey)

          const imgFallbackEnabled =
            settingsData?.autolist_ai_image_fallback_enabled ?? true
          const imgGenRawBase = (settingsData?.image_gen_base_url || '').trim()
          const imgGenEffBase = imgGenRawBase || (settingsData?.ai_base_url || '').trim()
          const imgGenModel = (settingsData?.image_gen_model || '').trim()
          const imgGenCanInheritKey =
            !imgGenRawBase || (aiBaseNorm !== '' && normBase(imgGenRawBase) === aiBaseNorm)
          const imgGenHasKey = Boolean(
            settingsData?.image_gen_api_key_set ||
              (imgGenCanInheritKey && settingsData?.ai_api_key_set)
          )
          const imgGenConfigured = Boolean(imgGenEffBase && imgGenModel && imgGenHasKey)
          return (
            <div className="rounded-md border border-border/70 bg-muted/20 p-3 space-y-2.5 text-xs">
              <div className="grid gap-3 md:grid-cols-2">
                <div className="flex items-start justify-between gap-3 rounded-md border border-border/60 bg-background px-3 py-2.5">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Label
                        htmlFor="autolist-image-ocr-switch"
                        className="text-xs font-medium cursor-pointer"
                      >
                        发布/重发前主图 OCR 合规扫描
                      </Label>
                      {ocrEnabled ? (
                        ocrConfigured ? (
                          <StatusBadge tone="success" label="已启用" dot />
                        ) : (
                          <StatusBadge tone="warning" label="待配视觉模型" dot />
                        )
                      ) : (
                        <StatusBadge tone="neutral" label="未开启" />
                      )}
                    </div>
                    <p className="text-[11px] text-muted-foreground leading-relaxed">
                      上架与重发前识别图片二维码、微信/QQ 联系方式与红线文字，拦截后自动阻止发布。
                    </p>
                    <button
                      type="button"
                      className="inline-flex items-center gap-1 text-[11px] font-medium text-primary hover:underline cursor-pointer"
                      aria-expanded={ocrConfigOpen}
                      onClick={() => setOcrConfigOpen((v) => !v)}
                    >
                      {ocrConfigOpen ? (
                        <ChevronDown className="size-3" />
                      ) : (
                        <ChevronRight className="size-3" />
                      )}
                      {ocrConfigOpen ? '收起 OCR 模型接口设置' : '配置独立视觉 OCR 模型（可选）'}
                    </button>
                  </div>
                  <Switch
                    id="autolist-image-ocr-switch"
                    checked={ocrEnabled}
                    disabled={isLocked('settings:image-ocr')}
                    aria-label="主图 OCR 合规扫描开关"
                    onCheckedChange={(checked) => {
                      void runLocked('settings:image-ocr', () =>
                        toggleImageGuardMutation.mutateAsync({ image_ocr_enabled: checked })
                      )
                    }}
                  />
                </div>

                <div className="flex items-start justify-between gap-3 rounded-md border border-border/60 bg-background px-3 py-2.5">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Label
                        htmlFor="autolist-ai-image-fallback-switch"
                        className="text-xs font-medium cursor-pointer"
                      >
                        无本地图时启用 AI 生图兜底
                      </Label>
                      {!imgFallbackEnabled ? (
                        <StatusBadge tone="neutral" label="已关闭" />
                      ) : imgGenConfigured ? (
                        <StatusBadge tone="success" label="生图模型就绪" dot />
                      ) : (
                        <StatusBadge tone="warning" label="未配生图模型" />
                      )}
                    </div>
                    <p className="text-[11px] text-muted-foreground leading-relaxed">
                      仅当商品无本地预设图且上游抓图失败时自动生成合规主图，生成后仍会经过合规校验。
                    </p>
                  </div>
                  <Switch
                    id="autolist-ai-image-fallback-switch"
                    checked={imgFallbackEnabled}
                    disabled={isLocked('settings:ai-img-fallback')}
                    aria-label="AI 生图兜底开关"
                    onCheckedChange={(checked) => {
                      void runLocked('settings:ai-img-fallback', () =>
                        toggleImageGuardMutation.mutateAsync({
                          autolist_ai_image_fallback_enabled: checked,
                        })
                      )
                    }}
                  />
                </div>
              </div>

              {ocrConfigOpen && (
                <div className="grid gap-3 rounded-md border border-border/60 bg-background p-3 sm:grid-cols-3">
                  <div className="min-w-0 space-y-1">
                    <Label htmlFor="ocr-base-url" className="text-[11px]">
                      视觉接口地址 (留空继承 AI 接口)
                    </Label>
                    <Input
                      id="ocr-base-url"
                      spellCheck={false}
                      autoComplete="off"
                      className="h-8 text-xs font-mono"
                      placeholder="https://api.openai.com/v1"
                      value={ocrBaseUrl}
                      onChange={(e) => setOcrBaseUrl(e.target.value)}
                    />
                  </div>
                  <div className="min-w-0 space-y-1">
                    <Label htmlFor="ocr-model" className="text-[11px]">
                      视觉模型名称 (留空继承 AI 模型)
                    </Label>
                    <Input
                      id="ocr-model"
                      spellCheck={false}
                      autoComplete="off"
                      className="h-8 text-xs font-mono"
                      placeholder="如：gpt-4o-mini / gemini-2.5-flash"
                      value={ocrModel}
                      onChange={(e) => setOcrModel(e.target.value)}
                    />
                  </div>
                  <div className="min-w-0 space-y-1">
                    <Label htmlFor="ocr-api-key" className="text-[11px]">
                      视觉 API Key {settingsData?.image_ocr_api_key_set ? '(已配置，留空不变)' : '(可选)'}
                    </Label>
                    <div className="flex items-center gap-2">
                      <Input
                        id="ocr-api-key"
                        type="password"
                        spellCheck={false}
                        autoComplete="off"
                        className="h-8 text-xs"
                        placeholder={settingsData?.image_ocr_api_key_set ? '••••••••' : '留空继承主 AI Key'}
                        value={ocrApiKey}
                        onChange={(e) => setOcrApiKey(e.target.value)}
                      />
                      <ActionLockButton
                        lockKey="settings:save-ocr-cfg"
                        size="sm"
                        className="h-8 shrink-0 px-3 text-xs"
                        externalLoading={saveOcrConfigMutation.isPending}
                        loadingText="保存中…"
                        onAction={() =>
                          runLocked('settings:save-ocr-cfg', () =>
                            saveOcrConfigMutation.mutateAsync()
                          )
                        }
                      >
                        保存
                      </ActionLockButton>
                    </div>
                  </div>
                </div>
              )}
            </div>
          )
        })()}

        {/* Inline Threshold Controls */}
        <div className="flex flex-wrap items-end gap-3 border-t border-border/60 pt-3">
          <div className="space-y-1">
            <Label htmlFor="al-daily-cap" className="text-[11px] text-muted-foreground">
              每日上限(件)
            </Label>
            <Input
              id="al-daily-cap"
              type="number"
              min={1}
              max={25}
              className="h-9 w-24 text-right tabular-nums"
              value={dailyCap}
              onChange={(e) => setDailyCap(e.target.value)}
            />
          </div>
          <div className="space-y-1">
            <Label htmlFor="al-online-cap" className="text-[11px] text-muted-foreground">
              在售上限(件)
            </Label>
            <Input
              id="al-online-cap"
              type="number"
              min={1}
              max={50}
              className="h-9 w-24 text-right tabular-nums"
              value={onlineCap}
              onChange={(e) => setOnlineCap(e.target.value)}
            />
          </div>
          <div className="space-y-1">
            <Label htmlFor="al-min-profit" className="text-[11px] text-muted-foreground">
              最低净利(¥)
            </Label>
            <Input
              id="al-min-profit"
              type="number"
              min={0}
              step="0.5"
              className="h-9 w-24 text-right tabular-nums"
              value={minProfit}
              onChange={(e) => setMinProfit(e.target.value)}
            />
          </div>
          <div className="space-y-1">
            <Label htmlFor="al-min-margin" className="text-[11px] text-muted-foreground">
              最低毛利率(%)
            </Label>
            <Input
              id="al-min-margin"
              type="number"
              min={0}
              max={95}
              className="h-9 w-24 text-right tabular-nums"
              value={minMargin}
              onChange={(e) => setMinMargin(e.target.value)}
            />
          </div>
          <Button
            type="button"
            size="sm"
            className="min-h-9 px-3.5 text-xs font-medium"
            disabled={saveParamsMutation.isPending}
            onClick={() => saveParamsMutation.mutate()}
          >
            {saveParamsMutation.isPending && <Loader2 className="size-3.5 animate-spin" />}
            保存参数
          </Button>
        </div>
      </section>

      {/* Blacklisted Categories Bar */}
      {blacklistedCategories.length > 0 && (
        <div className="rounded-lg border border-rose-200 bg-rose-50/70 px-4 py-2.5 text-xs text-rose-800 dark:border-rose-500/30 dark:bg-rose-950/30 dark:text-rose-200">
          <span className="font-semibold">已自动拉黑品类：</span>
          {blacklistedCategories.map((c) => `${c.category_key}（${c.reason}）`).join('、')}
        </div>
      )}

      {/* Filter Pills */}
      <div className="flex flex-wrap items-center gap-2">
        {STATUS_FILTERS.map((f) => {
          const active = statusFilter === f.key
          return (
            <button
              key={f.key}
              type="button"
              onClick={() => setStatusFilter(f.key)}
              className={cn(
                'min-h-9 rounded-md border px-3 text-xs font-medium transition-colors cursor-pointer',
                active
                  ? 'border-primary bg-primary text-primary-foreground'
                  : 'border-border bg-card text-foreground hover:bg-muted'
              )}
            >
              {f.label}
            </button>
          )
        })}
      </div>

      {/* Empty State */}
      {items.length === 0 ? (
        <div className="rounded-lg border border-dashed border-border bg-card px-6 py-10 text-center">
          <p className="text-sm font-medium text-foreground">暂无候选选品记录</p>
          <p className="mt-1 text-xs text-muted-foreground">
            请先在「自动发货 → 供货商」接入支持目录的上游，然后点击上方「立即扫描选品」。
          </p>
        </div>
      ) : (
        <>
          {/* Desktop Table */}
          <div className="hidden md:block rounded-lg border border-border bg-card overflow-x-auto">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>商品 / SKU</TableHead>
                  <TableHead>状态与风险</TableHead>
                  <TableHead className="text-right">成本 / 建议价</TableHead>
                  <TableHead className="text-right">净利 / 毛利率</TableHead>
                  <TableHead className="text-right">同行信号</TableHead>
                  <TableHead>合规</TableHead>
                  <TableHead className="text-right">总分</TableHead>
                  <TableHead>说明</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((item) => (
                  <TableRow key={item.id}>
                    <TableCell className="max-w-[260px]">
                      <div className="font-medium text-foreground truncate">{item.title}</div>
                      <div className="mt-0.5 text-[11px] text-muted-foreground font-mono truncate">
                        {item.supplier_name || `上游#${item.supplier_id}`} · {item.upstream_sku}
                      </div>
                    </TableCell>
                    <TableCell>
                      <OpportunityBadges item={item} />
                    </TableCell>
                    <TableCell className="text-right tabular-nums text-xs">
                      <div>¥{formatPrice(item.cost_cny)}</div>
                      <div className="text-muted-foreground">
                        {item.suggested_price_cny > 0 ? `→ ¥${formatPrice(item.suggested_price_cny)}` : '—'}
                      </div>
                    </TableCell>
                    <TableCell className="text-right tabular-nums text-xs">
                      <div
                        className={cn(
                          'font-medium',
                          item.est_net_profit_cny >= (summary?.min_profit_cny ?? 5)
                            ? 'text-emerald-700 dark:text-emerald-300'
                            : 'text-rose-700 dark:text-rose-300'
                        )}
                      >
                        ¥{formatPrice(item.est_net_profit_cny)}
                      </div>
                      <div className="text-muted-foreground">{item.est_margin_pct.toFixed(1)}%</div>
                    </TableCell>
                    <TableCell className="text-right tabular-nums text-xs">
                      <div>{item.peer_count} 家在售</div>
                      <div className="text-muted-foreground">{item.peer_want_sum} 人想要</div>
                    </TableCell>
                    <TableCell>
                      <ComplianceTag status={item.compliance_status} />
                    </TableCell>
                    <TableCell className="text-right font-semibold tabular-nums">
                      {item.score.toFixed(1)}
                    </TableCell>
                    <TableCell className="max-w-[260px] text-xs text-muted-foreground">
                      <div className={cn(item.image_fail_count && item.image_fail_count > 0 ? 'text-amber-700 dark:text-amber-300 font-medium' : '')}>
                        {item.eligibility_reason ||
                          (item.listed_item_id ? `已发链接 ${item.listed_item_id}` : item.reject_reason || '符合上架条件')}
                      </div>
                      {(item.product_id || item.preset_id) && (
                        <div className="mt-0.5 text-[11px] tabular-nums text-muted-foreground/90">
                          {item.product_id ? `规则 #${item.product_id}` : ''}
                          {item.product_id && item.preset_id ? ' · ' : ''}
                          {item.preset_id ? `模板 #${item.preset_id}` : ''}
                        </div>
                      )}
                      {item.score_breakdown && (
                        <div className="mt-0.5 text-[11px] tabular-nums text-muted-foreground/80">
                          利{item.score_breakdown.profit_score.toFixed(0)} / 需{item.score_breakdown.demand_score.toFixed(0)} / 合{item.score_breakdown.compliance_score.toFixed(0)} / 险{item.score_breakdown.risk_score.toFixed(0)}
                        </div>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>

          {/* Mobile Card Stack */}
          <div className="space-y-2.5 md:hidden">
            {items.map((item) => (
              <div key={item.id} className="rounded-lg border border-border bg-card p-3.5 space-y-2">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="text-sm font-medium text-foreground truncate">{item.title}</div>
                    <div className="text-[11px] font-mono text-muted-foreground truncate">
                      {item.supplier_name || `上游#${item.supplier_id}`} · {item.upstream_sku}
                    </div>
                  </div>
                  <div className="shrink-0 text-right">
                    <div className="text-[10px] text-muted-foreground">得分</div>
                    <div className="text-base font-semibold tabular-nums leading-none">
                      {item.score.toFixed(1)}
                    </div>
                  </div>
                </div>
                <OpportunityBadges item={item} />
                <div className="grid grid-cols-3 gap-2 text-xs pt-1 border-t border-border/60 tabular-nums">
                  <div>
                    <div className="text-[11px] text-muted-foreground">成本/建议价</div>
                    <div>
                      ¥{formatPrice(item.cost_cny)} / {item.suggested_price_cny > 0 ? `¥${formatPrice(item.suggested_price_cny)}` : '—'}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px] text-muted-foreground">净利/毛利率</div>
                    <div>
                      ¥{formatPrice(item.est_net_profit_cny)} ({item.est_margin_pct.toFixed(0)}%)
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px] text-muted-foreground">同行/合规</div>
                    <div className="flex items-center gap-1">
                      <span>{item.peer_count}家</span>
                      <ComplianceTag status={item.compliance_status} />
                    </div>
                  </div>
                </div>
                <p className={cn('text-[11px]', item.image_fail_count && item.image_fail_count > 0 ? 'text-amber-700 dark:text-amber-300 font-medium' : 'text-muted-foreground')}>
                  {item.eligibility_reason ||
                    (item.listed_item_id ? `已发链接：${item.listed_item_id}` : item.reject_reason || '符合上架条件')}
                  {(item.product_id || item.preset_id) && (
                    <span className="ml-1.5 tabular-nums">
                      ({[item.product_id ? `规则 #${item.product_id}` : '', item.preset_id ? `模板 #${item.preset_id}` : ''].filter(Boolean).join(' · ')})
                    </span>
                  )}
                </p>
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  )
}
