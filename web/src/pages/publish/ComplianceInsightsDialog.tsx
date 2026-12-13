import { useMemo, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Loader2, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import type { ComplianceRule } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { getCategoryMeta, getEvidenceMeta } from './publishHelpers'

export interface ComplianceInsightsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  accountId: string
  onAddRuleTerm: (
    term: string,
    opts?: {
      category?: string
      replacement?: string
      reason?: string
      evidence_source?: string
    }
  ) => Promise<boolean>
  onWhitelistTerm: (term: string, reason?: string) => Promise<void>
  onRescanSilent: () => void
}

export function ComplianceInsightsDialog({
  open,
  onOpenChange,
  accountId,
  onAddRuleTerm,
  onWhitelistTerm,
  onRescanSilent,
}: ComplianceInsightsDialogProps) {
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const [insightsTab, setInsightsTab] = useState<'audit' | 'rules'>('audit')
  const [ruleSearch, setRuleSearch] = useState('')
  const [ruleModeFilter, setRuleModeFilter] = useState<'all' | 'rule' | 'whitelist'>('all')
  const [newRuleMode, setNewRuleMode] = useState<'rule' | 'whitelist'>('rule')
  const [newRuleTerm, setNewRuleTerm] = useState('')
  const [newRuleCategory, setNewRuleCategory] = useState('ai_search_blocked')
  const [newRuleReplacement, setNewRuleReplacement] = useState('')
  const [newRuleReason, setNewRuleReason] = useState('')
  const [savingRule, setSavingRule] = useState(false)

  const complianceRulesQuery = useQuery({
    queryKey: ['compliance-rules'],
    queryFn: () => apiClient.listComplianceRules('all'),
    enabled: open,
  })
  const auditInsightsQuery = useQuery({
    queryKey: ['compliance-audit-insights', accountId],
    queryFn: () =>
      apiClient.getComplianceAuditInsights(accountId ? Number(accountId) : undefined),
    enabled: open,
  })

  const filteredRules = useMemo(() => {
    const all = complianceRulesQuery.data ?? []
    const q = ruleSearch.trim().toLowerCase()
    return all.filter((r) => {
      if (ruleModeFilter !== 'all' && r.mode !== ruleModeFilter) return false
      if (!q) return true
      return (
        r.term.toLowerCase().includes(q) ||
        r.replacement.toLowerCase().includes(q) ||
        r.reason.toLowerCase().includes(q)
      )
    })
  }, [complianceRulesQuery.data, ruleSearch, ruleModeFilter])

  const handleCreateCustomRule = async () => {
    if (savingRule || isLocked('comp:create')) return
    if (!newRuleTerm.trim()) {
      toast.warning('请输入词条内容')
      return
    }
    await runLocked('comp:create', async () => {
      setSavingRule(true)
      try {
        await apiClient.upsertComplianceRule({
          term: newRuleTerm.trim(),
          mode: newRuleMode,
          category: newRuleMode === 'whitelist' ? 'custom' : newRuleCategory,
          replacement: newRuleMode === 'whitelist' ? '' : newRuleReplacement.trim(),
          reason: newRuleReason.trim(),
          evidence_source: 'custom',
        })
        toast.success(newRuleMode === 'whitelist' ? '已添加白名单' : '已添加屏蔽词规则')
        setNewRuleTerm('')
        setNewRuleReplacement('')
        setNewRuleReason('')
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        onRescanSilent()
      } catch (err) {
        toast.error(errorMessage(err, '保存规则失败'))
      } finally {
        setSavingRule(false)
      }
    })
  }

  const handleToggleRule = async (rule: ComplianceRule, enabled: boolean) => {
    await runLocked(`comp:toggle:${rule.id}`, async () => {
      try {
        await apiClient.patchComplianceRule(rule.id, { enabled })
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        onRescanSilent()
      } catch (err) {
        toast.error(errorMessage(err, '更新规则状态失败'))
      }
    })
  }

  const handleDeleteRule = async (rule: ComplianceRule) => {
    await runLocked(`comp:del:${rule.id}`, async () => {
      try {
        await apiClient.deleteComplianceRule(rule.id)
        toast.success(`已删除「${rule.term}」`)
        void queryClient.invalidateQueries({ queryKey: ['compliance-rules'] })
        onRescanSilent()
      } catch (err) {
        toast.error(errorMessage(err, '删除规则失败'))
      }
    })
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-3xl h-[85vh] max-h-[85vh] overflow-hidden flex flex-col">
        <DialogHeader>
          <DialogTitle className="text-base font-semibold">
            违禁词库与店内卡审洞察
          </DialogTitle>
          <DialogDescription className="text-xs">
            对比店内「在售」与「审核中」商品识别易卡审敏感词，并管理自定义替换词库与白名单。
          </DialogDescription>
        </DialogHeader>

        <Tabs
          value={insightsTab}
          onValueChange={(v) => setInsightsTab(v as 'audit' | 'rules')}
          className="flex-1 min-h-0 flex flex-col space-y-3"
        >
          <div className="flex items-center justify-between gap-2">
            <TabsList>
              <TabsTrigger value="audit">店内卡审诊断</TabsTrigger>
              <TabsTrigger value="rules">
                词库与白名单 ({complianceRulesQuery.data?.length ?? 0})
              </TabsTrigger>
            </TabsList>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 text-xs"
              onClick={() => {
                void auditInsightsQuery.refetch()
                void complianceRulesQuery.refetch()
              }}
            >
              <RefreshCw className="size-3.5" />
              刷新
            </Button>
          </div>

          <TabsContent value="audit" className="flex-1 min-h-0 overflow-y-auto space-y-4 pr-1">
            {auditInsightsQuery.isLoading ? (
              <div className="py-10 text-center text-xs text-muted-foreground">
                正在分析店内在售与审核中商品…
              </div>
            ) : auditInsightsQuery.data ? (
              <>
                <div className="grid grid-cols-3 gap-3">
                  <div className="rounded-lg border bg-card p-3">
                    <div className="text-[11px] text-muted-foreground">在售商品</div>
                    <div className="mt-1 text-xl font-semibold text-emerald-700 dark:text-emerald-300 tabular-nums">
                      {auditInsightsQuery.data.online_count}
                    </div>
                  </div>
                  <div className="rounded-lg border bg-card p-3">
                    <div className="text-[11px] text-muted-foreground">审核中</div>
                    <div className="mt-1 text-xl font-semibold text-amber-700 dark:text-amber-300 tabular-nums">
                      {auditInsightsQuery.data.auditing_count}
                    </div>
                  </div>
                  <div className="rounded-lg border bg-card p-3">
                    <div className="text-[11px] text-muted-foreground">已下架</div>
                    <div className="mt-1 text-xl font-semibold tabular-nums">
                      {auditInsightsQuery.data.offline_count}
                    </div>
                  </div>
                </div>

                <div className="space-y-2">
                  <div className="text-xs font-semibold">
                    审核中 / 命中敏感词商品 ({auditInsightsQuery.data.diagnosed_items.length})
                  </div>
                  {auditInsightsQuery.data.diagnosed_items.length === 0 ? (
                    <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                      当前没有卡在审核中或命中敏感词的商品
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {auditInsightsQuery.data.diagnosed_items.map((item) => (
                        <div
                          key={`${item.account_id}-${item.item_id}`}
                          className="rounded-lg border p-2.5 space-y-1.5 text-xs"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-medium truncate">{item.title}</span>
                            <div className="flex items-center gap-1.5 shrink-0">
                              <Badge
                                variant={item.status === 'auditing' ? 'warning' : 'secondary'}
                                className="text-[10px]"
                              >
                                {item.status === 'auditing' ? '审核中' : '已下架'}
                              </Badge>
                              <Badge variant="outline" className="text-[10px] tabular-nums">
                                {item.score} 分
                              </Badge>
                            </div>
                          </div>
                          {item.hits.length > 0 ? (
                            <div className="flex flex-wrap gap-1">
                              {item.hits.map((h, i) => (
                                <Badge key={i} variant="destructive" className="text-[10px]">
                                  {h.term || h.word} → {h.replacement || '删除'}
                                </Badge>
                              ))}
                            </div>
                          ) : (
                            <div className="text-[11px] text-muted-foreground">
                              未命中现有词库，建议结合下方候选词排查。
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>

                <div className="space-y-2">
                  <div className="text-xs font-semibold">
                    仅在「审核中」出现的新疑似卡审词 ({auditInsightsQuery.data.candidate_terms.length})
                  </div>
                  {auditInsightsQuery.data.candidate_terms.length === 0 ? (
                    <div className="rounded-lg border border-dashed py-4 text-center text-xs text-muted-foreground">
                      暂无新增疑似卡审词
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {auditInsightsQuery.data.candidate_terms.map((cand) => (
                        <div
                          key={cand.term}
                          className="flex flex-col gap-2 rounded-lg border p-2.5 sm:flex-row sm:items-center sm:justify-between"
                        >
                          <div className="min-w-0 space-y-0.5">
                            <div className="flex items-center gap-2">
                              <span className="font-mono text-xs font-semibold">
                                {cand.term}
                              </span>
                              <Badge variant="warning" className="text-[10px]">
                                审核中 {cand.auditing_count} 次 · 在售 0
                              </Badge>
                            </div>
                            {cand.sample_titles.length > 0 && (
                              <div className="truncate text-[11px] text-muted-foreground">
                                样例：{cand.sample_titles.join(' / ')}
                              </div>
                            )}
                          </div>
                          <div className="flex items-center gap-1.5 shrink-0">
                            <Button
                              type="button"
                              size="sm"
                              variant="secondary"
                              className="h-7 px-2 text-[11px]"
                              onClick={() =>
                                void onAddRuleTerm(cand.term, {
                                  category: 'exaggeration',
                                  replacement: '',
                                  reason: `店内卡审反推（审核中出现 ${cand.auditing_count} 次，在售 0 次）`,
                                  evidence_source: 'audit_learned',
                                })
                              }
                            >
                              加入屏蔽词库
                            </Button>
                            <Button
                              type="button"
                              size="sm"
                              variant="ghost"
                              className="h-7 px-2 text-[11px]"
                              onClick={() =>
                                void onWhitelistTerm(cand.term, '卡审反推确认误报加白')
                              }
                            >
                              加白名单
                            </Button>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </>
            ) : null}
          </TabsContent>

          <TabsContent value="rules" className="flex-1 min-h-0 flex flex-col space-y-3">
            <div className="rounded-lg border bg-muted/30 p-3 space-y-2">
              <div className="grid gap-2 sm:grid-cols-4 [&>*]:min-w-0">
                <Select
                  value={newRuleMode}
                  onValueChange={(v) => setNewRuleMode(v as 'rule' | 'whitelist')}
                >
                  <SelectTrigger aria-label="规则类型" className="h-8 text-xs bg-background">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="rule">屏蔽词规则</SelectItem>
                    <SelectItem value="whitelist">白名单短语</SelectItem>
                  </SelectContent>
                </Select>
                <Input
                  aria-label="新增词条"
                  value={newRuleTerm}
                  onChange={(e) => setNewRuleTerm(e.target.value)}
                  placeholder="词条（如 微信号 / 成品号）"
                  className="h-8 text-xs bg-background sm:col-span-2"
                />
                {newRuleMode === 'rule' ? (
                  <Select value={newRuleCategory} onValueChange={setNewRuleCategory}>
                    <SelectTrigger aria-label="敏感词分类" className="h-8 text-xs bg-background">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="ai_search_blocked">搜索屏蔽词</SelectItem>
                      <SelectItem value="exaggeration">夸大/卡审词</SelectItem>
                      <SelectItem value="traffic_diversion">站外引流</SelectItem>
                      <SelectItem value="redline">闲鱼违禁</SelectItem>
                    </SelectContent>
                  </Select>
                ) : (
                  <Button
                    type="button"
                    size="sm"
                    className="h-8 text-xs"
                    disabled={savingRule || isLocked('comp:create')}
                    onClick={() => void handleCreateCustomRule()}
                  >
                    {savingRule || isLocked('comp:create') ? (
                      <Loader2 className="size-3.5 animate-spin" />
                    ) : (
                      <Plus className="size-3.5" />
                    )}
                    添加白名单
                  </Button>
                )}
              </div>
              {newRuleMode === 'rule' && (
                <div className="grid gap-2 sm:grid-cols-4 [&>*]:min-w-0">
                  <Input
                    aria-label="安全替换词"
                    value={newRuleReplacement}
                    onChange={(e) => setNewRuleReplacement(e.target.value)}
                    placeholder="安全替换词（留空=直接删除）"
                    className="h-8 text-xs bg-background"
                  />
                  <Input
                    aria-label="原因说明"
                    value={newRuleReason}
                    onChange={(e) => setNewRuleReason(e.target.value)}
                    placeholder="原因说明（可选）"
                    className="h-8 text-xs bg-background sm:col-span-2"
                  />
                  <Button
                    type="button"
                    size="sm"
                    className="h-8 text-xs"
                    disabled={savingRule || isLocked('comp:create')}
                    onClick={() => void handleCreateCustomRule()}
                  >
                    {savingRule || isLocked('comp:create') ? (
                      <Loader2 className="size-3.5 animate-spin" />
                    ) : (
                      <Plus className="size-3.5" />
                    )}
                    添加规则
                  </Button>
                </div>
              )}
            </div>

            <div className="flex items-center gap-2">
              <Input
                aria-label="搜索违禁词条"
                value={ruleSearch}
                onChange={(e) => setRuleSearch(e.target.value)}
                placeholder="搜索词条、替换词或原因…"
                className="h-8 text-xs flex-1"
              />
              <Select
                value={ruleModeFilter}
                onValueChange={(v) => setRuleModeFilter(v as 'all' | 'rule' | 'whitelist')}
              >
                <SelectTrigger aria-label="过滤规则模式" className="h-8 w-28 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部</SelectItem>
                  <SelectItem value="rule">屏蔽词</SelectItem>
                  <SelectItem value="whitelist">白名单</SelectItem>
                </SelectContent>
              </Select>
            </div>

            <div className="flex-1 min-h-0 overflow-y-auto space-y-1.5 pr-1">
              {filteredRules.map((rule) => {
                const evMeta = getEvidenceMeta(rule.evidence_source)
                const catMeta = getCategoryMeta(rule.category)
                return (
                  <div
                    key={rule.id}
                    className="flex items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                  >
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="font-mono font-semibold">{rule.term}</span>
                        {rule.mode === 'whitelist' ? (
                          <Badge variant="success" className="text-[10px]">
                            白名单
                          </Badge>
                        ) : (
                          <>
                            <Badge variant={evMeta.variant} className="text-[10px]">
                              {evMeta.label}
                            </Badge>
                            <Badge variant={catMeta.variant} className="text-[10px]">
                              {catMeta.label}
                            </Badge>
                            <span className="text-[11px] text-muted-foreground">
                              → {rule.replacement || '直接删除'}
                            </span>
                          </>
                        )}
                      </div>
                      {rule.reason && (
                        <div className="truncate text-[11px] text-muted-foreground">
                          {rule.reason}
                        </div>
                      )}
                    </div>
                    <div className="flex items-center gap-2 shrink-0">
                      <Switch
                        aria-label={`启用词条 ${rule.term}`}
                        checked={rule.enabled}
                        disabled={
                          isLocked(`comp:toggle:${rule.id}`) || isLocked(`comp:del:${rule.id}`)
                        }
                        onCheckedChange={(checked) => void handleToggleRule(rule, checked)}
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        aria-label={`删除词条 ${rule.term}`}
                        className="h-7 w-7 p-0 text-muted-foreground hover:text-destructive"
                        disabled={
                          isLocked(`comp:del:${rule.id}`) || isLocked(`comp:toggle:${rule.id}`)
                        }
                        onClick={() => void handleDeleteRule(rule)}
                      >
                        {isLocked(`comp:del:${rule.id}`) ? (
                          <Loader2 className="size-3.5 animate-spin" />
                        ) : (
                          <Trash2 className="size-3.5" />
                        )}
                      </Button>
                    </div>
                  </div>
                )
              })}
              {filteredRules.length === 0 && (
                <div className="py-8 text-center text-xs text-muted-foreground">
                  未找到匹配的规则或白名单
                </div>
              )}
            </div>
          </TabsContent>
        </Tabs>
      </DialogContent>
    </Dialog>
  )
}
