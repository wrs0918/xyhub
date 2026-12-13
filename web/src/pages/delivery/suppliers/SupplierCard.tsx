import {
  Activity,
  AlertCircle,
  BookOpen,
  CheckCircle2,
  Loader2,
  Pencil,
  RefreshCw,
  Trash2,
  Wallet,
} from 'lucide-react'
import { formatCurrency, formatDateTime } from '@/lib/utils'
import type { SupplierRecord } from '@/types/index'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Switch } from '@/components/ui/switch'
import { resolveTestBalance, type SupplierTestResult } from './supplierHelpers'

export interface SupplierCardProps {
  supplier: SupplierRecord
  testResult?: SupplierTestResult
  isTesting: boolean
  isLocked: (key: string) => boolean
  onToggleEnabled: (sup: SupplierRecord, next: boolean) => void
  onTestBalance: (sup: SupplierRecord) => void
  onReconcile: (sup: SupplierRecord) => void
  onOpenCatalog: (sup: SupplierRecord) => void
  onEdit: (sup: SupplierRecord) => void
  onDelete: (sup: SupplierRecord) => void
}

export function SupplierCard({
  supplier: sup,
  testResult: testRes,
  isTesting,
  isLocked,
  onToggleEnabled,
  onTestBalance,
  onReconcile,
  onOpenCatalog,
  onEdit,
  onDelete,
}: SupplierCardProps) {
  const supTone = !sup.enabled
    ? ('neutral' as const)
    : sup.last_status === 'ok'
      ? ('success' as const)
      : sup.last_status === 'error'
        ? ('danger' as const)
        : ('neutral' as const)
  const supLabel = !sup.enabled
    ? '已停用'
    : sup.last_status === 'ok'
      ? '状态正常'
      : sup.last_status === 'error'
        ? '连接异常'
        : '未检测'

  return (
    <Card className="flex flex-col justify-between">
      <CardHeader className="pb-3">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0 space-y-1">
            <div className="flex items-center gap-2 flex-wrap">
              <CardTitle className="text-base truncate">{sup.name}</CardTitle>
              <StatusBadge
                tone="neutral"
                label={sup.adapter_label || sup.adapter}
                className="text-[11px]"
              />
              <StatusBadge
                tone={supTone}
                dot={supTone === 'success' || supTone === 'danger'}
                label={supLabel}
                className="text-[11px]"
              />
            </div>
            <CardDescription className="truncate font-mono text-xs">{sup.base_url}</CardDescription>
          </div>
          <Switch
            checked={Boolean(sup.enabled)}
            disabled={isLocked(`sup:toggle:${sup.id}`) || isLocked(`sup:del:${sup.id}`)}
            onCheckedChange={(next) => onToggleEnabled(sup, next)}
            aria-label={`启用货源 ${sup.name}`}
          />
        </div>
      </CardHeader>

      <CardContent className="space-y-3 pb-3">
        <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/30 p-3 text-xs">
          <div>
            <div className="text-muted-foreground flex items-center gap-1">
              <Wallet className="size-3" /> 账户余额
            </div>
            <div className="mt-1 text-sm font-semibold tabular-nums">
              {sup.balance ? formatCurrency(sup.balance.amount, sup.balance.currency) : '—'}
            </div>
          </div>
          <div>
            <div className="text-muted-foreground">密钥状态</div>
            <div className="mt-1 font-medium">
              {sup.has_key ? (
                <span className="text-emerald-700 dark:text-emerald-400">已配置</span>
              ) : (
                <span className="text-amber-700 dark:text-amber-400">未配置</span>
              )}
            </div>
          </div>
          <div>
            <div className="text-muted-foreground">关联规则</div>
            <div className="mt-1 text-sm font-semibold tabular-nums">
              {sup.product_count ?? 0} 条
            </div>
          </div>
        </div>

        {sup.balance?.checked_at && (
          <div className="text-[11px] text-muted-foreground">
            上次查询余额：{formatDateTime(sup.balance.checked_at)}
          </div>
        )}

        {sup.last_error && (
          <Alert variant="destructive" className="py-2">
            <AlertCircle className="size-4" />
            <AlertDescription className="text-xs break-all">{sup.last_error}</AlertDescription>
          </Alert>
        )}

        {testRes &&
          testRes.ok !== false &&
          (() => {
            const bal = resolveTestBalance(testRes)
            return (
              <div className="flex items-center gap-1.5 rounded-md border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1.5 text-xs text-emerald-700 dark:text-emerald-400">
                <CheckCircle2 className="size-3.5 shrink-0" />
                <span>
                  测试通过
                  {bal ? ` · 余额 ${formatCurrency(bal.amount, bal.currency)}` : ''}
                  {testRes.latency_ms ? ` · ${testRes.latency_ms}ms` : ''}
                </span>
              </div>
            )
          })()}
      </CardContent>

      <CardFooter className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={isTesting || isLocked(`sup:test:${sup.id}`)}
            onClick={() => onTestBalance(sup)}
          >
            {isTesting || isLocked(`sup:test:${sup.id}`) ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Activity className="size-3.5" />
            )}
            测余额
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={isLocked(`sup:reconcile:${sup.id}`)}
            onClick={() => onReconcile(sup)}
            title="同步核对上游历史采购订单真实成本与进货价"
          >
            {isLocked(`sup:reconcile:${sup.id}`) ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <RefreshCw className="size-3.5" />
            )}
            对账成本
          </Button>
          {sup.capabilities?.catalog && (
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onClick={() => onOpenCatalog(sup)}
            >
              <BookOpen className="size-3.5" />
              浏览目录
            </Button>
          )}
        </div>
        <div className="flex items-center gap-1">
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={isLocked(`sup:del:${sup.id}`)}
            onClick={() => onEdit(sup)}
            title="编辑货源"
            aria-label={`编辑货源 ${sup.name}`}
          >
            <Pencil className="size-3.5" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            className="text-destructive hover:text-destructive"
            disabled={isLocked(`sup:del:${sup.id}`) || isLocked(`sup:toggle:${sup.id}`)}
            onClick={() => onDelete(sup)}
            title="删除货源"
            aria-label={`删除货源 ${sup.name}`}
          >
            <Trash2 className="size-3.5" />
          </Button>
        </div>
      </CardFooter>
    </Card>
  )
}
