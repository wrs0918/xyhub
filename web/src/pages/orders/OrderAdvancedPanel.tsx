import {
  ChevronDown,
  ChevronRight,
  DollarSign,
  Loader2,
  PackageCheck,
  Truck,
} from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { formatPrice } from '@/lib/utils'

export interface OrderAdvancedPanelProps {
  showAdvancedOps: boolean
  onToggleAdvancedOps: () => void
  isDryRunFulfillBusy: boolean
  onDryRunFulfill: () => void
  isShipDisabled: boolean
  isShipBusy: boolean
  isAlreadyPlatformShipped: boolean
  onShipOnly: () => void
  savedCostCny: number | null
  costCurrency: 'USD' | 'CNY'
  onCostCurrencyChange: (v: 'USD' | 'CNY') => void
  costInput: string
  onCostInputChange: (v: string) => void
  upstreamOrderIdInput: string
  onUpstreamOrderIdInputChange: (v: string) => void
  isCostBusy: boolean
  onSaveCost: () => void
}

export function OrderAdvancedPanel({
  showAdvancedOps,
  onToggleAdvancedOps,
  isDryRunFulfillBusy,
  onDryRunFulfill,
  isShipDisabled,
  isShipBusy,
  isAlreadyPlatformShipped,
  onShipOnly,
  savedCostCny,
  costCurrency,
  onCostCurrencyChange,
  costInput,
  onCostInputChange,
  upstreamOrderIdInput,
  onUpstreamOrderIdInputChange,
  isCostBusy,
  onSaveCost,
}: OrderAdvancedPanelProps) {
  return (
    <div className="rounded-lg border border-border bg-card">
      <button
        type="button"
        aria-expanded={showAdvancedOps}
        onClick={onToggleAdvancedOps}
        className="flex min-h-10 w-full items-center justify-between gap-2 px-3.5 py-2.5 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
      >
        <span>成本记账与调试操作</span>
        {showAdvancedOps ? (
          <ChevronDown className="size-4 shrink-0" />
        ) : (
          <ChevronRight className="size-4 shrink-0" />
        )}
      </button>

      {showAdvancedOps && (
        <div className="space-y-3.5 border-t border-border p-3.5 text-xs">
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 text-xs"
              disabled={isDryRunFulfillBusy}
              onClick={onDryRunFulfill}
            >
              {isDryRunFulfillBusy ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <PackageCheck className="size-3.5" />
              )}
              {isDryRunFulfillBusy ? '测试中…' : '模拟发货预览'}
            </Button>

            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-8 text-xs"
              disabled={isShipDisabled}
              onClick={onShipOnly}
            >
              {isShipBusy ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <Truck className="size-3.5" />
              )}
              {isAlreadyPlatformShipped
                ? '平台已发货'
                : isShipBusy
                  ? '标记中…'
                  : '仅标记平台发货'}
            </Button>
          </div>

          <div className="space-y-2 rounded-md border border-border bg-muted/20 p-3">
            <div className="flex items-center justify-between">
              <span className="font-medium text-foreground">进货成本录入</span>
              <span className="font-mono tabular-nums text-muted-foreground">
                {savedCostCny != null && savedCostCny > 0 ? formatPrice(savedCostCny) : '未记录'}
              </span>
            </div>
            <div className="flex items-center gap-2">
              <Select
                value={costCurrency}
                onValueChange={(v) => onCostCurrencyChange(v as 'USD' | 'CNY')}
              >
                <SelectTrigger aria-label="成本币种" className="h-8 w-[88px] text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="CNY">CNY ¥</SelectItem>
                  <SelectItem value="USD">USD $</SelectItem>
                </SelectContent>
              </Select>
              <Input
                type="number"
                step="0.01"
                min="0"
                aria-label="进货成本金额"
                value={costInput}
                onChange={(e) => onCostInputChange(e.target.value)}
                placeholder={costCurrency === 'USD' ? '0.95' : '6.80'}
                className="h-8 font-mono text-xs"
              />
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-8 shrink-0 text-xs"
                disabled={isCostBusy}
                onClick={onSaveCost}
              >
                {isCostBusy ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <DollarSign className="size-3.5" />
                )}
                保存
              </Button>
            </div>
            <Input
              aria-label="上游采购单号"
              spellCheck={false}
              autoComplete="off"
              value={upstreamOrderIdInput}
              onChange={(e) => onUpstreamOrderIdInputChange(e.target.value)}
              placeholder="上游采购单号（选填）"
              className="h-8 font-mono text-xs"
            />
          </div>
        </div>
      )}
    </div>
  )
}
