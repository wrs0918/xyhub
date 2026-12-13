import * as React from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  AlertTriangle,
  Clock,
  Image as ImageIcon,
  Loader2,
  RefreshCw,
  ShieldCheck,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { StatusBadge, type StatusTone } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatPrice } from '@/lib/utils'
import type { ExposureItemInsight, RelistPreviewResponse } from '@/types/index'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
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
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'

export interface ZombieRelistDialogProps {
  item: ExposureItemInsight | null
  open: boolean
  onOpenChange: (open: boolean) => void
}

function runeLength(str: string): number {
  return Array.from(str).length
}

function complianceMeta(verdict?: string): { label: string; tone: StatusTone } {
  switch (verdict) {
    case 'block':
      return { label: '发现违规词（需修改）', tone: 'danger' }
    case 'warn':
      return { label: '含敏感词提醒', tone: 'warning' }
    default:
      return { label: '合规通过', tone: 'success' }
  }
}

export function ZombieRelistDialog({ item, open, onOpenChange }: ZombieRelistDialogProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()
  const itemId = item?.item_id ?? 'none'

  const [preview, setPreview] = React.useState<RelistPreviewResponse | null>(null)
  const [previewLoading, setPreviewLoading] = React.useState(false)
  const [previewError, setPreviewError] = React.useState('')

  const [title, setTitle] = React.useState('')
  const [description, setDescription] = React.useState('')
  const [priceStr, setPriceStr] = React.useState('')
  const [refreshImage, setRefreshImage] = React.useState(true)
  const [mode, setMode] = React.useState<'now' | 'schedule_peak'>('now')

  const loadPreview = React.useCallback(
    async (
      targetItemId: string,
      opts?: { custom_title?: string; custom_description?: string; new_price_cny?: number }
    ) => {
      await runLocked(`relist:preview:${targetItemId}`, async () => {
        setPreviewLoading(true)
        setPreviewError('')
        try {
          const res = await apiClient.relistExposurePreview({
            item_id: targetItemId,
            ...opts,
          })
          setPreview(res)
          setTitle(res.new_title || res.old_title || '')
          setDescription(res.new_description || res.old_description || '')
          setPriceStr(String(res.new_price_cny ?? res.old_price_cny ?? ''))
        } catch (err) {
          setPreviewError(errorMessage(err, '生成翻新方案失败'))
        } finally {
          setPreviewLoading(false)
        }
      })
    },
    [runLocked]
  )

  React.useEffect(() => {
    if (open && item) {
      setPreview(null)
      setPreviewError('')
      setRefreshImage(true)
      setMode('now')
      void loadPreview(item.item_id)
    }
  }, [open, item, loadPreview])

  const executeMutation = useMutation({
    mutationFn: () => {
      if (!item) throw new Error('未选择商品')
      const parsedPrice = Number(priceStr)
      if (!Number.isFinite(parsedPrice) || parsedPrice <= 0) {
        throw new Error('请输入大于 0 的商品售价')
      }
      return apiClient.relistExposureExecute({
        item_id: item.item_id,
        title: title.trim(),
        description: description.trim(),
        price_cny: parsedPrice,
        refresh_image: refreshImage,
        mode,
        ...(mode === 'schedule_peak' ? { peak_hour_cst: 20 } : {}),
      })
    },
    onSuccess: (res) => {
      void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
      void qc.invalidateQueries({ queryKey: ['items'] })
      void qc.invalidateQueries({ queryKey: ['listings'] })
      if (res.success) {
        toast.success(
          res.message ||
            (res.mode === 'schedule_peak'
              ? '已预约今晚 20:00 自动发布新链接并下架旧链接'
              : '翻新重发成功，新链接已上架，旧链接已自动下架')
        )
        onOpenChange(false)
      } else {
        toast.warning(res.message || '重发未完全成功，请检查商品状态')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '执行翻新重发失败')),
  })

  const titleRunes = runeLength(title)
  const titleTooLong = titleRunes > 30
  const comp = complianceMeta(preview?.compliance_verdict)
  const isAiSource = preview?.rewrite_source === 'ai' || Boolean(preview?.used_ai)

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle className="text-base font-semibold">商品翻新重发</DialogTitle>
          <DialogDescription className="text-xs leading-relaxed">
            优化标题文案并轻微调整原图特征防重复，发布新链接后自动下架旧链接以获取新一轮搜索曝光。
          </DialogDescription>
        </DialogHeader>

        {previewLoading && !preview ? (
          <div className="space-y-3 py-4">
            <div className="flex items-center gap-2 text-xs text-muted-foreground">
              <Loader2 className="size-4 animate-spin text-foreground" />
              正在生成新标题并执行违禁词检查…
            </div>
            <Skeleton className="h-16 w-full rounded-lg" />
            <Skeleton className="h-28 w-full rounded-lg" />
            <Skeleton className="h-20 w-full rounded-lg" />
          </div>
        ) : previewError && !preview ? (
          <Alert variant="destructive">
            <AlertTriangle className="size-4" />
            <AlertTitle>生成翻新方案失败</AlertTitle>
            <AlertDescription className="flex flex-wrap items-center justify-between gap-2 text-xs">
              <span>{previewError}</span>
              {item && (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void loadPreview(item.item_id)}
                >
                  <RefreshCw className="size-3.5" />
                  重新生成
                </Button>
              )}
            </AlertDescription>
          </Alert>
        ) : (
          <div className="min-w-0 space-y-4 py-1">
            {/* Title & Description Section */}
            <div className="rounded-lg border bg-card p-3.5 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-xs font-semibold text-foreground">标题与商品描述</span>
                  <StatusBadge tone={comp.tone} label={comp.label} dot />
                  <Badge variant="secondary" className="text-[11px]">
                    {isAiSource ? 'AI 重写' : '热词优化'}
                  </Badge>
                </div>

                <div className="flex items-center gap-1.5">
                  {item && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-8 px-2 text-xs"
                      disabled={previewLoading}
                      onClick={() =>
                        void loadPreview(item.item_id, {
                          custom_title: title,
                          custom_description: description,
                          new_price_cny: Number(priceStr) || undefined,
                        })
                      }
                    >
                      {previewLoading ? (
                        <Loader2 className="size-3 animate-spin" />
                      ) : (
                        <ShieldCheck className="size-3.5" />
                      )}
                      检查违禁词
                    </Button>
                  )}
                  {item && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={previewLoading}
                      onClick={() => void loadPreview(item.item_id)}
                    >
                      <RefreshCw className={cn('size-3', previewLoading && 'animate-spin')} />
                      换一版标题
                    </Button>
                  )}
                </div>
              </div>

              {preview?.compliance_warnings && preview.compliance_warnings.length > 0 && (
                <Alert
                  variant={preview.compliance_verdict === 'block' ? 'destructive' : 'default'}
                  className={cn(
                    'py-2.5',
                    preview.compliance_verdict !== 'block' &&
                      'border-amber-500/40 bg-amber-500/10 text-amber-900 dark:text-amber-200'
                  )}
                >
                  <AlertTriangle className="size-4" />
                  <AlertTitle className="text-xs font-semibold">合规检查提醒</AlertTitle>
                  <AlertDescription className="text-xs space-y-0.5">
                    {preview.compliance_warnings.map((w, idx) => (
                      <div key={idx}>{w}</div>
                    ))}
                  </AlertDescription>
                </Alert>
              )}

              <div className="space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor="relist-title" className="text-xs font-medium">
                    新商品标题（建议 30 字以内）
                  </Label>
                  <span
                    className={cn(
                      'font-mono text-xs tabular-nums',
                      titleTooLong
                        ? 'text-destructive font-semibold'
                        : titleRunes >= 26
                          ? 'text-amber-700 dark:text-amber-300'
                          : 'text-muted-foreground'
                    )}
                  >
                    {titleRunes}/30
                  </span>
                </div>
                <Input
                  id="relist-title"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="输入 30 字以内的商品标题"
                  className={cn(titleTooLong && 'border-destructive focus-visible:ring-destructive')}
                />
                {titleTooLong && (
                  <p className="text-xs text-destructive">
                    当前标题 {titleRunes} 字，超出 30 字可能被闲鱼截断。
                  </p>
                )}
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="relist-desc" className="text-xs font-medium">
                  商品描述
                </Label>
                <Textarea
                  id="relist-desc"
                  rows={4}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="说明交付内容、自动发货方式与售后规则…"
                />
              </div>

              {(preview?.old_title || preview?.old_description) && (
                <details className="rounded-md border border-dashed bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
                  <summary className="cursor-pointer select-none font-medium text-foreground/80">
                    查看原商品标题与描述对比
                  </summary>
                  <div className="mt-2 space-y-1.5 text-[11px] leading-relaxed">
                    {preview.old_title && (
                      <div>
                        <span className="font-medium text-foreground/80">原标题：</span>
                        <span>{preview.old_title}</span>
                      </div>
                    )}
                    {preview.old_description && (
                      <div className="whitespace-pre-wrap break-words">
                        <span className="font-medium text-foreground/80">原描述：</span>
                        {preview.old_description}
                      </div>
                    )}
                  </div>
                </details>
              )}
            </div>

            {/* Price & Image Refresh */}
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="rounded-lg border bg-card p-3.5 space-y-1.5">
                <div className="flex items-center justify-between">
                  <Label htmlFor="relist-price" className="text-xs font-medium">
                    新链接售价 (¥)
                  </Label>
                  {preview && (
                    <span className="text-xs text-muted-foreground tabular-nums">
                      原价 {formatPrice(preview.old_price_cny)}
                    </span>
                  )}
                </div>
                <Input
                  id="relist-price"
                  type="number"
                  step="0.01"
                  min="0.01"
                  value={priceStr}
                  onChange={(e) => setPriceStr(e.target.value)}
                />
              </div>

              <label className="flex cursor-pointer items-center justify-between gap-3 rounded-lg border bg-card p-3.5">
                <div className="min-w-0 space-y-0.5">
                  <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                    <ImageIcon className="size-3.5 text-muted-foreground shrink-0" />
                    <span>自动微调图片防判重</span>
                  </div>
                  <div className="text-[11px] text-muted-foreground leading-snug">
                    {preview && preview.image_count > 0
                      ? `轻微处理 ${preview.image_count} 张原图特征，避免重复铺货限流`
                      : '轻微裁切重编码原图，避免重复发品限流'}
                  </div>
                </div>
                <Switch
                  checked={refreshImage}
                  onCheckedChange={setRefreshImage}
                  aria-label="自动微调图片防重复"
                />
              </label>
            </div>

            {/* Publish Timing */}
            <div className="space-y-2">
              <Label className="text-xs font-medium text-muted-foreground">发布时间</Label>
              <div className="grid gap-2.5 sm:grid-cols-2">
                <button
                  type="button"
                  role="radio"
                  aria-checked={mode === 'now'}
                  onClick={() => setMode('now')}
                  className={cn(
                    'flex flex-col items-start gap-1 rounded-lg border p-3 text-left transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    mode === 'now'
                      ? 'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15'
                      : 'border-border bg-card hover:bg-muted/40'
                  )}
                >
                  <span className="text-xs font-semibold text-foreground">立即发布新链接</span>
                  <span className="text-[11px] text-muted-foreground">
                    马上发布新商品，并自动下架旧链接
                  </span>
                </button>

                <button
                  type="button"
                  role="radio"
                  aria-checked={mode === 'schedule_peak'}
                  onClick={() => setMode('schedule_peak')}
                  className={cn(
                    'flex flex-col items-start gap-1 rounded-lg border p-3 text-left transition-colors cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
                    mode === 'schedule_peak'
                      ? 'border-primary bg-primary/[0.05] ring-1 ring-primary/20 dark:border-blue-400 dark:bg-primary/15'
                      : 'border-border bg-card hover:bg-muted/40'
                  )}
                >
                  <span className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                    <Clock className="size-3.5 text-muted-foreground" />
                    今晚 20:00 流量高峰发布
                  </span>
                  <span className="text-[11px] text-muted-foreground">
                    晚间高峰自动上架新链接并下架旧链接
                  </span>
                </button>
              </div>
            </div>
          </div>
        )}

        <DialogFooter className="gap-2 sm:flex-row">
          <Button
            type="button"
            variant="outline"
            className="min-h-10"
            disabled={executeMutation.isPending || isLocked(`relist:exec:${itemId}`)}
            onClick={() => onOpenChange(false)}
          >
            取消
          </Button>
          <ActionLockButton
            lockKey={`relist:exec:${itemId}`}
            externalLoading={executeMutation.isPending}
            loadingText="正在执行翻新重发…"
            className="min-h-10 px-5"
            disabled={
              !item ||
              previewLoading ||
              isLocked(`relist:preview:${itemId}`) ||
              !title.trim() ||
              !priceStr.trim() ||
              preview?.compliance_verdict === 'block'
            }
            onAction={() =>
              runLocked(`relist:exec:${itemId}`, () => executeMutation.mutateAsync())
            }
          >
            {mode === 'schedule_peak' ? '预约今晚 20:00 翻新重发' : '确认翻新重发'}
          </ActionLockButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
