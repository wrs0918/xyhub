import * as React from 'react'
import { useSearchParams } from 'react-router-dom'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Clock,
  Copy,
  Gift,
  Loader2,
  ShieldCheck,
  Ticket,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { copyToClipboard, errorMessage, formatDateTime } from '@/lib/utils'
import type { RedeemResult } from '@/types/index'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

export function RedeemPage() {
  const [searchParams] = useSearchParams()
  const initialCode = searchParams.get('code')?.trim().toUpperCase() || ''

  const [code, setCode] = React.useState(initialCode)
  const [contact, setContact] = React.useState('')
  const [loading, setLoading] = React.useState(false)
  const [error, setError] = React.useState('')
  const [result, setResult] = React.useState<RedeemResult | null>(null)
  const [copied, setCopied] = React.useState(false)

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    const normalized = code.trim().toUpperCase()
    if (!normalized) {
      setError('请输入兑换码（例如 XY-XXXX-XXXX-XXXX）')
      return
    }
    setError('')
    setLoading(true)
    try {
      const res = await apiClient.redeemPublicCode({
        code: normalized,
        ...(contact.trim() ? { contact: contact.trim() } : {}),
      })
      if (!res.ok) {
        setError(res.error || res.message || '兑换失败，请核对兑换码是否正确')
        setResult(null)
      } else {
        setResult(res)
        toast.success('提取成功，请及时保存发货内容')
      }
    } catch (err) {
      setError(errorMessage(err, '兑换码无效、已过期或系统繁忙，请稍后重试'))
      setResult(null)
    } finally {
      setLoading(false)
    }
  }

  const handleCopy = async () => {
    if (!result?.delivered_content) return
    const ok = await copyToClipboard(result.delivered_content)
    if (ok) {
      setCopied(true)
      toast.success('发货内容已复制到剪贴板')
      window.setTimeout(() => setCopied(false), 2000)
    } else {
      toast.error('复制失败，请手动长按复制')
    }
  }

  return (
    <div className="relative flex min-h-screen w-full flex-col items-center justify-center bg-background px-4 py-10">
      <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(ellipse_at_top,color-mix(in_oklab,var(--primary)_12%,transparent),transparent_60%)]" />

      <div className="relative z-10 w-full max-w-md space-y-4">
        {/* Brand Header */}
        <div className="text-center space-y-2">
          <div className="mx-auto flex size-12 items-center justify-center rounded-2xl bg-primary text-primary-foreground shadow-sm">
            <Gift className="size-6" />
          </div>
          <h1 className="text-2xl font-bold tracking-tight">自助提卡中心</h1>
          <p className="text-sm text-muted-foreground">
            输入您购买后收到的兑换码，即时安全提取商品凭证与使用说明
          </p>
        </div>

        <Card className="shadow-lg">
          <CardHeader className="pb-3">
            <CardTitle className="flex items-center gap-2 text-base">
              <Ticket className="size-4 text-primary" />
              兑换码提取
            </CardTitle>
            <CardDescription>无需注册登录，输入兑换码即可自助获取</CardDescription>
          </CardHeader>

          <CardContent className="space-y-4">
            <form onSubmit={(e) => void handleSubmit(e)} className="space-y-3.5">
              {error && (
                <Alert variant="destructive">
                  <AlertCircle className="size-4" />
                  <AlertDescription className="text-xs">{error}</AlertDescription>
                </Alert>
              )}

              <div className="space-y-1.5">
                <Label htmlFor="redeem-code">兑换码 *</Label>
                <Input
                  id="redeem-code"
                  value={code}
                  onChange={(e) => setCode(e.target.value.toUpperCase())}
                  placeholder="XY-XXXX-XXXX-XXXX"
                  className="font-mono text-base tracking-wider uppercase"
                  autoComplete="off"
                  disabled={loading}
                  required
                />
              </div>

              <div className="space-y-1.5">
                <Label htmlFor="redeem-contact" className="text-xs text-muted-foreground">
                  联系方式 / 备注（选填，便于售后核对）
                </Label>
                <Input
                  id="redeem-contact"
                  value={contact}
                  onChange={(e) => setContact(e.target.value)}
                  placeholder="微信号 / 邮箱（可选）"
                  disabled={loading}
                />
              </div>

              <Button type="submit" className="w-full" size="lg" disabled={loading}>
                {loading ? (
                  <>
                    <Loader2 className="size-4 animate-spin" />
                    正在校验并提取…
                  </>
                ) : (
                  '立即提取'
                )}
              </Button>
            </form>

            {/* Delivered Result Panel */}
            {result?.ok && (
              <div className="space-y-3 border-t pt-4">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2 text-sm font-semibold text-emerald-700 dark:text-emerald-400">
                    <CheckCircle2 className="size-4 shrink-0" />
                    <span>{result.product_name || '商品提取成功'}</span>
                  </div>
                  <Badge variant="outline" className="text-[11px] font-mono">
                    {result.code}
                  </Badge>
                </div>

                <div className="space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-medium text-muted-foreground">
                      发货内容与使用指引
                    </span>
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      onClick={() => void handleCopy()}
                    >
                      {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
                      {copied ? '已复制' : '一键复制'}
                    </Button>
                  </div>
                  <pre className="max-h-72 overflow-auto rounded-lg border bg-muted/50 p-3.5 font-mono text-xs leading-relaxed whitespace-pre-wrap break-all text-foreground">
                    {result.delivered_content || '（已核销，暂无额外文本内容）'}
                  </pre>
                </div>

                {result.warranty_notice && (
                  <Alert>
                    <ShieldCheck className="size-4" />
                    <AlertTitle className="text-xs">质保与使用须知</AlertTitle>
                    <AlertDescription className="text-xs leading-relaxed">
                      {result.warranty_notice}
                    </AlertDescription>
                  </Alert>
                )}

                {result.redeemed_at && (
                  <div className="text-[11px] text-muted-foreground text-right">
                    核销时间：{formatDateTime(result.redeemed_at)}
                  </div>
                )}
              </div>
            )}
          </CardContent>
        </Card>

        {/* 24h Re-query Notice */}
        <div className="flex items-start gap-2 rounded-xl border bg-card/70 px-3.5 py-3 text-xs text-muted-foreground">
          <Clock className="mt-0.5 size-4 shrink-0 text-primary" />
          <p className="leading-relaxed">
            <strong>24 小时内支持重复查询：</strong>
            如不慎关闭页面，在首次提取后的 24 小时内重新输入同一兑换码即可再次查看已发放的内容。请及时复制妥善保存，勿泄露给他人。
          </p>
        </div>
      </div>
    </div>
  )
}
