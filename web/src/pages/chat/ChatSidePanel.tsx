import { Eye, ShoppingBag } from 'lucide-react'
import { buildChatMediaUrl } from '@/lib/api'
import { getOrderStatusToneMeta } from '@/lib/status-tokens'
import { formatPrice } from '@/lib/utils'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import { ScrollArea } from '@/components/ui/scroll-area'
import type { OrderRecord } from '@/types/index'
import { QUICK_REPLIES, type NormalizedConversation } from './chatHelpers'

export interface ChatSidePanelProps {
  activeConv: NormalizedConversation | null
  relatedOrders: OrderRecord[]
  onOpenOrderDrawer: (order: OrderRecord) => void
  onApplyQuickReply: (text: string) => void
}

export function ChatSidePanel({
  activeConv,
  relatedOrders,
  onOpenOrderDrawer,
  onApplyQuickReply,
}: ChatSidePanelProps) {
  return (
    <div className="hidden min-h-0 min-w-0 flex-col overflow-hidden lg:col-span-3 lg:flex">
      <div className="border-b border-border px-3.5 py-2.5 text-xs font-semibold text-foreground">
        买家订单与快捷话术
      </div>
      <ScrollArea className="min-h-0 w-full flex-1">
        {!activeConv ? (
          <div className="w-full min-w-0 p-4 py-8 text-center text-xs text-muted-foreground">
            选择会话后查看关联订单与快捷话术
          </div>
        ) : (
          <div className="w-full min-w-0 space-y-4 p-3.5">
            {/* Item Context */}
            {activeConv.itemTitle && (
              <div className="space-y-1.5 rounded-md border border-border bg-muted/20 p-2.5">
                <div className="flex items-center gap-1.5 text-[11px] font-medium text-muted-foreground">
                  <ShoppingBag className="size-3" />
                  咨询商品
                </div>
                <div className="flex gap-2.5">
                  {activeConv.itemImage && (
                    <img
                      src={buildChatMediaUrl(activeConv.itemImage)}
                      alt={activeConv.itemTitle}
                      className="size-11 shrink-0 rounded bg-muted object-cover"
                    />
                  )}
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="line-clamp-2 text-xs font-medium text-foreground">
                      {activeConv.itemTitle}
                    </div>
                    {activeConv.itemPrice !== null && (
                      <div className="text-xs font-semibold text-foreground tabular-nums">
                        {formatPrice(activeConv.itemPrice)}
                      </div>
                    )}
                  </div>
                </div>
              </div>
            )}

            {/* Buyer Related Orders */}
            <div className="space-y-2">
              <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
                <span>关联订单 ({relatedOrders.length})</span>
              </div>
              {relatedOrders.length === 0 ? (
                <div className="rounded-md border border-dashed border-border py-4 text-center text-xs text-muted-foreground">
                  该买家暂无订单
                </div>
              ) : (
                <div className="space-y-2">
                  {relatedOrders.map((order) => {
                    const ordTone = getOrderStatusToneMeta(order)
                    return (
                      <div
                        key={order.id}
                        className="space-y-1.5 rounded-md border border-border bg-card p-2.5 text-xs"
                      >
                        <div className="flex items-center justify-between gap-1">
                          <CopyableText
                            value={order.order_no}
                            label="订单号"
                            truncateMaxWidth="max-w-[124px]"
                            className="text-muted-foreground"
                          />
                          <StatusBadge
                            tone={ordTone.tone}
                            label={ordTone.shortLabel}
                            dot={ordTone.dot}
                            className="px-1.5 py-0 text-[10px]"
                          />
                        </div>
                        <div className="line-clamp-1 font-medium text-foreground">
                          {order.item_title}
                        </div>
                        {(order.sku_spec || order.quantity > 1) && (
                          <div className="flex flex-wrap items-center gap-1 text-[10px]">
                            {order.sku_spec && (
                              <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground">
                                {order.sku_spec}
                              </span>
                            )}
                            {order.quantity > 1 && (
                              <span className="rounded bg-amber-500/14 px-1.5 py-0.5 font-mono font-medium text-amber-800 dark:text-amber-300 tabular-nums">
                                × {order.quantity}
                              </span>
                            )}
                          </div>
                        )}
                        <div className="flex items-center justify-between pt-0.5">
                          <span className="font-semibold text-foreground tabular-nums">
                            {formatPrice(order.amount_cny ?? order.amount)}
                          </span>
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="h-6 px-2 text-[11px] text-muted-foreground hover:text-foreground"
                            onClick={() => onOpenOrderDrawer(order)}
                          >
                            详情
                            <Eye className="size-3" />
                          </Button>
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>

            {/* Quick Replies Panel */}
            <div className="space-y-2 border-t border-border pt-3">
              <div className="text-xs font-medium text-muted-foreground">快捷话术</div>
              <div className="space-y-1.5">
                {QUICK_REPLIES.map((qr) => (
                  <button
                    key={qr.label}
                    type="button"
                    onClick={() => onApplyQuickReply(qr.text)}
                    className="flex w-full flex-col gap-0.5 rounded-md border border-border bg-muted/20 px-2.5 py-2 text-left transition-colors hover:bg-accent/50 cursor-pointer"
                  >
                    <span className="text-xs font-medium text-foreground">{qr.label}</span>
                    <span className="line-clamp-2 text-[11px] leading-snug text-muted-foreground">
                      {qr.text}
                    </span>
                  </button>
                ))}
              </div>
            </div>
          </div>
        )}
      </ScrollArea>
    </div>
  )
}
