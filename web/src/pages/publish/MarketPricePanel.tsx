import { type MutableRefObject, useState } from 'react'
import { Search } from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type { MarketSearchResponse } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

export interface MarketPricePanelProps {
  title: string
  accountId: string
  marketKeywordRef: MutableRefObject<string>
  onUseSuggestedPrice: (val: number | null | undefined) => void
}

export function MarketPricePanel({
  title,
  accountId,
  marketKeywordRef,
  onUseSuggestedPrice,
}: MarketPricePanelProps) {
  const { isLocked, runLocked } = useActionLock()
  const [marketKeyword, setMarketKeyword] = useState('')
  const [marketSearching, setMarketSearching] = useState(false)
  const [marketResult, setMarketResult] = useState<MarketSearchResponse | null>(null)

  const handleKeywordChange = (val: string) => {
    setMarketKeyword(val)
    marketKeywordRef.current = val
  }

  const handleMarketSearch = async () => {
    if (marketSearching || isLocked('publish:market')) return
    const kw = (marketKeyword || title).trim()
    if (!kw) {
      toast.warning('请先输入要查询的关键词')
      return
    }
    if (!marketKeyword.trim()) {
      handleKeywordChange(kw)
    }
    await runLocked('publish:market', async () => {
      setMarketSearching(true)
      try {
        const res = await apiClient.searchMarket(kw, accountId ? Number(accountId) : undefined)
        setMarketResult(res)
      } catch (err) {
        toast.error(errorMessage(err, '同行价格查询失败'))
      } finally {
        setMarketSearching(false)
      }
    })
  }

  const medianPrice = marketResult?.median_price_cny ?? marketResult?.median
  const suggestedPrice = marketResult?.suggested_price_cny ?? marketResult?.suggested

  return (
    <div className="rounded-lg border bg-card p-4 space-y-3">
      <div className="flex items-center justify-between gap-2">
        <h2 className="text-sm font-semibold text-foreground">同行价格参考</h2>
        {marketResult && (
          <span className="text-xs text-muted-foreground tabular-nums">
            共 {marketResult.count} 家在售
          </span>
        )}
      </div>

      <div className="flex gap-1.5">
        <div className="relative flex-1 min-w-0">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            aria-label="同行比价搜索关键词"
            value={marketKeyword}
            onChange={(e) => handleKeywordChange(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void handleMarketSearch()}
            placeholder="输入商品名查闲鱼同行售价…"
            className="h-8 pl-8 text-xs"
          />
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="h-8 px-3 text-xs shrink-0"
          disabled={marketSearching}
          onClick={() => void handleMarketSearch()}
        >
          {marketSearching ? '查询中…' : '查询'}
        </Button>
      </div>

      {!marketResult ? (
        <p className="text-xs leading-relaxed text-muted-foreground">
          输入商品关键词即可实时抓取闲鱼同款中位价与建议售价，点击价格一键填入左侧表单。
        </p>
      ) : (
        <div className="space-y-3">
          <div className="grid grid-cols-2 gap-2">
            <div className="rounded-md border bg-muted/25 p-2.5 space-y-1">
              <div className="text-[11px] text-muted-foreground">同行中位价</div>
              <div className="flex items-center justify-between gap-1.5">
                <span className="text-base font-semibold tabular-nums">
                  {formatPrice(medianPrice)}
                </span>
                {medianPrice != null && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="h-6 px-1.5 text-[11px]"
                    onClick={() => onUseSuggestedPrice(medianPrice)}
                  >
                    填入
                  </Button>
                )}
              </div>
            </div>

            <div className="rounded-md border bg-muted/25 p-2.5 space-y-1">
              <div className="text-[11px] text-muted-foreground">建议成交价</div>
              <div className="flex items-center justify-between gap-1.5">
                <span className="text-base font-semibold text-foreground tabular-nums">
                  {formatPrice(suggestedPrice)}
                </span>
                {suggestedPrice != null && (
                  <Button
                    type="button"
                    size="sm"
                    variant="secondary"
                    className="h-6 px-2 text-[11px]"
                    onClick={() => onUseSuggestedPrice(suggestedPrice)}
                  >
                    填入
                  </Button>
                )}
              </div>
            </div>
          </div>

          {marketResult.items.length > 0 && (
            <div className="max-h-72 space-y-2 overflow-y-auto pr-0.5">
              {marketResult.items.slice(0, 8).map((peer, idx) => {
                const img = resolveMediaUrl(peer.main_image || peer.pic_url)
                const p = peer.price_cny ?? peer.price
                return (
                  <div
                    key={peer.item_id ?? idx}
                    className="flex items-center gap-2.5 rounded-md border bg-muted/15 p-2"
                  >
                    {img && (
                      <img
                        src={img}
                        alt={peer.title}
                        className="size-11 shrink-0 rounded object-cover bg-muted"
                        loading="lazy"
                      />
                    )}
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="line-clamp-1 text-xs font-medium">{peer.title}</div>
                      <div className="flex items-center justify-between text-xs">
                        <span className="font-semibold text-foreground tabular-nums">
                          {formatPrice(p)}
                        </span>
                        <span className="text-[11px] text-muted-foreground tabular-nums">
                          {peer.want_count ?? 0} 人想要
                        </span>
                      </div>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
