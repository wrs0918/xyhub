import * as React from 'react'
import { useSearchParams } from 'react-router-dom'
import {
  AlertCircle,
  Check,
  ClipboardPaste,
  Copy,
  Loader2,
  Ticket,
  X,
} from 'lucide-react'
import { toast } from 'sonner'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { copyToClipboard, errorMessage, formatDateTime } from '@/lib/utils'
import type { RedeemResult } from '@/types/index'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

export function RedeemPage() {
  const [searchParams] = useSearchParams()
  const initialCode = searchParams.get('code')?.trim().toUpperCase() || ''
  const { isLocked, runLocked } = useActionLock()
  const submittingRef = React.useRef(false)

  const [code, setCode] = React.useState(initialCode)
  const [contact, setContact] = React.useState('')
  const [loading, setLoading] = React.useState(false)
  const [error, setError] = React.useState('')
  const [result, setResult] = React.useState<RedeemResult | null>(null)
  const [copied, setCopied] = React.useState(false)

  const handlePasteFromClipboard = async () => {
    try {
      if (!navigator.clipboard?.readText) {
        toast.info('请在输入框内长按粘贴')
        return
      }
      const raw = await navigator.clipboard.readText()
      const match = raw.match(/XY-[A-Z0-9-]{6,}/i)
      const cleaned = (match ? match[0] : raw).trim().toUpperCase()
      if (cleaned) {
        setCode(cleaned)
        setError('')
        toast.success('已粘贴兑换码')
      } else {
        toast.info('剪贴板中未检测到兑换码')
      }
    } catch {
      toast.info('浏览器未授权读取剪贴板，请在输入框内手动粘贴')
    }
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (loading || submittingRef.current || isLocked('redeem:submit')) return
    const normalized = code.trim().toUpperCase()
    if (!normalized) {
      setError('请输入兑换码（格式如 XY-XXXX-XXXX-XXXX）')
      return
    }
    submittingRef.current = true
    try {
      await runLocked('redeem:submit', async () => {
        setError('')
        setLoading(true)
        try {
          const res = await apiClient.redeemPublicCode({
            code: normalized,
            ...(contact.trim() ? { contact: contact.trim() } : {}),
          })
          if (!res.ok) {
            setError(res.error || res.message || '提取失败，请核对兑换码是否正确')
            setResult(null)
          } else {
            setResult(res)
            setCopied(false)
            toast.success('商品提取成功，请及时复制保存')
          }
        } catch (err) {
          setError(errorMessage(err, '兑换码无效、已过期或网络繁忙，请核对后重试'))
          setResult(null)
        } finally {
          setLoading(false)
        }
      })
    } finally {
      submittingRef.current = false
    }
  }

  const busy = loading || isLocked('redeem:submit')

  const handleCopy = async () => {
    if (!result?.delivered_content) return
    const ok = await copyToClipboard(result.delivered_content)
    if (ok) {
      setCopied(true)
      toast.success('发货内容已复制到剪贴板')
      window.setTimeout(() => setCopied(false), 2500)
    } else {
      toast.error('自动复制受限，请直接选中下方文本框内容复制')
    }
  }

  return (
    <main className="flex min-h-screen w-full flex-col items-center justify-center bg-gradient-to-b from-blue-50/60 via-background to-background px-4 py-12 dark:from-blue-950/20">
      <div className="w-full max-w-md space-y-6">
        {/* Sunlit Daylight Brand Header */}
        <div className="space-y-2 text-center">
          <div className="mx-auto flex size-10 items-center justify-center rounded-xl bg-primary text-primary-foreground shadow-sm">
            <Ticket className="size-4" />
          </div>
          <div className="space-y-1">
            <h1 className="text-xl font-semibold tracking-tight text-foreground">
              自助提卡中心
            </h1>
            <p className="text-xs text-muted-foreground">
              无需注册登录 · 输入兑换码即时提取卡密与使用说明
            </p>
          </div>
        </div>

        {/* Elevated Daylight Redemption Card */}
        <div className="rounded-xl border border-border bg-card p-6 shadow-sm space-y-5">
          <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
            {error && (
              <Alert variant="destructive" className="py-2.5">
                <AlertCircle className="size-4" />
                <AlertDescription className="text-xs leading-relaxed">
                  {error}
                </AlertDescription>
              </Alert>
            )}

            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="redeem-code" className="text-xs font-medium">
                  兑换码 *
                </Label>
                <button
                  type="button"
                  onClick={() => void handlePasteFromClipboard()}
                  disabled={busy}
                  className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground cursor-pointer disabled:opacity-50"
                >
                  <ClipboardPaste className="size-3.5" />
                  粘贴剪贴板
                </button>
              </div>
              <div className="relative">
                <Input
                  id="redeem-code"
                  value={code}
                  onChange={(e) => setCode(e.target.value.toUpperCase())}
                  placeholder="XY-ABCD-1234-EFGH"
                  className="h-11 pr-10 font-mono text-sm tracking-wider uppercase"
                  spellCheck={false}
                  autoComplete="off"
                  disabled={busy}
                  required
                />
                {code && !busy && (
                  <button
                    type="button"
                    onClick={() => setCode('')}
                    aria-label="清空已输入的兑换码"
                    className="absolute top-1/2 right-2 flex size-7 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground cursor-pointer"
                  >
                    <X className="size-3.5" />
                  </button>
                )}
              </div>
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="redeem-contact" className="text-xs font-medium text-muted-foreground">
                联系方式（选填，用于售后查询核对）
              </Label>
              <Input
                id="redeem-contact"
                value={contact}
                onChange={(e) => setContact(e.target.value)}
                placeholder="手机号、微信号或邮箱"
                className="h-10 text-sm"
                disabled={busy}
              />
            </div>

            <Button
              type="submit"
              className="h-11 w-full text-sm font-medium"
              disabled={busy}
            >
              {busy && <Loader2 className="size-4 animate-spin" />}
              {busy ? '正在核验提取…' : '立即提取商品'}
            </Button>
          </form>

          {/* Delivered Result Panel */}
          {result?.ok && (
            <div className="space-y-3.5 border-t border-border pt-5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <StatusBadge tone="success" dot label="已提取" />
                  <span className="truncate text-sm font-semibold text-foreground">
                    {result.product_name || '商品凭证'}
                  </span>
                </div>
                <code className="rounded border border-border bg-muted/40 px-2 py-0.5 font-mono text-[11px] text-muted-foreground">
                  {result.code}
                </code>
              </div>

              <div className="space-y-1.5">
                <div className="text-xs text-muted-foreground">
                  卡密凭证与使用说明（请妥善保存）：
                </div>
                <pre className="max-h-72 overflow-auto rounded-md border border-border bg-muted/25 p-3.5 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all text-foreground select-all">
                  {result.delivered_content || '（已完成核销，无附加文本内容）'}
                </pre>
              </div>

              <Button
                type="button"
                variant={copied ? 'outline' : 'default'}
                className="h-10 w-full text-sm font-medium"
                onClick={() => void handleCopy()}
                disabled={!result.delivered_content}
              >
                {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
                {copied ? '已复制到剪贴板' : '复制全部发货内容'}
              </Button>

              {result.warranty_notice && (
                <div className="rounded-md border border-border bg-muted/20 p-3 text-xs space-y-1">
                  <div className="font-medium text-foreground">售后保障与使用须知</div>
                  <p className="leading-relaxed text-muted-foreground">
                    {result.warranty_notice}
                  </p>
                </div>
              )}

              {result.redeemed_at && (
                <div className="text-right text-[11px] text-muted-foreground tabular-nums">
                  提取时间：{formatDateTime(result.redeemed_at)}
                </div>
              )}
            </div>
          )}
        </div>

        {/* Quiet Reassurance Note */}
        <p className="text-center text-xs leading-relaxed text-muted-foreground">
          首次提取后的 24 小时内，凭原兑换码可在本页重复查询并复制发货内容。
        </p>
      </div>
    </main>
  )
}
