import * as React from 'react'
import { RotateCcw } from 'lucide-react'
import { StatusBadge } from '@/components/common/StatusBadge'
import { cn, formatCurrency, formatPercent, formatPrice } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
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

interface ChannelCalcSpec {
  id: string
  name: string
  subtitle: string
  feeRate: number
  feeCapCny: number | null
  defaultPriceMultiplier: number
}

const CHANNELS: ChannelCalcSpec[] = [
  {
    id: 'xianyu',
    name: '闲鱼',
    subtitle: '0.6% 平台技术服务费（单笔最高 ¥60 封顶）',
    feeRate: 0.006,
    feeCapCny: 60,
    defaultPriceMultiplier: 1.5,
  },
  {
    id: 'weidian',
    name: '微信私域 / 微店',
    subtitle: '约 0.6% 支付通道费，配合自助提卡码复购零佣金',
    feeRate: 0.006,
    feeCapCny: null,
    defaultPriceMultiplier: 1.6,
  },
  {
    id: 'sellauth',
    name: 'SellAuth 海外独立站',
    subtitle: '0% 平台抽成（仅支付网关费，适合外币收款）',
    feeRate: 0,
    feeCapCny: null,
    defaultPriceMultiplier: 1.9,
  },
  {
    id: 'ggsel',
    name: 'GGSel / Digiseller',
    subtitle: '约 12% 平台佣金（海外数字商品客单价溢价较高）',
    feeRate: 0.12,
    feeCapCny: null,
    defaultPriceMultiplier: 2.1,
  },
]

export function ProfitCalculator() {
  const [costCurrency, setCostCurrency] = React.useState<'CNY' | 'USD'>('CNY')
  const [costAmount, setCostAmount] = React.useState('12')
  const [fxRate, setFxRate] = React.useState('7.25')
  const [riskType, setRiskType] = React.useState<'none' | 'code' | 'account'>('code')
  const [targetMarginPct, setTargetMarginPct] = React.useState('30')

  const [pricesCny, setPricesCny] = React.useState<Record<string, string>>({
    xianyu: '25',
    weidian: '28',
    sellauth: '35',
    ggsel: '39',
  })

  const fx = Math.max(0.1, Number(fxRate) || 7.25)
  const rawCost = Math.max(0, Number(costAmount) || 0)
  const costCny = costCurrency === 'USD' ? rawCost * fx : rawCost
  const riskRate = riskType === 'account' ? 0.15 : riskType === 'code' ? 0.05 : 0

  const rows = React.useMemo(() => {
    return CHANNELS.map((ch) => {
      const priceCny = Math.max(0, Number(pricesCny[ch.id]) || 0)
      const rawFee = priceCny * ch.feeRate
      const feeCny = ch.feeCapCny !== null ? Math.min(rawFee, ch.feeCapCny) : rawFee
      const riskReserveCny = priceCny * riskRate
      const netProfitCny = priceCny - costCny - feeCny - riskReserveCny
      const marginPct = priceCny > 0 ? (netProfitCny / priceCny) * 100 : 0

      const targetM = Math.min(0.85, Math.max(0, (Number(targetMarginPct) || 0) / 100))
      const denom = 1 - ch.feeRate - riskRate - targetM
      const minSuggestedPrice = denom > 0.05 ? costCny / denom : null

      return {
        ...ch,
        priceCny,
        priceUsd: priceCny / fx,
        feeCny,
        riskReserveCny,
        netProfitCny,
        netProfitUsd: netProfitCny / fx,
        marginPct,
        minSuggestedPrice,
      }
    })
  }, [pricesCny, costCny, riskRate, fx, targetMarginPct])

  const bestChannelId = React.useMemo(() => {
    let best = rows[0]
    for (const r of rows) {
      if (r.netProfitCny > (best?.netProfitCny ?? -Infinity)) {
        best = r
      }
    }
    return best && best.netProfitCny > 0 ? best.id : null
  }, [rows])

  const applySuggestedPrices = () => {
    const next: Record<string, string> = {}
    for (const r of rows) {
      const val = r.minSuggestedPrice ?? costCny * r.defaultPriceMultiplier
      next[r.id] = String(Math.max(1, Math.ceil(val)))
    }
    setPricesCny(next)
  }

  const resetDefaults = () => {
    setCostCurrency('CNY')
    setCostAmount('12')
    setFxRate('7.25')
    setRiskType('code')
    setTargetMarginPct('30')
    setPricesCny({ xianyu: '25', weidian: '28', sellauth: '35', ggsel: '39' })
  }

  return (
    <div className="space-y-4">
      <div className="grid gap-4 lg:grid-cols-3">
        {/* Parameters Card */}
        <section className="rounded-lg border border-border bg-card lg:col-span-2">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 px-5 py-3.5">
            <div>
              <h2 className="text-sm font-semibold text-foreground">成本与定价参数</h2>
              <p className="text-xs text-muted-foreground">
                综合拿货成本、渠道佣金与售后损耗，测算各销售渠道单笔实际净利。
              </p>
            </div>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 text-xs"
              onClick={resetDefaults}
            >
              <RotateCcw className="size-3.5" />
              重置示例
            </Button>
          </div>

          <div className="space-y-4 p-5">
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="calc-currency" className="text-xs">
                  成本币种
                </Label>
                <Select
                  value={costCurrency}
                  onValueChange={(v) => setCostCurrency(v as 'CNY' | 'USD')}
                >
                  <SelectTrigger id="calc-currency" className="h-9">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="CNY">人民币 (¥)</SelectItem>
                    <SelectItem value="USD">美元 ($)</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="calc-cost" className="text-xs">
                  单件拿货成本 ({costCurrency === 'CNY' ? '¥' : '$'})
                </Label>
                <Input
                  id="calc-cost"
                  type="number"
                  step="0.1"
                  min="0"
                  className="h-9 tabular-nums"
                  value={costAmount}
                  onChange={(e) => setCostAmount(e.target.value)}
                />
              </div>

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="calc-fx" className="text-xs">
                  USD / CNY 汇率
                </Label>
                <Input
                  id="calc-fx"
                  type="number"
                  step="0.01"
                  min="1"
                  className="h-9 tabular-nums"
                  value={fxRate}
                  onChange={(e) => setFxRate(e.target.value)}
                />
              </div>

              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="calc-risk" className="text-xs">
                  商品类型与损耗预留
                </Label>
                <Select
                  value={riskType}
                  onValueChange={(v) => setRiskType(v as 'none' | 'code' | 'account')}
                >
                  <SelectTrigger id="calc-risk" className="h-9">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">资料 / 网盘（0% 损耗）</SelectItem>
                    <SelectItem value="code">激活码 / 卡密（5% 预留）</SelectItem>
                    <SelectItem value="account">成品账号（15% 售后预留）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-border bg-muted/25 px-3.5 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-4 text-muted-foreground">
                <span>
                  折合人民币成本：
                  <strong className="text-foreground tabular-nums">{formatPrice(costCny)}</strong>
                </span>
                <span>
                  售后风险预留：
                  <strong className="text-foreground tabular-nums">
                    {Math.round(riskRate * 100)}%
                  </strong>
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Label htmlFor="calc-target-margin" className="text-xs text-muted-foreground">
                  目标净利率
                </Label>
                <Input
                  id="calc-target-margin"
                  type="number"
                  min="5"
                  max="80"
                  value={targetMarginPct}
                  onChange={(e) => setTargetMarginPct(e.target.value)}
                  className="h-8 w-16 bg-background text-center text-xs tabular-nums"
                />
                <span className="text-muted-foreground">%</span>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-8 text-xs"
                  onClick={applySuggestedPrices}
                >
                  按目标利润率推算售价
                </Button>
              </div>
            </div>
          </div>
        </section>

        {/* Highest Net Profit Summary Card */}
        <section className="flex flex-col justify-between rounded-lg border border-border bg-card p-5">
          <div className="space-y-1">
            <div className="text-xs font-medium text-muted-foreground">单笔最高净利渠道</div>
            {bestChannelId ? (
              (() => {
                const best = rows.find((r) => r.id === bestChannelId)!
                return (
                  <div className="space-y-3 pt-1">
                    <div className="flex items-center gap-2">
                      <span className="text-sm font-semibold text-foreground">{best.name}</span>
                      <StatusBadge tone="success" label="最优净利" />
                    </div>
                    <div className="text-2xl font-semibold tracking-tight tabular-nums text-emerald-700 dark:text-emerald-400">
                      +{formatPrice(best.netProfitCny)}
                    </div>
                    <div className="space-y-1 border-t border-border/60 pt-2.5 text-xs text-muted-foreground tabular-nums">
                      <div>净利率：{formatPercent(best.marginPct)}</div>
                      <div>
                        渠道手续费 {formatPrice(best.feeCny)} · 售后预留{' '}
                        {formatPrice(best.riskReserveCny)}
                      </div>
                    </div>
                  </div>
                )
              })()
            ) : (
              <div className="mt-2 rounded-md border border-destructive/30 bg-destructive/[0.06] p-3 text-xs text-destructive">
                当前设定售价低于综合成本（处于亏损区间），请上调售价或点击左侧推算建议售价。
              </div>
            )}
          </div>

          <p className="mt-4 text-[11px] leading-relaxed text-muted-foreground">
            注：闲鱼技术服务费率为 0.6%，成品账号类商品建议保留 15% 换号准备金以反映真实落袋净利。
          </p>
        </section>
      </div>

      {/* Mobile Cards */}
      <div className="space-y-3 md:hidden">
        {rows.map((r) => {
          const isBest = r.id === bestChannelId
          const isLoss = r.netProfitCny < 0
          return (
            <div
              key={r.id}
              className="rounded-lg border border-border bg-card p-4 space-y-3"
            >
              <div className="flex items-start justify-between gap-2">
                <div>
                  <div className="flex items-center gap-2">
                    <span className="text-sm font-semibold">{r.name}</span>
                    {isBest && <StatusBadge tone="success" label="最高净利" />}
                  </div>
                  <p className="text-xs text-muted-foreground">{r.subtitle}</p>
                </div>
                <div className="text-right">
                  <div
                    className={cn(
                      'text-base font-semibold tabular-nums',
                      isLoss ? 'text-destructive' : 'text-emerald-700 dark:text-emerald-400'
                    )}
                  >
                    {r.netProfitCny >= 0
                      ? `+${formatPrice(r.netProfitCny)}`
                      : formatPrice(r.netProfitCny)}
                  </div>
                  <div className="text-[11px] text-muted-foreground tabular-nums">
                    净利率 {formatPercent(r.marginPct)}
                  </div>
                </div>
              </div>

              <div className="flex items-center justify-between gap-3 rounded-md border border-border bg-muted/25 p-2.5 text-xs">
                <Label htmlFor={`mobile-price-${r.id}`} className="text-xs font-medium">
                  设定售价 (¥)
                </Label>
                <Input
                  id={`mobile-price-${r.id}`}
                  type="number"
                  step="1"
                  min="0"
                  value={pricesCny[r.id] ?? ''}
                  onChange={(e) =>
                    setPricesCny((prev) => ({ ...prev, [r.id]: e.target.value }))
                  }
                  className="h-8 w-28 bg-background tabular-nums text-right"
                />
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-muted-foreground tabular-nums">
                <span>手续费：{formatPrice(r.feeCny)}</span>
                <span>
                  建议最低价：
                  <strong className="text-foreground">
                    {r.minSuggestedPrice ? formatPrice(Math.ceil(r.minSuggestedPrice)) : '—'}
                  </strong>
                </span>
              </div>
            </div>
          )
        })}
      </div>

      {/* Desktop Comparison Table */}
      <div className="hidden md:block overflow-hidden rounded-lg border border-border bg-card">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>销售渠道</TableHead>
              <TableHead className="w-36">设定售价 (¥)</TableHead>
              <TableHead className="text-right">折合美元</TableHead>
              <TableHead className="text-right">平台手续费</TableHead>
              <TableHead className="text-right">售后预留</TableHead>
              <TableHead className="text-right">建议最低价</TableHead>
              <TableHead className="text-right">单笔净利</TableHead>
              <TableHead className="text-right">净利率</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((r) => {
              const isBest = r.id === bestChannelId
              const isLoss = r.netProfitCny < 0
              return (
                <TableRow key={r.id}>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <span className="font-medium text-foreground">{r.name}</span>
                      {isBest && <StatusBadge tone="success" label="最高净利" />}
                    </div>
                    <div className="text-xs text-muted-foreground">{r.subtitle}</div>
                  </TableCell>
                  <TableCell>
                    <Input
                      type="number"
                      step="1"
                      min="0"
                      aria-label={`${r.name} 设定售价`}
                      value={pricesCny[r.id] ?? ''}
                      onChange={(e) =>
                        setPricesCny((prev) => ({ ...prev, [r.id]: e.target.value }))
                      }
                      className="h-8 w-28 tabular-nums"
                    />
                  </TableCell>
                  <TableCell className="text-right tabular-nums text-xs text-muted-foreground">
                    {formatCurrency(r.priceUsd, 'USD')}
                  </TableCell>
                  <TableCell className="text-right tabular-nums text-xs">
                    {formatPrice(r.feeCny)}
                  </TableCell>
                  <TableCell className="text-right tabular-nums text-xs">
                    {formatPrice(r.riskReserveCny)}
                  </TableCell>
                  <TableCell className="text-right tabular-nums text-xs text-muted-foreground">
                    {r.minSuggestedPrice ? formatPrice(Math.ceil(r.minSuggestedPrice)) : '—'}
                  </TableCell>
                  <TableCell
                    className={cn(
                      'text-right font-semibold tabular-nums',
                      isLoss ? 'text-destructive' : 'text-emerald-700 dark:text-emerald-400'
                    )}
                  >
                    {r.netProfitCny >= 0
                      ? `+${formatPrice(r.netProfitCny)}`
                      : formatPrice(r.netProfitCny)}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    <StatusBadge
                      tone={isLoss ? 'danger' : r.marginPct >= 20 ? 'success' : 'neutral'}
                      label={formatPercent(r.marginPct)}
                    />
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}
