import * as React from 'react'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Copy,
  Loader2,
  QrCode,
  RefreshCw,
  Smartphone,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { copyToClipboard, errorMessage, resolveMediaUrl } from '@/lib/utils'
import type { QrPollResponse, QrStartResponse } from '@/types/index'
import { buildQrSvgPath, encodeQrMatrix } from '@/utils/qrcode'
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

export interface QrLoginDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  onSuccess: (msg: string) => void
}

function isLikelyImageUrl(url: string): boolean {
  if (!url) return false
  const lower = url.toLowerCase()
  return (
    lower.startsWith('data:image/') ||
    lower.includes('alicdn.com') ||
    lower.endsWith('.png') ||
    lower.endsWith('.jpg') ||
    lower.endsWith('.jpeg') ||
    lower.endsWith('.gif') ||
    lower.endsWith('.svg')
  )
}

export function QrLoginDialog({ open, onOpenChange, onSuccess }: QrLoginDialogProps) {
  const [session, setSession] = React.useState<QrStartResponse | null>(null)
  const [pollState, setPollState] = React.useState<QrPollResponse | null>(null)
  const [starting, setStarting] = React.useState(false)
  const [error, setError] = React.useState('')
  const [imgFailed, setImgFailed] = React.useState(false)
  const [preferSvg, setPreferSvg] = React.useState(false)
  const [secondsLeft, setSecondsLeft] = React.useState(0)
  const [copied, setCopied] = React.useState(false)

  const onSuccessRef = React.useRef(onSuccess)
  const openRef = React.useRef(open)
  const reqSeqRef = React.useRef(0)

  React.useEffect(() => {
    onSuccessRef.current = onSuccess
  }, [onSuccess])

  React.useEffect(() => {
    openRef.current = open
  }, [open])

  const startNewQr = React.useCallback(async () => {
    const seq = ++reqSeqRef.current
    setStarting(true)
    setError('')
    setPollState(null)
    setImgFailed(false)
    try {
      const res = await apiClient.startQrLogin()
      if (!openRef.current || seq !== reqSeqRef.current) return
      setSession(res)
      setSecondsLeft(res.expires_in || 120)
    } catch (err) {
      if (!openRef.current || seq !== reqSeqRef.current) return
      setError(errorMessage(err, '获取登录二维码失败'))
    } finally {
      if (openRef.current && seq === reqSeqRef.current) {
        setStarting(false)
      }
    }
  }, [])

  React.useEffect(() => {
    if (!open) {
      reqSeqRef.current += 1
      setStarting(false)
      setSession(null)
      setPollState(null)
      setSecondsLeft(0)
      setError('')
      return
    }
    void startNewQr()
  }, [open, startNewQr])

  const hasTimeLeft = secondsLeft > 0
  const terminalStatus =
    pollState?.status === 'confirmed' ||
    pollState?.status === 'expired' ||
    pollState?.status === 'error'

  React.useEffect(() => {
    if (!open || !session?.session_id || !hasTimeLeft || terminalStatus) return
    const timer = window.setInterval(() => {
      setSecondsLeft((prev) => (prev > 0 ? prev - 1 : 0))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [open, session?.session_id, hasTimeLeft, terminalStatus])

  React.useEffect(() => {
    const activeSessionId = session?.session_id
    if (!open || !activeSessionId || !hasTimeLeft || terminalStatus) return

    let cancelled = false
    let timerId: number | null = null

    const scheduleNext = () => {
      if (cancelled) return
      timerId = window.setTimeout(async () => {
        if (cancelled) return
        try {
          const res = await apiClient.pollQrLogin(activeSessionId)
          if (cancelled) return
          setPollState(res)
          if (res.status === 'confirmed') {
            cancelled = true
            onSuccessRef.current(
              res.message || `扫码登录成功：${res.nickname || res.account_id || '闲鱼账号已保存'}`
            )
            return
          }
          if (res.status === 'expired' || res.status === 'error') {
            cancelled = true
            return
          }
        } catch (err) {
          if (cancelled) return
          setError(errorMessage(err, '轮询扫码状态失败'))
          cancelled = true
          return
        }
        scheduleNext()
      }, 2000)
    }

    scheduleNext()

    return () => {
      cancelled = true
      if (timerId !== null) window.clearTimeout(timerId)
    }
  }, [open, session?.session_id, hasTimeLeft, terminalStatus])

  const qrContentText = session?.qr_content || session?.qr_url || ''
  const svgData = React.useMemo(() => {
    if (!qrContentText) return null
    const matrix = encodeQrMatrix(qrContentText)
    return matrix ? buildQrSvgPath(matrix, 2) : null
  }, [qrContentText])

  const imageSrc = React.useMemo(() => {
    if (!session?.qr_url || !isLikelyImageUrl(session.qr_url)) return ''
    return resolveMediaUrl(session.qr_url)
  }, [session?.qr_url])

  const showImage = Boolean(imageSrc && !imgFailed && !preferSvg)
  const currentStatus =
    secondsLeft === 0 && pollState?.status !== 'confirmed'
      ? 'expired'
      : pollState?.status || 'waiting'

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <QrCode className="size-4 text-primary" />
            扫码添加 / 更新闲鱼账号
          </DialogTitle>
          <DialogDescription>
            使用手机闲鱼或手机淘宝 App 扫码授权，系统将自动提取并保存账号 Cookie。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          {/* 3-Step Indicator */}
          <div className="flex items-center justify-center gap-2 text-xs">
            <Badge variant={currentStatus === 'waiting' ? 'default' : 'secondary'}>
              1. 扫码
            </Badge>
            <span className="text-muted-foreground">→</span>
            <Badge variant={currentStatus === 'scanned' ? 'default' : 'secondary'}>
              2. 手机确认
            </Badge>
            <span className="text-muted-foreground">→</span>
            <Badge
              variant={currentStatus === 'confirmed' ? 'default' : 'secondary'}
              className={currentStatus === 'confirmed' ? 'bg-emerald-600 text-white' : undefined}
            >
              3. 自动入库
            </Badge>
          </div>

          {/* QR Box */}
          <div className="relative mx-auto flex size-56 items-center justify-center overflow-hidden rounded-xl border bg-white p-3 shadow-xs">
            {starting ? (
              <div className="flex flex-col items-center gap-2 text-xs text-muted-foreground">
                <Loader2 className="size-7 animate-spin text-primary" />
                <span>正在生成安全二维码…</span>
              </div>
            ) : error ? (
              <div className="flex flex-col items-center gap-2 px-3 text-center text-xs text-destructive">
                <AlertCircle className="size-7" />
                <span>{error}</span>
                <Button type="button" size="sm" onClick={() => void startNewQr()}>
                  重新获取
                </Button>
              </div>
            ) : currentStatus === 'confirmed' ? (
              <div className="flex flex-col items-center gap-2 text-center text-emerald-600">
                <CheckCircle2 className="size-10" />
                <div className="text-sm font-semibold">授权成功！</div>
                <div className="text-xs text-muted-foreground">
                  {pollState?.nickname || pollState?.account_id || '账号 Cookie 已自动保存'}
                </div>
              </div>
            ) : (
              <>
                {showImage ? (
                  <img
                    src={imageSrc}
                    alt="闲鱼扫码登录二维码"
                    className="size-full object-contain"
                    referrerPolicy="no-referrer"
                    onError={() => setImgFailed(true)}
                  />
                ) : svgData ? (
                  <svg
                    viewBox={svgData.viewBox}
                    className="size-full"
                    shapeRendering="crispEdges"
                    aria-label="闲鱼扫码登录二维码"
                  >
                    <rect width="100%" height="100%" fill="#ffffff" />
                    <path d={svgData.d} fill="#111827" />
                  </svg>
                ) : (
                  <div className="flex flex-col items-center gap-2 px-3 text-center text-xs text-muted-foreground">
                    <QrCode className="size-8" />
                    <span>请复制下方链接在闲鱼中打开</span>
                  </div>
                )}

                {(currentStatus === 'expired' || currentStatus === 'error') && (
                  <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-background/85 backdrop-blur-xs">
                    <span className="text-xs font-medium">
                      {pollState?.message || '二维码已过期'}
                    </span>
                    <Button type="button" size="sm" onClick={() => void startNewQr()}>
                      <RefreshCw className="size-3.5" />
                      点击刷新
                    </Button>
                  </div>
                )}
              </>
            )}
          </div>

          {/* Status Bar */}
          <div className="flex flex-col items-center gap-1.5 text-center">
            {currentStatus === 'scanned' ? (
              <Badge variant="outline" className="gap-1 border-sky-500/40 bg-sky-500/10 text-sky-700 dark:text-sky-400">
                <Smartphone className="size-3.5" />
                已扫码，请在手机端点击「确认登录」
              </Badge>
            ) : currentStatus === 'confirmed' ? (
              <Badge className="bg-emerald-600 text-white">已完成绑定</Badge>
            ) : currentStatus === 'expired' ? (
              <Badge variant="outline" className="border-amber-500/40 text-amber-600">
                二维码已过期，请点击刷新
              </Badge>
            ) : (
              <span className="text-xs text-muted-foreground">
                等待扫码中 {secondsLeft > 0 ? `（剩余 ${secondsLeft}s）` : ''}
              </span>
            )}

            {session && imageSrc && svgData && (
              <button
                type="button"
                onClick={() => setPreferSvg((v) => !v)}
                className="text-xs text-primary hover:underline cursor-pointer"
              >
                切换为{preferSvg ? '官方原图二维码' : '本地矢量二维码'}
              </button>
            )}
          </div>

          {qrContentText && (
            <div className="flex items-center gap-2">
              <Input readOnly value={qrContentText} className="h-8 font-mono text-xs" />
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={async () => {
                  const ok = await copyToClipboard(qrContentText)
                  if (ok) {
                    setCopied(true)
                    toast.success('扫码链接已复制')
                    window.setTimeout(() => setCopied(false), 1800)
                  }
                }}
              >
                {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
                {copied ? '已复制' : '复制'}
              </Button>
            </div>
          )}
        </div>

        <DialogFooter className="flex items-center justify-between sm:justify-between">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            disabled={starting}
            onClick={() => void startNewQr()}
          >
            <RefreshCw className={`size-3.5 ${starting ? 'animate-spin' : ''}`} />
            刷新二维码
          </Button>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
