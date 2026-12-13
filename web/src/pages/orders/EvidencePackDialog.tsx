import { useQuery } from '@tanstack/react-query'
import {
  Check,
  Copy,
  Download,
  FileText,
  MessageSquare,
  Scale,
  ShieldCheck,
} from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import {
  copyToClipboard,
  errorMessage,
  formatDateTime,
  formatPrice,
} from '@/lib/utils'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ScrollArea } from '@/components/ui/scroll-area'
import { Skeleton } from '@/components/ui/skeleton'

export interface EvidencePackDialogProps {
  orderId: number | null
  orderNo?: string
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function EvidencePackDialog({
  orderId,
  orderNo,
  open,
  onOpenChange,
}: EvidencePackDialogProps) {
  const [copied, setCopied] = useState(false)

  const packQuery = useQuery({
    queryKey: ['order-evidence-pack', orderId],
    queryFn: () => apiClient.getOrderEvidencePack(orderId!),
    enabled: open && orderId !== null,
  })

  const pack = packQuery.data

  const handleCopyMarkdown = async () => {
    if (!pack?.markdown_summary) return
    const ok = await copyToClipboard(pack.markdown_summary)
    if (ok) {
      setCopied(true)
      toast.success('已复制维权举证文案，可前往闲鱼退款页或小法庭粘贴提交')
      window.setTimeout(() => setCopied(false), 2000)
    } else {
      toast.error('复制失败，请手动选中文本复制')
    }
  }

  const handleDownloadJson = () => {
    if (!pack) return
    try {
      const blob = new Blob([JSON.stringify(pack, null, 2)], {
        type: 'application/json;charset=utf-8',
      })
      const url = URL.createObjectURL(blob)
      const a = document.createElement('a')
      a.href = url
      a.download = `evidence-pack-${pack.order_no || pack.order_id}.json`
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
      URL.revokeObjectURL(url)
      toast.success('已下载举证存档文件')
    } catch (err) {
      toast.error(errorMessage(err, '下载举证存档失败'))
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl max-h-[90vh] overflow-y-auto overscroll-contain">
        <DialogHeader>
          <DialogTitle className="flex flex-wrap items-center gap-2 text-base">
            <Scale className="size-4 text-muted-foreground" />
            <span>维权举证包</span>
            {(pack?.order_no || orderNo) && (
              <CopyableText
                value={pack?.order_no || orderNo || ''}
                label="订单号"
                className="rounded border border-border bg-muted/40 px-2 py-0.5 text-xs font-normal"
              />
            )}
          </DialogTitle>
          <DialogDescription>
            汇总付款时间、自动发货记录、售后声明与聊天凭证，可直接复制用于闲鱼退款拒绝或小法庭申诉。
          </DialogDescription>
        </DialogHeader>

        {packQuery.isLoading ? (
          <div className="space-y-3 py-3">
            <Skeleton className="h-16 w-full rounded-lg" />
            <Skeleton className="h-44 w-full rounded-lg" />
          </div>
        ) : packQuery.isError ? (
          <div className="rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-xs text-destructive">
            生成举证包失败：{errorMessage(packQuery.error)}
          </div>
        ) : pack ? (
          <div className="space-y-3.5">
            {/* Summary strip */}
            <div className="grid gap-3 rounded-lg border border-border bg-muted/25 p-3 text-xs sm:grid-cols-3">
              <div className="min-w-0 space-y-0.5">
                <div className="text-[11px] text-muted-foreground">商品与实付</div>
                <div className="truncate font-medium text-foreground" title={pack.item_title}>
                  {pack.item_title}
                </div>
                <div className="font-semibold text-foreground tabular-nums">
                  {formatPrice(pack.amount_cny)}
                </div>
              </div>

              <div className="min-w-0 space-y-0.5">
                <div className="text-[11px] text-muted-foreground">买家与履约</div>
                <div className="truncate font-medium text-foreground">
                  {pack.buyer_nick || pack.buyer_id}
                </div>
                <div className="pt-0.5">
                  <StatusBadge
                    tone={
                      pack.fulfillment_status === 'delivered' ||
                      pack.fulfillment_status === 'success'
                        ? 'success'
                        : 'neutral'
                    }
                    dot
                    label={
                      pack.fulfillment_status === 'delivered' ||
                      pack.fulfillment_status === 'success'
                        ? '已完成自动发货'
                        : pack.fulfillment_status
                    }
                  />
                </div>
              </div>

              <div className="min-w-0 space-y-0.5">
                <div className="text-[11px] text-muted-foreground">生成时间</div>
                <div className="font-mono text-[11px] text-foreground tabular-nums">
                  {formatDateTime(pack.generated_at)}
                </div>
                {pack.warranty_type && (
                  <div className="inline-flex items-center gap-1 pt-0.5 text-[11px] text-muted-foreground">
                    <ShieldCheck className="size-3 shrink-0" />
                    <span>
                      {pack.warranty_type === 'redeem_code'
                        ? '卡密发出不退'
                        : pack.warranty_type === 'first_login'
                          ? '账号仅保首登'
                          : pack.warranty_type}
                    </span>
                  </div>
                )}
              </div>
            </div>

            {pack.warranty_statement && (
              <div className="rounded-lg border border-border bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                <span className="font-medium text-foreground">售后条款：</span>
                {pack.warranty_statement}
              </div>
            )}

            <Tabs defaultValue="markdown">
              <TabsList className="flex h-auto w-full flex-wrap justify-start gap-1">
                <TabsTrigger value="markdown" className="min-h-8 gap-1.5 text-xs">
                  <FileText className="size-3.5" />
                  申诉文案
                </TabsTrigger>
                <TabsTrigger value="timeline" className="min-h-8 text-xs tabular-nums">
                  发货时间线 ({pack.timeline?.length ?? 0})
                </TabsTrigger>
                <TabsTrigger value="chat" className="min-h-8 gap-1.5 text-xs tabular-nums">
                  <MessageSquare className="size-3.5" />
                  聊天记录 ({pack.chat_excerpt?.length ?? 0})
                </TabsTrigger>
              </TabsList>

              <TabsContent value="markdown" className="mt-2.5">
                <ScrollArea className="h-[240px] rounded-lg border border-border bg-muted/20 p-3">
                  <pre className="whitespace-pre-wrap break-words font-mono text-xs leading-relaxed text-foreground">
                    {pack.markdown_summary}
                  </pre>
                </ScrollArea>
              </TabsContent>

              <TabsContent value="timeline" className="mt-2.5">
                <ScrollArea className="h-[240px] rounded-lg border border-border p-3">
                  {!pack.timeline || pack.timeline.length === 0 ? (
                    <div className="py-8 text-center text-xs text-muted-foreground">
                      暂无时间线记录
                    </div>
                  ) : (
                    <div className="space-y-2.5">
                      {pack.timeline.map((ev, idx) => (
                        <div key={idx} className="flex gap-3 text-xs">
                          <span className="w-32 shrink-0 font-mono text-muted-foreground tabular-nums">
                            {formatDateTime(ev.time)}
                          </span>
                          <div className="min-w-0 flex-1">
                            <div className="font-medium text-foreground">{ev.event}</div>
                            {ev.detail && (
                              <div className="text-muted-foreground">{ev.detail}</div>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </ScrollArea>
              </TabsContent>

              <TabsContent value="chat" className="mt-2.5">
                <ScrollArea className="h-[240px] rounded-lg border border-border p-3">
                  {!pack.chat_excerpt || pack.chat_excerpt.length === 0 ? (
                    <div className="py-8 text-center text-xs text-muted-foreground">
                      暂无关联聊天记录
                    </div>
                  ) : (
                    <div className="space-y-2">
                      {pack.chat_excerpt.map((msg, idx) => (
                        <div
                          key={idx}
                          className="space-y-1 rounded-md border border-border bg-card px-3 py-2 text-xs"
                        >
                          <div className="flex items-center justify-between text-muted-foreground">
                            <span className="font-medium text-foreground">
                              {msg.direction === 'out' ? '卖家' : '买家'} ({msg.sender})
                            </span>
                            <span className="font-mono text-[11px] tabular-nums">
                              {formatDateTime(msg.time)}
                            </span>
                          </div>
                          <div className="whitespace-pre-wrap break-words text-foreground">
                            {msg.content}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </ScrollArea>
              </TabsContent>
            </Tabs>
          </div>
        ) : null}

        <DialogFooter className="gap-2 sm:flex-row">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="h-9 text-xs"
            disabled={!pack}
            onClick={handleDownloadJson}
          >
            <Download className="size-3.5" />
            下载 JSON 存档
          </Button>
          <Button
            type="button"
            size="sm"
            className="h-9 text-xs font-medium"
            disabled={!pack?.markdown_summary}
            onClick={() => void handleCopyMarkdown()}
          >
            {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
            {copied ? '已复制申诉文案' : '复制申诉文案'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
