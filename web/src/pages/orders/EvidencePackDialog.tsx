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
import { Button } from '@/components/ui/button'
import { Badge } from '@/components/ui/badge'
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
      toast.success('已复制维权证据 Markdown，可直接粘贴至闲鱼小法庭申诉')
      window.setTimeout(() => setCopied(false), 2000)
    } else {
      toast.error('复制失败，请手动选中复制')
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
      toast.success('已下载完整 JSON 证据包')
    } catch (err) {
      toast.error(errorMessage(err, '下载 JSON 失败'))
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Scale className="size-4 text-primary" />
            闲鱼小法庭维权证据包
            {(pack?.order_no || orderNo) && (
              <Badge variant="outline" className="font-mono text-xs">
                {pack?.order_no || orderNo}
              </Badge>
            )}
          </DialogTitle>
          <DialogDescription>
            自动汇总下单时间线、履约凭证（已脱敏）、质保声明及买家聊天记录摘录
          </DialogDescription>
        </DialogHeader>

        {packQuery.isLoading ? (
          <div className="space-y-3 py-4">
            <Skeleton className="h-16 w-full rounded-lg" />
            <Skeleton className="h-44 w-full rounded-lg" />
          </div>
        ) : packQuery.isError ? (
          <div className="rounded-lg border border-destructive/30 bg-destructive/5 p-4 text-sm text-destructive">
            加载证据包失败：{errorMessage(packQuery.error)}
          </div>
        ) : pack ? (
          <div className="space-y-4">
            {/* Summary strip */}
            <div className="grid gap-2.5 rounded-lg border bg-muted/30 p-3 text-xs sm:grid-cols-3">
              <div>
                <div className="text-muted-foreground">商品与金额</div>
                <div className="mt-0.5 font-medium truncate" title={pack.item_title}>
                  {pack.item_title}
                </div>
                <div className="font-semibold text-primary tabular-nums">
                  {formatPrice(pack.amount_cny)}
                </div>
              </div>
              <div>
                <div className="text-muted-foreground">买家与履约状态</div>
                <div className="mt-0.5 font-medium">
                  {pack.buyer_nick || pack.buyer_id}
                </div>
                <div className="text-muted-foreground">
                  {pack.fulfillment_status}
                  {pack.fulfillment_mode ? ` (${pack.fulfillment_mode})` : ''}
                </div>
              </div>
              <div>
                <div className="text-muted-foreground">生成时间与质保</div>
                <div className="mt-0.5">{formatDateTime(pack.generated_at)}</div>
                {pack.warranty_type && (
                  <Badge variant="info" className="mt-1 text-[10px]">
                    <ShieldCheck className="size-3" />
                    {pack.warranty_type}
                  </Badge>
                )}
              </div>
            </div>

            {pack.warranty_statement && (
              <div className="rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
                <strong>质保声明：</strong>
                {pack.warranty_statement}
              </div>
            )}

            <Tabs defaultValue="markdown">
              <TabsList className="w-full justify-start">
                <TabsTrigger value="markdown" className="gap-1.5">
                  <FileText className="size-3.5" />
                  申诉文案 (Markdown)
                </TabsTrigger>
                <TabsTrigger value="timeline">
                  时间线 ({pack.timeline?.length ?? 0})
                </TabsTrigger>
                <TabsTrigger value="chat" className="gap-1.5">
                  <MessageSquare className="size-3.5" />
                  聊天摘录 ({pack.chat_excerpt?.length ?? 0})
                </TabsTrigger>
              </TabsList>

              <TabsContent value="markdown" className="mt-3">
                <ScrollArea className="h-[260px] rounded-lg border bg-muted/20 p-3">
                  <pre className="whitespace-pre-wrap break-words font-mono text-xs leading-relaxed">
                    {pack.markdown_summary}
                  </pre>
                </ScrollArea>
              </TabsContent>

              <TabsContent value="timeline" className="mt-3">
                <ScrollArea className="h-[260px] rounded-lg border p-3">
                  {!pack.timeline || pack.timeline.length === 0 ? (
                    <div className="py-8 text-center text-xs text-muted-foreground">
                      暂无时间线事件
                    </div>
                  ) : (
                    <div className="space-y-3">
                      {pack.timeline.map((ev, idx) => (
                        <div key={idx} className="flex gap-3 text-xs">
                          <span className="w-32 shrink-0 font-mono text-muted-foreground">
                            {formatDateTime(ev.time)}
                          </span>
                          <div className="min-w-0 flex-1">
                            <div className="font-semibold">{ev.event}</div>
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

              <TabsContent value="chat" className="mt-3">
                <ScrollArea className="h-[260px] rounded-lg border p-3">
                  {!pack.chat_excerpt || pack.chat_excerpt.length === 0 ? (
                    <div className="py-8 text-center text-xs text-muted-foreground">
                      暂无关联聊天记录
                    </div>
                  ) : (
                    <div className="space-y-2.5">
                      {pack.chat_excerpt.map((msg, idx) => (
                        <div
                          key={idx}
                          className="rounded-md border bg-card px-3 py-2 text-xs space-y-1"
                        >
                          <div className="flex items-center justify-between text-muted-foreground">
                            <span className="font-medium text-foreground">
                              {msg.direction === 'out' ? '卖家' : '买家'} ({msg.sender})
                            </span>
                            <span>{formatDateTime(msg.time)}</span>
                          </div>
                          <div className="whitespace-pre-wrap break-words">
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
            disabled={!pack}
            onClick={handleDownloadJson}
          >
            <Download className="size-4" />
            下载 JSON 证据包
          </Button>
          <Button
            type="button"
            disabled={!pack?.markdown_summary}
            onClick={() => void handleCopyMarkdown()}
          >
            {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
            {copied ? '已复制 Markdown' : '复制 Markdown 申诉文案'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
