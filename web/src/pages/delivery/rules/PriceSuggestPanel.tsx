import * as React from 'react'
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  Loader2,
  Sparkles,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice } from '@/lib/utils'
import type { PriceSuggestResponse } from '@/types/index'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export interface PriceSuggestPanelProps {
  defaultKeyword: string
  productName: string
  productId?: number
  costCny: number | null
  minProfitCny: number
  currentPrice: number
  onApply: (price: number) => void
}

export function PriceSuggestPanel({
  defaultKeyword,
  productName,
  productId,
  costCny,
  minProfitCny,
  currentPrice,
  onApply,
}: PriceSuggestPanelProps) {
  const { isLocked, runLocked } = useActionLock()
  const [keyword, setKeyword] = React.useState(defaultKeyword)
  const [touched, setTouched] = React.useState(false)
  const [loading, setLoading] = React.useState(false)
  const [result, setResult] = React.useState<PriceSuggestResponse | null>(null)
  const [peersOpen, setPeersOpen] = React.useState(false)

  React.useEffect(() => {
    if (!touched) {
      setKeyword(defaultKeyword)
    }
  }, [defaultKeyword, touched])

  const handleQuery = async () => {
    if (loading || isLocked('rule:price-suggest')) return
    const kw = (keyword || defaultKeyword).trim()
    if (!kw) {
      toast.warning('请先输入要查询的关键词')
      return
    }
    if (!keyword.trim()) {
      setKeyword(kw)
    }
    await runLocked('rule:price-suggest', async () => {
      setLoading(true)
      try {
        const res = await apiClient.suggestPrice({
          keyword: kw,
          product_name: productName.trim() || undefined,
          product_id: productId,
          cost_cny: costCny !== null && Number.isFinite(costCny) && costCny > 0 ? costCny : undefined,
          min_profit_cny: Number.isFinite(minProfitCny) && minProfitCny > 0 ? minProfitCny : undefined,
        })
        setResult(res)
        setPeersOpen(false)
      } catch (err) {
        toast.error(errorMessage(err, '同行参考定价查询失败'))
      } finally {
        setLoading(false)
      }
    })
  }

  const suggested = result?.suggested_price_cny ?? null
  const estimatedProfit =
    suggested !== null && costCny !== null && costCny > 0
      ? Math.round((suggested - costCny) * 100) / 100
      : result?.profit_at_suggested_cny ?? null
  const belowMinProfit =
    estimatedProfit !== null && minProfitCny > 0 && estimatedProfit < minProfitCny - 1e-6

  return (
    <div className="min-w-0 space-y-2.5 rounded-lg border bg-muted/20 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-xs font-medium text-foreground">参考定价 · 查闲鱼同行价</span>
        {result && result.source !== 'none' && (
          <Badge variant={result.source === 'ai' ? 'default' : 'secondary'} className="h-5 px-1.5 text-[11px]">
            {result.source === 'ai' ? 'AI 分析' : '同行统计'}
          </Badge>
        )}
      </div>

      <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
        <Input
          aria-label="同行比价关键词"
          value={keyword}
          onChange={(e) => {
            setTouched(true)
            setKeyword(e.target.value)
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              void handleQuery()
            }
          }}
          placeholder="输入商品关键词，如 adobe express 月卡"
          className="h-9 min-w-0 flex-1 bg-background text-xs"
        />
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="h-9 shrink-0 px-3 text-xs"
          disabled={loading}
          onClick={() => void handleQuery()}
        >
          {loading ? (
            <>
              <Loader2 className="mr-1.5 size-3.5 animate-spin" />
              查询中…
            </>
          ) : (
            <>
              <Sparkles className="mr-1.5 size-3.5 text-primary" />
              AI 查同行价
            </>
          )}
        </Button>
      </div>

      {!result ? (
        <p className="text-[11px] leading-relaxed text-muted-foreground">
          搜索闲鱼同类在售商品，结合你的进价给出建议售价，点「填入售价」一键带入。
        </p>
      ) : (
        <div className="space-y-2 pt-0.5">
          {suggested !== null && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-background px-3 py-2">
              <div className="min-w-0 space-y-0.5">
                <div className="flex flex-wrap items-baseline gap-2">
                  <span className="text-xs text-muted-foreground">建议售价</span>
                  <span className="text-base font-semibold tabular-nums text-foreground">
                    {formatPrice(suggested)}
                  </span>
                  {Math.abs(currentPrice - suggested) < 1e-6 && (
                    <span className="text-[11px] text-muted-foreground">（与当前售价一致）</span>
                  )}
                </div>
                {result.stats && (
                  <div className="text-[11px] text-muted-foreground tabular-nums">
                    同行 {result.sample_used} 家 · 常见价{' '}
                    {formatPrice(result.range_low_cny ?? result.stats.p25)}–
                    {formatPrice(result.range_high_cny ?? result.stats.p75)} · 中位{' '}
                    {formatPrice(result.stats.median)}
                  </div>
                )}
              </div>
              <Button
                type="button"
                size="sm"
                variant="secondary"
                className="h-8 shrink-0 px-3 text-xs"
                onClick={() => {
                  onApply(suggested)
                  toast.success(`已填入 ¥${suggested}，记得点保存`)
                }}
              >
                填入售价
              </Button>
            </div>
          )}

          {result.reason && (
            <p className="text-xs leading-relaxed text-foreground/90">{result.reason}</p>
          )}

          {estimatedProfit !== null && costCny !== null && costCny > 0 && (
            <p
              className={cn(
                'text-[11px] tabular-nums',
                belowMinProfit ? 'font-medium text-destructive' : 'text-muted-foreground'
              )}
            >
              按此价每单约赚 {formatPrice(estimatedProfit)}（进价 {formatPrice(costCny)}）
            </p>
          )}

          {result.warnings && result.warnings.length > 0 && (
            <div className="space-y-1.5">
              {result.warnings.map((w, idx) => (
                <Alert
                  key={idx}
                  className="border-amber-500/40 bg-amber-500/10 py-2 text-amber-950 dark:text-amber-200"
                >
                  <AlertTriangle className="size-3.5 text-amber-600 dark:text-amber-400" />
                  <AlertDescription className="text-xs leading-relaxed">{w}</AlertDescription>
                </Alert>
              ))}
            </div>
          )}

          {result.ai_notice && (
            <p className="text-[11px] leading-relaxed text-muted-foreground">{result.ai_notice}</p>
          )}

          {result.peers && result.peers.length > 0 && (
            <div className="border-t pt-1.5">
              <button
                type="button"
                aria-expanded={peersOpen}
                onClick={() => setPeersOpen((prev) => !prev)}
                className="inline-flex items-center gap-1 text-[11px] font-medium text-muted-foreground hover:text-foreground cursor-pointer"
              >
                {peersOpen ? (
                  <ChevronDown className="size-3.5 shrink-0" />
                ) : (
                  <ChevronRight className="size-3.5 shrink-0" />
                )}
                看同行明细（{result.peers.length}）
              </button>
              {peersOpen && (
                <div className="mt-2 max-h-48 space-y-1.5 overflow-y-auto pr-0.5">
                  {result.peers.map((peer, idx) => {
                    const p = peer.price_cny ?? peer.price
                    const href = peer.item_url || undefined
                    return (
                      <div
                        key={peer.item_id ?? idx}
                        className="flex items-center justify-between gap-2 rounded border bg-background px-2.5 py-1.5 text-xs"
                      >
                        {href ? (
                          <a
                            href={href}
                            target="_blank"
                            rel="noopener noreferrer"
                            className="flex min-w-0 flex-1 items-center gap-1 text-foreground hover:text-primary hover:underline"
                          >
                            <span className="truncate">{peer.title}</span>
                            <ExternalLink className="size-3 shrink-0 text-muted-foreground" />
                          </a>
                        ) : (
                          <span className="min-w-0 flex-1 truncate text-foreground">
                            {peer.title}
                          </span>
                        )}
                        <div className="flex shrink-0 items-center gap-2 tabular-nums">
                          <span className="font-semibold text-foreground">{formatPrice(p)}</span>
                          <span className="text-[11px] text-muted-foreground">
                            {peer.want_count ?? 0}人想要
                          </span>
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
