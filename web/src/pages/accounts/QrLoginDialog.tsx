import * as React from 'react'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  ExternalLink,
  Loader2,
  QrCode,
  RefreshCw,
  Smartphone,
} from 'lucide-react'
import { toast } from 'sonner'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, copyToClipboard, errorMessage, resolveMediaUrl } from '@/lib/utils'
import type { QrPollResponse, QrStartResponse } from '@/types/index'
import { buildQrSvgPath, encodeQrMatrix } from '@/utils/qrcode'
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
  const { isLocked, runLocked } = useActionLock()
  const startingRef = React.useRef(false)
  const [session, setSession] = React.useState<QrStartResponse | null>(null)
  const [pollState, setPollState] = React.useState<QrPollResponse | null>(null)
  const [starting, setStarting] = React.useState(false)
  const [error, setError] = React.useState('')
  const [imgFailed, setImgFailed] = React.useState(false)
  const [preferSvg, setPreferSvg] = React.useState(false)
  const [secondsLeft, setSecondsLeft] = React.useState(0)
  const [copied, setCopied] = React.useState(false)
  const [showFallbackLink, setShowFallbackLink] = React.useState(false)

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
    if (startingRef.current) return
    startingRef.current = true
    try {
      await runLocked('qr:start', async () => {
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
      })
    } finally {
      startingRef.current = false
    }
  }, [runLocked])

  React.useEffect(() => {
    if (!open) {
      reqSeqRef.current += 1
      setStarting(false)
      setSession(null)
      setPollState(null)
      setSecondsLeft(0)
      setError('')
      setShowFallbackLink(false)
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
              res.message || `扫码登录成功：${res.nickname || res.account_id || '账号已连接'}`
            )
            return
          }
          if (res.status === 'expired' || res.status === 'error') {
            cancelled = true
            return
          }
        } catch (err) {
          if (cancelled) return
          setError(errorMessage(err, '查询扫码结果失败'))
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

  const steps = [
    { num: '1', text: '打开闲鱼 App' },
    { num: '2', text: '点击左上角扫一扫' },
    { num: '3', text: '扫码并确认登录' },
  ]

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="text-base font-semibold">扫码绑定闲鱼账号</DialogTitle>
          <DialogDescription className="text-xs">
            使用手机闲鱼 App 扫描二维码并确认授权，系统将自动保存会话并持续保活。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4">
          {/* Minimal 3-Step Strip */}
          <div
            aria-label="扫码步骤"
            className="grid grid-cols-3 gap-2 rounded-lg border border-border bg-muted/30 px-3 py-2 text-xs"
          >
            {steps.map((step) => (
              <div key={step.num} className="flex items-center gap-1.5 min-w-0">
                <span className="flex size-4 shrink-0 items-center justify-center rounded bg-primary/10 font-mono text-[10px] font-semibold text-primary dark:bg-primary/20 dark:text-blue-300">
                  {step.num}
                </span>
                <span className="truncate text-muted-foreground">{step.text}</span>
              </div>
            ))}
          </div>

          {/* QR Code Surface */}
          <div className="relative mx-auto flex size-56 items-center justify-center overflow-hidden rounded-xl border border-border bg-white p-3.5 shadow-2xs">
            {starting ? (
              <div className="flex flex-col items-center gap-2 text-xs text-slate-600">
                <Loader2 className="size-7 animate-spin text-slate-800" />
                <span>正在生成二维码…</span>
              </div>
            ) : error ? (
              <div className="flex flex-col items-center gap-2.5 px-3 text-center text-xs text-destructive">
                <AlertCircle className="size-7" />
                <span>{error}</span>
                <Button
                  type="button"
                  size="sm"
                  className="min-h-9"
                  disabled={starting || isLocked('qr:start')}
                  onClick={() => void startNewQr()}
                >
                  重新生成
                </Button>
              </div>
            ) : currentStatus === 'confirmed' ? (
              <div className="flex flex-col items-center gap-2 text-center text-emerald-700">
                <CheckCircle2 className="size-10" />
                <div className="text-sm font-semibold">账号绑定成功</div>
                <div className="text-xs text-slate-600">
                  {pollState?.nickname || pollState?.account_id || '已连接至系统'}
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
                    role="img"
                    aria-label="闲鱼扫码登录二维码"
                  >
                    <rect width="100%" height="100%" fill="#ffffff" />
                    <path d={svgData.d} fill="#111827" />
                  </svg>
                ) : (
                  <div className="flex flex-col items-center gap-2 px-3 text-center text-xs text-slate-600">
                    <QrCode className="size-7" />
                    <span>请使用下方按钮唤起闲鱼 App</span>
                  </div>
                )}

                {(currentStatus === 'expired' || currentStatus === 'error') && (
                  <div className="absolute inset-0 flex flex-col items-center justify-center gap-2.5 bg-background/92 backdrop-blur-xs">
                    <span className="text-xs font-medium text-foreground">
                      {pollState?.message || '二维码已过期'}
                    </span>
                    <Button
                      type="button"
                      size="sm"
                      className="min-h-9"
                      disabled={starting || isLocked('qr:start')}
                      onClick={() => void startNewQr()}
                    >
                      <RefreshCw className="size-3.5" />
                      刷新二维码
                    </Button>
                  </div>
                )}
              </>
            )}
          </div>

          {/* Live Status Indicator */}
          <div className="flex flex-col items-center gap-1.5 text-center">
            {currentStatus === 'scanned' ? (
              <StatusBadge
                tone="warning"
                dot
                label="已扫码，请在手机闲鱼上点击确认登录"
              />
            ) : currentStatus === 'confirmed' ? (
              <StatusBadge tone="success" dot label="授权成功，已启用自动保活" />
            ) : currentStatus === 'expired' ? (
              <StatusBadge tone="neutral" label="二维码已过期，请刷新后重扫" />
            ) : (
              <div className="text-xs text-muted-foreground tabular-nums">
                等待手机扫码{secondsLeft > 0 ? ` · ${secondsLeft}s 后过期` : ''}
              </div>
            )}

            {session && imageSrc && svgData && (
              <button
                type="button"
                onClick={() => setPreferSvg((v) => !v)}
                className="text-xs text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer"
              >
                切换为{preferSvg ? '官方原图二维码' : '高对比度矢量二维码'}
              </button>
            )}
          </div>

          {/* Direct Mobile App Jump Button */}
          {session?.app_jump_url && currentStatus !== 'confirmed' && (
            <Button asChild variant="outline" className="min-h-10 w-full text-xs font-medium">
              <a href={session.app_jump_url}>
                <Smartphone className="size-3.5" />
                当前在手机上浏览？直接唤起闲鱼 App
                <ExternalLink className="size-3 opacity-70" />
              </a>
            </Button>
          )}

          {/* Optional Fallback Link Disclosure */}
          {qrContentText && currentStatus !== 'confirmed' && (
            <div className="rounded-lg border border-border bg-muted/20 px-3 py-2">
              <button
                type="button"
                aria-expanded={showFallbackLink}
                onClick={() => setShowFallbackLink((v) => !v)}
                className="flex w-full items-center justify-between text-left text-xs text-muted-foreground hover:text-foreground cursor-pointer"
              >
                <span>复制登录链接发送到手机</span>
                {showFallbackLink ? (
                  <ChevronDown className="size-3.5" />
                ) : (
                  <ChevronRight className="size-3.5" />
                )}
              </button>
              {showFallbackLink && (
                <div className="mt-2 flex items-center gap-2">
                  <Input
                    readOnly
                    aria-label="闲鱼扫码登录链接"
                    value={qrContentText}
                    className="h-8 font-mono text-xs"
                  />
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-8 shrink-0 text-xs"
                    onClick={async () => {
                      const ok = await copyToClipboard(qrContentText)
                      if (ok) {
                        setCopied(true)
                        toast.success('登录链接已复制')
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
          )}
        </div>

        <DialogFooter className="flex items-center justify-between gap-2 sm:justify-between">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="min-h-9 text-xs"
            disabled={starting || isLocked('qr:start')}
            onClick={() => void startNewQr()}
          >
            <RefreshCw
              className={cn(
                'size-3.5',
                (starting || isLocked('qr:start')) && 'animate-spin'
              )}
            />
            重新获取
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-9 px-4 text-xs"
            onClick={() => onOpenChange(false)}
          >
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
