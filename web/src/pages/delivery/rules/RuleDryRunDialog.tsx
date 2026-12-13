import * as React from 'react'
import { AlertTriangle, CheckCircle2, FlaskConical, Loader2, ShieldAlert } from 'lucide-react'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor, roundUpTo9 } from '@/lib/pricing'
import { cn, errorMessage, formatCurrency, formatPrice } from '@/lib/utils'
import type { DeliveryProduct } from '@/types/index'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { BLOCKED_REASON_MAP, type DryRunResult } from './ruleHelpers'

export interface RuleDryRunDialogProps {
  target: DeliveryProduct | null
  onClose: () => void
}

export function RuleDryRunDialog({ target, onClose }: RuleDryRunDialogProps) {
  const { isLocked, runLocked } = useActionLock()
  const [dryRunAmount, setDryRunAmount] = React.useState('')
  const [dryRunResult, setDryRunResult] = React.useState<DryRunResult | null>(null)
  const [dryRunLoading, setDryRunLoading] = React.useState(false)

  const runDryRun = React.useCallback(
    async (product: DeliveryProduct, customAmount?: number) => {
      if (isLocked(`rule:test:${product.id}`)) return
      await runLocked(`rule:test:${product.id}`, async () => {
        setDryRunLoading(true)
        setDryRunResult(null)
        try {
          const res = (await apiClient.testProductDelivery(
            product.id,
            customAmount
          )) as unknown as DryRunResult
          setDryRunResult(res)
        } catch (err) {
          setDryRunResult({ ok: false, error: errorMessage(err, '测试失败') })
        } finally {
          setDryRunLoading(false)
        }
      })
    },
    [isLocked, runLocked]
  )

  React.useEffect(() => {
    if (!target) return
    const initialAmount =
      target.listing_min_price_cny && target.listing_min_price_cny > 0
        ? target.listing_min_price_cny
        : target.upstream_cost_cny && target.upstream_cost_cny > 0
          ? roundUpTo9(
              (computeProfitFloor(target.upstream_cost_cny, target.min_profit_cny) ??
                target.upstream_cost_cny) + 2
            )
          : target.default_price_cny > 0
            ? target.default_price_cny
            : 19.9
    setDryRunAmount(String(initialAmount))
    setDryRunResult(null)
    void runDryRun(target, initialAmount)
    // Only trigger when target product identity changes
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target])

  return (
    <Dialog open={Boolean(target)} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base font-semibold">
            <FlaskConical className="size-4 text-muted-foreground" />
            测试发货（不扣库存、不扣货源余额）
          </DialogTitle>
          <DialogDescription className="text-xs">
            模拟买家拍下「{target?.name}」，预览实际下发的聊天消息与毛利校验结果。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          <div className="flex items-end gap-2">
            <div className="flex-1 space-y-1">
              <Label htmlFor="dryrun-amount" className="text-xs">
                模拟订单付款金额 (¥)
              </Label>
              <Input
                id="dryrun-amount"
                type="number"
                step="0.01"
                className="h-9 tabular-nums"
                value={dryRunAmount}
                onChange={(e) => setDryRunAmount(e.target.value)}
              />
            </div>
            <Button
              type="button"
              size="sm"
              className="h-9"
              disabled={dryRunLoading || !target || isLocked(`rule:test:${target.id}`)}
              onClick={() => {
                if (target) {
                  void runDryRun(target, dryRunAmount.trim() ? Number(dryRunAmount) : undefined)
                }
              }}
            >
              {dryRunLoading || (target ? isLocked(`rule:test:${target.id}`) : false) ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <FlaskConical className="size-3.5" />
              )}
              重新测试
            </Button>
          </div>

          {dryRunLoading ? (
            <div className="space-y-2 py-4">
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-24 w-full" />
            </div>
          ) : dryRunResult ? (
            <div className="space-y-3">
              {dryRunResult.blocked ? (
                <Alert variant="destructive">
                  <ShieldAlert className="size-4" />
                  <AlertTitle>已触发风控保护拦截（未扣费）</AlertTitle>
                  <AlertDescription className="text-xs">
                    {BLOCKED_REASON_MAP[dryRunResult.blocked_reason || ''] ||
                      dryRunResult.blocked_reason ||
                      dryRunResult.error ||
                      dryRunResult.message ||
                      '触发保护策略'}
                  </AlertDescription>
                </Alert>
              ) : dryRunResult.ok === false ? (
                <Alert variant="destructive">
                  <AlertTriangle className="size-4" />
                  <AlertTitle>测试未通过</AlertTitle>
                  <AlertDescription className="text-xs">
                    {dryRunResult.error || dryRunResult.message || '请检查卡密库存或货源配置'}
                  </AlertDescription>
                </Alert>
              ) : (
                <Alert className="border-emerald-500/35 bg-emerald-500/10 text-emerald-800 dark:text-emerald-300">
                  <CheckCircle2 className="size-4 text-emerald-600" />
                  <AlertTitle>测试通过（花费 ¥0）</AlertTitle>
                  <AlertDescription className="text-xs">
                    {dryRunResult.message ||
                      '发货内容校验正常，绑定商品后买家付款即可自动收到下方消息。'}
                  </AlertDescription>
                </Alert>
              )}

              {dryRunResult.available !== undefined && (
                <div className="grid grid-cols-2 gap-2 rounded-lg border bg-muted/25 p-3 text-xs">
                  <div>
                    <div className="text-muted-foreground">当前可用卡密</div>
                    <div className="mt-1 font-semibold text-emerald-700 dark:text-emerald-400 tabular-nums">
                      {dryRunResult.available} 个（测试未扣减）
                    </div>
                  </div>
                  <div>
                    <div className="text-muted-foreground">已过期自动排除</div>
                    <div className="mt-1 font-semibold tabular-nums">
                      {dryRunResult.expired ?? 0} 个
                    </div>
                  </div>
                </div>
              )}

              {(dryRunResult.upstream ||
                dryRunResult.cost_cny !== undefined ||
                dryRunResult.margin_cny !== undefined) &&
                (() => {
                  const resolvedCostCny =
                    dryRunResult.cost_cny ??
                    dryRunResult.upstream?.price_cny ??
                    dryRunResult.upstream?.cost_cny ??
                    null
                  return (
                    <div className="grid grid-cols-3 gap-2 rounded-lg border bg-muted/25 p-3 text-xs">
                      <div>
                        <div className="text-muted-foreground">进货成本</div>
                        <div className="mt-1 font-semibold tabular-nums">
                          {resolvedCostCny !== null ? formatPrice(resolvedCostCny) : '—'}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">预计单笔毛利</div>
                        <div
                          className={cn(
                            'mt-1 font-semibold tabular-nums',
                            (dryRunResult.margin_cny ?? 0) < 0
                              ? 'text-destructive'
                              : 'text-emerald-700 dark:text-emerald-400'
                          )}
                        >
                          {dryRunResult.margin_cny !== null &&
                          dryRunResult.margin_cny !== undefined
                            ? formatPrice(dryRunResult.margin_cny)
                            : '—'}
                        </div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">货源账户余额</div>
                        <div className="mt-1 font-semibold tabular-nums">
                          {dryRunResult.balance && dryRunResult.balance.amount !== undefined
                            ? formatCurrency(
                                dryRunResult.balance.amount,
                                dryRunResult.balance.currency || 'USD'
                              )
                            : '—'}
                        </div>
                      </div>
                    </div>
                  )
                })()}

              {dryRunResult.warnings && dryRunResult.warnings.length > 0 && (
                <Alert className="border-amber-500/40 bg-amber-500/10 py-2 text-amber-800 dark:text-amber-300">
                  <AlertTriangle className="size-4 text-amber-600" />
                  <AlertDescription className="text-xs">
                    {dryRunResult.warnings.join('；')}
                  </AlertDescription>
                </Alert>
              )}

              {(dryRunResult.sample_content || dryRunResult.preview) && (
                <div className="space-y-1">
                  <div className="text-xs font-medium text-muted-foreground">买家私信交付预览</div>
                  <pre className="max-h-44 overflow-auto rounded-lg border bg-muted/35 p-3 text-xs leading-relaxed whitespace-pre-wrap break-words">
                    {dryRunResult.sample_content || dryRunResult.preview}
                  </pre>
                </div>
              )}
            </div>
          ) : null}
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" size="sm" onClick={onClose}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
