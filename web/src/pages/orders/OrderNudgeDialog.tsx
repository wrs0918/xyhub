import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Loader2, MessageSquareHeart, Send } from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage, formatDateTime } from '@/lib/utils'
import { useActionLock } from '@/hooks/useActionLock'
import type { OrderRecord } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

export interface OrderNudgeDialogProps {
  order: OrderRecord | null
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function OrderNudgeDialog({ order, open, onOpenChange }: OrderNudgeDialogProps) {
  const queryClient = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const [nudgeText, setNudgeText] = useState('')
  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewNote, setPreviewNote] = useState('')

  useEffect(() => {
    if (!open || !order) return
    let cancelled = false
    setPreviewLoading(true)
    setPreviewNote('')
    setNudgeText('')
    apiClient
      .nudgeOrder(order.id, { dry_run: true })
      .then((res) => {
        if (cancelled) return
        setNudgeText(res.nudge_text || '')
        setPreviewNote(res.message || '')
      })
      .catch((err) => {
        if (cancelled) return
        toast.error(errorMessage(err, '生成提醒话术失败'))
      })
      .finally(() => {
        if (!cancelled) setPreviewLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [open, order])

  const sendMutation = useMutation({
    mutationFn: () => {
      if (!order) throw new Error('未选择订单')
      return apiClient.nudgeOrder(order.id, {
        dry_run: false,
        custom_text: nudgeText.trim() || undefined,
      })
    },
    onSuccess: (res) => {
      void queryClient.invalidateQueries({ queryKey: ['orders'] })
      if (order?.id) {
        void queryClient.invalidateQueries({ queryKey: ['order-logs', order.id] })
      }
      if (res.sent) {
        toast.success(res.message || '收货提醒已发送给买家')
        onOpenChange(false)
      } else {
        toast.info(res.message || '提醒未发送')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '发送提醒失败')),
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg overscroll-contain">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <MessageSquareHeart className="size-4 text-muted-foreground" />
            提醒收货
          </DialogTitle>
          <DialogDescription>
            买家 {order?.buyer_nick || order?.buyer_id} · 订单 {order?.order_no}
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3 py-1">
          {order?.nudge_sent_at && (
            <div className="rounded-md border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs text-amber-800 dark:text-amber-300">
              该订单已于 {formatDateTime(order.nudge_sent_at)} 发送过提醒，请确认是否再次发送。
            </div>
          )}

          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <Label htmlFor="order-nudge-text" className="text-xs font-medium">
                提醒内容（可按需修改）
              </Label>
              {previewLoading && (
                <span className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                  <Loader2 className="size-3 animate-spin" /> 生成预览中…
                </span>
              )}
            </div>
            <Textarea
              id="order-nudge-text"
              rows={4}
              disabled={previewLoading}
              value={nudgeText}
              onChange={(e) => setNudgeText(e.target.value)}
              placeholder="您好，商品已发出，如使用正常请协助确认收货，有问题随时留言联系。"
            />
            {previewNote && (
              <p className="text-[11px] text-muted-foreground">{previewNote}</p>
            )}
          </div>
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" size="sm" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button
            type="button"
            size="sm"
            disabled={
              previewLoading ||
              sendMutation.isPending ||
              (order ? isLocked(`nudge:${order.id}`) : false) ||
              !nudgeText.trim()
            }
            onClick={() => {
              if (!order) return
              void runLocked(`nudge:${order.id}`, async () => {
                try {
                  await sendMutation.mutateAsync()
                } catch {
                  // handled by sendMutation.onError
                }
              })
            }}
          >
            {sendMutation.isPending || (order ? isLocked(`nudge:${order.id}`) : false) ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Send className="size-3.5" />
            )}
            发送提醒
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
