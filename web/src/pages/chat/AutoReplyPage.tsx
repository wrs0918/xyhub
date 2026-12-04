import { useMemo, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Bot,
  Edit3,
  Plus,
  Search,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import type { AutoReplyRule, AutoReplyRuleInput } from '@/types/index'
import { PageHeader } from '@/components/common/PageHeader'
import { EmptyState } from '@/components/common/EmptyState'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { Switch } from '@/components/ui/switch'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'

const MATCH_TYPE_LABELS: Record<AutoReplyRule['match_type'], string> = {
  contains: '包含关键词',
  exact: '精确匹配',
  regex: '正则表达式',
}

export function AutoReplyPage() {
  const queryClient = useQueryClient()
  const [searchText, setSearchText] = useState('')
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editingRule, setEditingRule] = useState<AutoReplyRule | null>(null)
  const [deletingRule, setDeletingRule] = useState<AutoReplyRule | null>(null)

  // Form fields
  const [name, setName] = useState('')
  const [keyword, setKeyword] = useState('')
  const [matchType, setMatchType] = useState<AutoReplyRule['match_type']>('contains')
  const [replyText, setReplyText] = useState('')
  const [accountScope, setAccountScope] = useState<string>('all')
  const [enabled, setEnabled] = useState(true)

  const rulesQuery = useQuery({
    queryKey: ['auto-reply-rules'],
    queryFn: () => apiClient.listRules(),
  })
  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })

  const rules = rulesQuery.data ?? []
  const accounts = accountsQuery.data ?? []

  const accountNameMap = useMemo(() => {
    const map = new Map<number, string>()
    accounts.forEach((a) => map.set(a.id, a.nickname || a.account_id))
    return map
  }, [accounts])

  const filteredRules = useMemo(() => {
    const kw = searchText.trim().toLowerCase()
    if (!kw) return rules
    return rules.filter((r) =>
      `${r.name} ${r.keyword} ${r.reply_text}`.toLowerCase().includes(kw)
    )
  }, [rules, searchText])

  const invalidateRules = () => {
    void queryClient.invalidateQueries({ queryKey: ['auto-reply-rules'] })
  }

  const saveMutation = useMutation({
    mutationFn: (payload: AutoReplyRuleInput) =>
      editingRule
        ? apiClient.patchRule(editingRule.id, payload)
        : apiClient.createRule(payload),
    onSuccess: () => {
      setDialogOpen(false)
      setEditingRule(null)
      invalidateRules()
      toast.success(editingRule ? '自动回复规则已更新' : '已新增自动回复规则')
    },
    onError: (err) => toast.error(errorMessage(err, '保存自动回复规则失败')),
  })

  const toggleMutation = useMutation({
    mutationFn: ({ id, next }: { id: number; next: boolean }) =>
      apiClient.patchRule(id, { enabled: next }),
    onSuccess: () => {
      invalidateRules()
      toast.success('规则状态已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '切换状态失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (id: number) => apiClient.deleteRule(id),
    onSuccess: () => {
      setDeletingRule(null)
      invalidateRules()
      toast.success('规则已删除')
    },
    onError: (err) => toast.error(errorMessage(err, '删除规则失败')),
  })

  const openCreateDialog = () => {
    setEditingRule(null)
    setName('')
    setKeyword('')
    setMatchType('contains')
    setReplyText('')
    setAccountScope('all')
    setEnabled(true)
    setDialogOpen(true)
  }

  const openEditDialog = (rule: AutoReplyRule) => {
    setEditingRule(rule)
    setName(rule.name)
    setKeyword(rule.keyword)
    setMatchType(rule.match_type || 'contains')
    setReplyText(rule.reply_text)
    setAccountScope(rule.account_id ? String(rule.account_id) : 'all')
    setEnabled(Boolean(rule.enabled))
    setDialogOpen(true)
  }

  const handleSubmit = () => {
    if (!name.trim() || !keyword.trim() || !replyText.trim()) {
      toast.warning('请完整填写规则名称、触发关键词和回复内容')
      return
    }
    saveMutation.mutate({
      name: name.trim(),
      keyword: keyword.trim(),
      match_type: matchType,
      reply_text: replyText.trim(),
      account_id: accountScope === 'all' ? null : Number(accountScope),
      enabled,
    })
  }

  return (
    <div className="space-y-5">
      <PageHeader
        title="关键词自动回复"
        description="买家咨询命中关键词时自动秒回，支持包含匹配、精确匹配与正则表达式"
        badge={<Badge variant="secondary">{rules.length} 条规则</Badge>}
        actions={
          <Button size="sm" onClick={openCreateDialog}>
            <Plus className="size-4" />
            新建回复规则
          </Button>
        }
      />

      <div className="relative max-w-sm">
        <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input
          value={searchText}
          onChange={(e) => setSearchText(e.target.value)}
          placeholder="搜索规则名称、关键词或回复内容…"
          className="pl-8"
        />
      </div>

      {rulesQuery.isLoading ? (
        <div className="space-y-2">
          {Array.from({ length: 5 }).map((_, i) => (
            <Skeleton key={i} className="h-14 w-full rounded-lg" />
          ))}
        </div>
      ) : filteredRules.length === 0 ? (
        <EmptyState
          icon={Bot}
          title="还没有自动回复规则"
          description="添加常见售前问答（如「在吗」「怎么发货」「质保」），7×24 小时提升转化率。"
          action={
            <Button size="sm" onClick={openCreateDialog}>
              <Plus className="size-4" />
              新建规则
            </Button>
          }
        />
      ) : (
        <div className="rounded-xl border bg-card">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>规则名称</TableHead>
                <TableHead>触发条件</TableHead>
                <TableHead>回复内容</TableHead>
                <TableHead>生效范围</TableHead>
                <TableHead>启用</TableHead>
                <TableHead className="text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {filteredRules.map((rule) => (
                <TableRow key={rule.id}>
                  <TableCell className="font-medium">{rule.name}</TableCell>
                  <TableCell>
                    <div className="flex items-center gap-1.5 flex-wrap">
                      <Badge variant="outline" className="text-[11px]">
                        {MATCH_TYPE_LABELS[rule.match_type] ?? rule.match_type}
                      </Badge>
                      <code className="rounded bg-muted px-1.5 py-0.5 text-xs font-mono">
                        {rule.keyword}
                      </code>
                    </div>
                  </TableCell>
                  <TableCell className="max-w-[320px]">
                    <p className="line-clamp-2 text-xs text-muted-foreground whitespace-pre-wrap">
                      {rule.reply_text}
                    </p>
                  </TableCell>
                  <TableCell>
                    <Badge variant="secondary">
                      {rule.account_id
                        ? accountNameMap.get(rule.account_id) || `账号 #${rule.account_id}`
                        : '全部账号'}
                    </Badge>
                  </TableCell>
                  <TableCell>
                    <Switch
                      checked={Boolean(rule.enabled)}
                      disabled={toggleMutation.isPending}
                      onCheckedChange={(next) =>
                        toggleMutation.mutate({ id: rule.id, next })
                      }
                    />
                  </TableCell>
                  <TableCell className="text-right">
                    <div className="flex items-center justify-end gap-1">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title="编辑规则"
                        onClick={() => openEditDialog(rule)}
                      >
                        <Edit3 className="size-4" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        title="删除规则"
                        className="text-muted-foreground hover:text-destructive"
                        onClick={() => setDeletingRule(rule)}
                      >
                        <Trash2 className="size-4" />
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}

      {/* Create / Edit Rule Dialog */}
      <Dialog open={dialogOpen} onOpenChange={setDialogOpen}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{editingRule ? '编辑自动回复规则' : '新建自动回复规则'}</DialogTitle>
            <DialogDescription>
              配置买家消息命中规则后的自动回复内容，需开启全局自动化引擎后生效。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            <div className="space-y-1.5">
              <Label htmlFor="rule-name">规则名称 *</Label>
              <Input
                id="rule-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例如：发货时效说明"
              />
            </div>

            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label>匹配方式</Label>
                <Select
                  value={matchType}
                  onValueChange={(v) => setMatchType(v as AutoReplyRule['match_type'])}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="contains">包含关键词 (contains)</SelectItem>
                    <SelectItem value="exact">精确匹配 (exact)</SelectItem>
                    <SelectItem value="regex">正则表达式 (regex)</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="space-y-1.5">
                <Label>生效账号</Label>
                <Select value={accountScope} onValueChange={setAccountScope}>
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">全部闲鱼账号</SelectItem>
                    {accounts.map((acc) => (
                      <SelectItem key={acc.id} value={String(acc.id)}>
                        {acc.nickname || acc.account_id}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="rule-keyword">触发关键词 *</Label>
              <Input
                id="rule-keyword"
                value={keyword}
                onChange={(e) => setKeyword(e.target.value)}
                placeholder={
                  matchType === 'regex'
                    ? '例如：在吗|怎么发|多久发'
                    : '例如：怎么发货'
                }
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="rule-reply">自动回复内容 *</Label>
              <Textarea
                id="rule-reply"
                rows={4}
                value={replyText}
                onChange={(e) => setReplyText(e.target.value)}
                placeholder="您好，直接拍下付款后系统 24 小时全自动秒发，无需等待人工~"
              />
            </div>

            <div className="flex items-center justify-between rounded-lg border px-3 py-2">
              <span className="text-sm font-medium">保存后立即启用</span>
              <Switch checked={enabled} onCheckedChange={setEnabled} />
            </div>
          </div>

          <DialogFooter>
            <Button variant="outline" onClick={() => setDialogOpen(false)}>
              取消
            </Button>
            <Button disabled={saveMutation.isPending} onClick={handleSubmit}>
              {saveMutation.isPending ? '保存中…' : '保存规则'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete Confirm */}
      <ConfirmDialog
        open={Boolean(deletingRule)}
        onOpenChange={(open) => !open && setDeletingRule(null)}
        title="确认删除自动回复规则？"
        description={
          deletingRule ? `将永久删除规则「${deletingRule.name}」。` : undefined
        }
        confirmLabel="确认删除"
        variant="destructive"
        loading={deleteMutation.isPending}
        onConfirm={() => {
          if (deletingRule) deleteMutation.mutate(deletingRule.id)
        }}
      />
    </div>
  )
}
