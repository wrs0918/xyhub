import * as React from 'react'
import { Calculator, Crown, DollarSign, RotateCcw, ShieldAlert } from 'lucide-react'
import { formatCurrency, formatPercent, formatPrice } from '@/lib/utils'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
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
    name: '闲鱼 (Xianyu)',
    subtitle: '0.6% 软件服务费，单笔 ¥60 封顶',
    feeRate: 0.006,
    feeCapCny: 60,
    defaultPriceMultiplier: 1.5,
  },
  {
    id: 'ggsel',
    name: 'GGSel / Digiseller',
    subtitle: '12% 平台综合佣金（海外高溢价）',
    feeRate: 0.12,
    feeCapCny: null,
    defaultPriceMultiplier: 2.1,
  },
  {
    id: 'sellauth',
    name: 'SellAuth 独立站',
    subtitle: '0% 平台抽成（仅支付通道费）',
    feeRate: 0,
    feeCapCny: null,
    defaultPriceMultiplier: 1.9,
  },
  {
    id: 'weidian',
    name: '微店 / 微信私域',
    subtitle: '0.6% 微信支付通道费 + 自助兑换码',
    feeRate: 0.006,
    feeCapCny: null,
    defaultPriceMultiplier: 1.6,
  },
]

export function ProfitCalculator() {
  const [costCurrency, setCostCurrency] = React.useState<'USD' | 'CNY'>('USD')
  const [costAmount, setCostAmount] = React.useState('4.5')
  const [fxRate, setFxRate] = React.useState('7.25')
  const [riskType, setRiskType] = React.useState<'account' | 'code'>('account')
  const [targetMarginPct, setTargetMarginPct] = React.useState('30')

  const [pricesCny, setPricesCny] = React.useState<Record<string, string>>({
    xianyu: '59',
    ggsel: '85',
    sellauth: '79',
    weidian: '65',
  })

  const fx = Math.max(0.1, Number(fxRate) || 7.25)
  const rawCost = Math.max(0, Number(costAmount) || 0)
  const costCny = costCurrency === 'USD' ? rawCost * fx : rawCost
  const riskRate = riskType === 'account' ? 0.15 : 0.05

  const rows = React.useMemo(() => {
    return CHANNELS.map((ch) => {
      const priceCny = Math.max(0, Number(pricesCny[ch.id]) || 0)
      const rawFee = priceCny * ch.feeRate
      const feeCny = ch.feeCapCny !== null ? Math.min(rawFee, ch.feeCapCny) : rawFee
      const riskReserveCny = priceCny * riskRate
      const netProfitCny = priceCny - costCny - feeCny - riskReserveCny
      const marginPct = priceCny > 0 ? (netProfitCny / priceCny) * 100 : 0

      // Reverse-calculate minimum price for target margin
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
      next[r.id] = String(Math.ceil(val))
    }
    setPricesCny(next)
  }

  const resetDefaults = () => {
    setCostCurrency('USD')
    setCostAmount('4.5')
    setFxRate('7.25')
    setRiskType('account')
    setTargetMarginPct('30')
    setPricesCny({ xianyu: '59', ggsel: '85', sellauth: '79', weidian: '65' })
  }

  return (
    <div className="space-y-4">
      <div className="grid gap-4 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="pb-3">
            <div className="flex items-center justify-between gap-2">
              <div>
                <CardTitle className="flex items-center gap-2 text-base">
                  <Calculator className="size-4 text-primary" />
                  成本、汇率与风险准备金参数
                </CardTitle>
                <CardDescription>
                  自动换算 USD/CNY 成本，并扣除各渠道佣金及售后风控准备金，实时对比净利。
                </CardDescription>
              </div>
              <Button type="button" variant="ghost" size="sm" onClick={resetDefaults}>
                <RotateCcw className="size-3.5" />
                重置
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid gap-4 sm:grid-cols-4">
              <div className="space-y-1.5">
                <Label htmlFor="calc-currency">上游计价币种</Label>
                <Select
                  value={costCurrency}
                  onValueChange={(v) => setCostCurrency(v as 'USD' | 'CNY')}
                >
                  <SelectTrigger id="calc-currency">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="USD">美元 (USD)</SelectItem>
                    <SelectItem value="CNY">人民币 (CNY)</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="calc-cost">上游进价 ({costCurrency})</Label>
                <Input
                  id="calc-cost"
                  type="number"
                  step="0.1"
                  min="0"
                  value={costAmount}
                  onChange={(e) => setCostAmount(e.target.value)}
                />
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="calc-fx">USD/CNY 汇率</Label>
                <Input
                  id="calc-fx"
                  type="number"
                  step="0.01"
                  min="1"
                  value={fxRate}
                  onChange={(e) => setFxRate(e.target.value)}
                />
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="calc-risk">商品风险类别</Label>
                <Select
                  value={riskType}
                  onValueChange={(v) => setRiskType(v as 'account' | 'code')}
                >
                  <SelectTrigger id="calc-risk">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="account">成品账号（15% 准备金）</SelectItem>
                    <SelectItem value="code">兑换码/卡密（5% 准备金）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-muted/30 px-3.5 py-2.5 text-xs">
              <div className="flex flex-wrap items-center gap-4">
                <span className="flex items-center gap-1 text-muted-foreground">
                  <DollarSign className="size-3.5 text-primary" />
                  折合人民币成本：
                  <strong className="text-foreground tabular-nums">{formatPrice(costCny)}</strong>
                </span>
                <span className="flex items-center gap-1 text-muted-foreground">
                  <ShieldAlert className="size-3.5 text-amber-600" />
                  风险准备金比例：
                  <strong className="text-foreground tabular-nums">{Math.round(riskRate * 100)}%</strong>
                </span>
              </div>
              <div className="flex items-center gap-2">
                <span className="text-muted-foreground">目标净利率</span>
                <Input
                  type="number"
                  min="5"
                  max="80"
                  value={targetMarginPct}
                  onChange={(e) => setTargetMarginPct(e.target.value)}
                  className="h-7 w-16 text-xs text-center"
                />
                <span className="text-muted-foreground">%</span>
                <Button type="button" variant="secondary" size="sm" onClick={applySuggestedPrices}>
                  一键套用建议价
                </Button>
              </div>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-base">最优套利渠道推荐</CardTitle>
            <CardDescription>基于当前售价与风险准备金测算</CardDescription>
          </CardHeader>
          <CardContent className="space-y-3">
            {bestChannelId ? (
              (() => {
                const best = rows.find((r) => r.id === bestChannelId)!
                return (
                  <div className="space-y-2 rounded-xl border border-emerald-500/30 bg-emerald-500/10 p-4">
                    <div className="flex items-center gap-2">
                      <Crown className="size-4 text-emerald-600" />
                      <span className="font-semibold text-emerald-800 dark:text-emerald-300">
                        {best.name}
                      </span>
                    </div>
                    <div className="text-2xl font-bold tracking-tight tabular-nums text-emerald-700 dark:text-emerald-400">
                      +{formatPrice(best.netProfitCny)}
                      <span className="ml-1.5 text-xs font-normal text-muted-foreground">
                        ({formatCurrency(best.netProfitUsd, 'USD')})
                      </span>
                    </div>
                    <div className="text-xs text-muted-foreground">
                      预估净利率 <strong>{formatPercent(best.marginPct)}</strong> · 扣佣金{' '}
                      {formatPrice(best.feeCny)} · 扣风控准备金 {formatPrice(best.riskReserveCny)}
                    </div>
                  </div>
                )
              })()
            ) : (
              <div className="rounded-xl border border-destructive/30 bg-destructive/10 p-4 text-xs text-destructive">
                当前所有渠道测算均处于亏损状态，请提高售价或降低上游成本。
              </div>
            )}
            <p className="text-[11px] leading-relaxed text-muted-foreground">
              注：成品账号类（ChatGPT/Claude/Gemini）建议预留 15% 售后换号准备金；官方兑换码/卡密类建议预留 5% 准备金。
            </p>
          </CardContent>
        </Card>
      </div>

      <Card>
        <CardContent className="p-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>销售渠道</TableHead>
                <TableHead className="w-40">售价 (CNY)</TableHead>
                <TableHead className="text-right">折合美元</TableHead>
                <TableHead className="text-right">平台佣金</TableHead>
                <TableHead className="text-right">风控准备金</TableHead>
                <TableHead className="text-right">建议最低价</TableHead>
                <TableHead className="text-right">预估净利</TableHead>
                <TableHead className="text-right">净利率</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => {
                const isBest = r.id === bestChannelId
                const isLoss = r.netProfitCny < 0
                return (
                  <TableRow key={r.id} className={isBest ? 'bg-emerald-500/5' : undefined}>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        <span className="font-medium">{r.name}</span>
                        {isBest && (
                          <Badge className="bg-emerald-600 text-white text-[10px]">最高净利</Badge>
                        )}
                      </div>
                      <div className="text-xs text-muted-foreground">{r.subtitle}</div>
                    </TableCell>
                    <TableCell>
                      <Input
                        type="number"
                        step="1"
                        min="0"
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
                      className={`text-right font-semibold tabular-nums ${
                        isLoss
                          ? 'text-destructive'
                          : 'text-emerald-600 dark:text-emerald-400'
                      }`}
                    >
                      {r.netProfitCny >= 0 ? `+${formatPrice(r.netProfitCny)}` : formatPrice(r.netProfitCny)}
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      <Badge
                        variant={isLoss ? 'destructive' : r.marginPct >= 20 ? 'outline' : 'secondary'}
                        className={
                          !isLoss && r.marginPct >= 20
                            ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400'
                            : undefined
                        }
                      >
                        {formatPercent(r.marginPct)}
                      </Badge>
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </div>
  )
}
