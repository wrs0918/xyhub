import * as React from 'react'
import { useSearchParams } from 'react-router-dom'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Clock,
  Copy,
  ExternalLink,
  ImageDown,
  Loader2,
  QrCode,
  RefreshCw,
  Smartphone,
} from 'lucide-react'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, copyToClipboard, errorMessage, formatDateTime } from '@/lib/utils'
import type { PublicReloginInfo, QrPollResponse, QrStartResponse } from '@/types/index'
import { encodeQrMatrix } from '@/utils/qrcode'
import { Button } from '@/components/ui/button'

function renderQrCanvasDataUrl(content: string, pixelSize = 640): string {
  if (!content || typeof document === 'undefined') return ''
  const matrix = encodeQrMatrix(content)
  if (!matrix) return ''

  const margin = 3
  const count = matrix.length
  const totalModules = count + margin * 2
  const scale = Math.max(4, Math.floor(pixelSize / totalModules))
  const size = totalModules * scale

  const canvas = document.createElement('canvas')
  canvas.width = size
  canvas.height = size
  const ctx = canvas.getContext('2d')
  if (!ctx) return ''

  ctx.fillStyle = '#ffffff'
  ctx.fillRect(0, 0, size, size)
  ctx.fillStyle = '#111827'

  for (let r = 0; r < count; r++) {
    for (let c = 0; c < count; c++) {
      if (matrix[r][c]) {
        ctx.fillRect((c + margin) * scale, (r + margin) * scale, scale, scale)
      }
    }
  }
  return canvas.toDataURL('image/png')
}

export function MobileReloginPage() {
  const [searchParams] = useSearchParams()
  const token = (searchParams.get('token') || '').trim()
  const { isLocked, runLocked } = useActionLock()
  const startingQrRef = React.useRef(false)

  const [validating, setValidating] = React.useState(true)
  const [info, setInfo] = React.useState<PublicReloginInfo | null>(null)
  const [tokenError, setTokenError] = React.useState('')

  const [startingQr, setStartingQr] = React.useState(false)
  const [qrSession, setQrSession] = React.useState<QrStartResponse | null>(null)
  const [qrError, setQrError] = React.useState('')
  const [pollState, setPollState] = React.useState<QrPollResponse | null>(null)
  const [secondsLeft, setSecondsLeft] = React.useState(0)
  const [copied, setCopied] = React.useState(false)

  const canvasRef = React.useRef<HTMLCanvasElement | null>(null)
  const reqSeqRef = React.useRef(0)

  React.useEffect(() => {
    document.title = '远程恢复闲鱼登录 · xyhub'
  }, [])

  const startQr = React.useCallback(async () => {
    if (!token || startingQrRef.current) return
    startingQrRef.current = true
    try {
      await runLocked('relogin:qr', async () => {
        const seq = ++reqSeqRef.current
        setStartingQr(true)
        setQrError('')
        setPollState(null)
        try {
          const res = await apiClient.startPublicReloginQr(token)
          if (seq !== reqSeqRef.current) return
          setQrSession(res)
          setSecondsLeft(res.expires_in || 120)
        } catch (err) {
          if (seq !== reqSeqRef.current) return
          setQrError(errorMessage(err, '获取登录二维码失败，请点击下方按钮重试'))
        } finally {
          if (seq === reqSeqRef.current) setStartingQr(false)
        }
      })
    } finally {
      startingQrRef.current = false
    }
  }, [token, runLocked])

  React.useEffect(() => {
    let active = true
    if (!token) {
      setValidating(false)
      setTokenError('链接缺少安全访问令牌，请从管理后台或最新告警通知重新打开重登链接。')
      return
    }
    setValidating(true)
    setTokenError('')
    apiClient
      .getPublicReloginInfo(token)
      .then((res) => {
        if (!active) return
        setInfo(res)
        if (!res.valid) {
          setTokenError(
            res.message || '该一次性重登链接已使用或已过期，请在后台重新生成。'
          )
        } else {
          void startQr()
        }
      })
      .catch((err) => {
        if (!active) return
        setTokenError(errorMessage(err, '重登链接已失效，请重新生成'))
      })
      .finally(() => {
        if (active) setValidating(false)
      })

    return () => {
      active = false
    }
  }, [token, startQr])

  const isConfirmed = pollState?.status === 'confirmed'
  const isTerminal =
    pollState?.status === 'confirmed' ||
    pollState?.status === 'expired' ||
    pollState?.status === 'error'
  const hasTimeLeft = secondsLeft > 0

  React.useEffect(() => {
    if (!qrSession?.session_id || !hasTimeLeft || isTerminal) return
    const timer = window.setInterval(() => {
      setSecondsLeft((prev) => (prev > 0 ? prev - 1 : 0))
    }, 1000)
    return () => window.clearInterval(timer)
  }, [qrSession?.session_id, hasTimeLeft, isTerminal])

  React.useEffect(() => {
    const sid = qrSession?.session_id
    if (!token || !sid || !hasTimeLeft || isTerminal) return

    let cancelled = false
    let timerId: number | null = null

    const schedule = () => {
      if (cancelled) return
      timerId = window.setTimeout(async () => {
        if (cancelled) return
        try {
          const res = await apiClient.pollPublicReloginQr(token, sid)
          if (cancelled) return
          setPollState(res)
          if (res.status === 'confirmed' || res.status === 'expired' || res.status === 'error') {
            cancelled = true
            return
          }
        } catch (err) {
          if (cancelled) return
          setQrError(errorMessage(err, '查询扫码状态失败'))
          cancelled = true
          return
        }
        schedule()
      }, 2500)
    }

    schedule()
    return () => {
      cancelled = true
      if (timerId !== null) window.clearTimeout(timerId)
    }
  }, [token, qrSession?.session_id, hasTimeLeft, isTerminal])

  const qrContent = qrSession?.qr_content || qrSession?.qr_url || ''
  const appJumpUrl = qrSession?.app_jump_url || ''
  const isWeChatWebview = React.useMemo(() => {
    if (typeof navigator === 'undefined') return false
    return /MicroMessenger|wxwork/i.test(navigator.userAgent || '')
  }, [])

  const qrPngDataUrl = React.useMemo(() => {
    if (!qrContent) return ''
    return renderQrCanvasDataUrl(qrContent, 720)
  }, [qrContent])

  React.useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas || !qrContent) return
    const matrix = encodeQrMatrix(qrContent)
    if (!matrix) return
    const margin = 3
    const total = matrix.length + margin * 2
    const dpr = Math.min(3, window.devicePixelRatio || 2)
    const cssSize = 240
    const pxSize = Math.round(cssSize * dpr)
    const scale = pxSize / total
    canvas.width = pxSize
    canvas.height = pxSize
    const ctx = canvas.getContext('2d')
    if (!ctx) return
    ctx.fillStyle = '#ffffff'
    ctx.fillRect(0, 0, pxSize, pxSize)
    ctx.fillStyle = '#111827'
    for (let r = 0; r < matrix.length; r++) {
      for (let c = 0; c < matrix.length; c++) {
        if (matrix[r][c]) {
          ctx.fillRect(
            Math.floor((c + margin) * scale),
            Math.floor((r + margin) * scale),
            Math.ceil(scale),
            Math.ceil(scale)
          )
        }
      }
    }
  }, [qrContent])

  const currentStatus =
    secondsLeft === 0 && !isConfirmed ? 'expired' : pollState?.status || 'waiting'

  const handleDownloadQr = () => {
    if (!qrPngDataUrl) return
    const a = document.createElement('a')
    a.href = qrPngDataUrl
    a.download = `xyhub-relogin-${info?.nickname || 'xianyu'}.png`
    document.body.appendChild(a)
    a.click()
    document.body.removeChild(a)
  }

  return (
    <main className="flex min-h-screen w-full flex-col items-center justify-center bg-gradient-to-b from-blue-50/60 via-background to-background px-4 py-8 dark:from-blue-950/20">
      <div className="w-full max-w-md space-y-5">
        {/* Sunlit Daylight Header */}
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2.5">
            <div className="flex size-9 items-center justify-center rounded-lg bg-primary text-xs font-bold text-primary-foreground shadow-sm">
              XY
            </div>
            <div>
              <h1 className="text-sm font-semibold tracking-tight text-foreground">
                远程恢复闲鱼在线
              </h1>
              <div className="text-xs text-muted-foreground">xyhub 单次授权通道</div>
            </div>
          </div>
          <StatusBadge tone="neutral" label="加密通道" />
        </div>

        {/* Elevated Daylight Card */}
        <div className="rounded-xl border border-border bg-card shadow-sm overflow-hidden">
          {validating ? (
            <div className="flex flex-col items-center justify-center gap-2.5 py-16 text-muted-foreground">
              <Loader2 className="size-6 animate-spin text-foreground" />
              <div className="text-xs font-medium">正在校验重登令牌…</div>
            </div>
          ) : tokenError ? (
            <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
              <div className="flex size-11 items-center justify-center rounded-full bg-destructive/12 text-destructive">
                <AlertCircle className="size-5" />
              </div>
              <div className="space-y-1">
                <h2 className="text-sm font-semibold text-foreground">重登链接不可用</h2>
                <p className="text-xs leading-relaxed text-muted-foreground">{tokenError}</p>
              </div>
            </div>
          ) : isConfirmed ? (
            <div className="space-y-4 px-6 py-10 text-center">
              <div className="mx-auto flex size-12 items-center justify-center rounded-full bg-emerald-500/15 text-emerald-700 dark:text-emerald-300">
                <CheckCircle2 className="size-7" />
              </div>
              <div className="space-y-1">
                <h2 className="text-base font-semibold text-foreground">
                  闲鱼账号已恢复在线
                </h2>
                <p className="text-xs font-medium text-foreground">
                  {pollState?.nickname || info?.nickname || pollState?.account_id || '目标账号'} 已重新连接
                </p>
                <p className="text-xs leading-relaxed text-muted-foreground">
                  {pollState?.message || '自动发货、消息回复与会话保活均已恢复运行，您现在可以关闭此页面。'}
                </p>
              </div>
              <div className="rounded-md border border-border bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
                本次单次授权链接已自动销毁
              </div>
            </div>
          ) : (
            <>
              <div className="border-b border-border/60 px-5 py-4 space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <h2 className="text-sm font-semibold text-foreground">
                    {info?.nickname ? `账号：${info.nickname}` : '恢复闲鱼账号连接'}
                  </h2>
                  {info?.cookie_status && (
                    <StatusBadge
                      tone={info.cookie_status === 'valid' ? 'success' : 'warning'}
                      dot
                      label={info.cookie_status === 'valid' ? '在线' : '待恢复'}
                    />
                  )}
                </div>
                <p className="text-xs text-muted-foreground">
                  {info?.expires_at
                    ? `链接有效期至 ${formatDateTime(info.expires_at)}`
                    : '在手机闲鱼确认授权后即可恢复后台连接'}
                </p>
              </div>

              <div className="space-y-4 p-5">
                {isWeChatWebview && (
                  <div className="rounded-md border border-border bg-muted/30 p-3 text-xs leading-relaxed text-foreground">
                    检测到微信内置浏览器：请点击右上角选择「在浏览器打开」以直接唤起闲鱼，或长按下方二维码保存至相册后打开闲鱼扫一扫。
                  </div>
                )}

                {appJumpUrl && (
                  <Button asChild className="h-11 w-full text-sm font-medium">
                    <a href={appJumpUrl}>
                      <Smartphone className="size-4" />
                      打开闲鱼 App 确认登录
                      <ExternalLink className="size-3.5 opacity-75" />
                    </a>
                  </Button>
                )}

                {/* Status Bar + Countdown */}
                <div className="flex items-center justify-between rounded-md border border-border bg-muted/25 px-3 py-2 text-xs">
                  <div className="flex items-center gap-2 font-medium">
                    <span
                      className={cn(
                        'size-2 rounded-full',
                        currentStatus === 'scanned'
                          ? 'bg-amber-500 animate-pulse'
                          : currentStatus === 'expired'
                            ? 'bg-muted-foreground/40'
                            : 'bg-emerald-500 animate-pulse'
                      )}
                    />
                    <span className="text-foreground">
                      {currentStatus === 'scanned'
                        ? '已扫码，请在闲鱼点击确认登录'
                        : currentStatus === 'expired'
                          ? '二维码已过期，请刷新'
                          : '等待闲鱼扫码确认…'}
                    </span>
                  </div>
                  <span className="inline-flex items-center gap-1 font-mono text-muted-foreground tabular-nums">
                    <Clock className="size-3.5" />
                    {secondsLeft > 0 ? `${secondsLeft}s` : '0s'}
                  </span>
                </div>

                {/* High-DPI QR Code */}
                <div className="relative mx-auto flex size-60 items-center justify-center overflow-hidden rounded-xl border border-border bg-white p-3.5 shadow-2xs">
                  {startingQr ? (
                    <div className="flex flex-col items-center gap-2 text-xs text-slate-600">
                      <Loader2 className="size-7 animate-spin text-slate-800" />
                      <span>正在生成二维码…</span>
                    </div>
                  ) : qrError ? (
                    <div className="flex flex-col items-center gap-2.5 px-4 text-center text-xs text-destructive">
                      <AlertCircle className="size-7" />
                      <span>{qrError}</span>
                      <Button
                        type="button"
                        size="sm"
                        className="h-9 px-4"
                        disabled={startingQr || isLocked('relogin:qr')}
                        onClick={() => void startQr()}
                      >
                        <RefreshCw className="size-3.5" />
                        重试
                      </Button>
                    </div>
                  ) : qrPngDataUrl ? (
                    <>
                      <img
                        src={qrPngDataUrl}
                        alt="闲鱼远程重登二维码（可长按保存）"
                        className="size-full select-all object-contain"
                      />
                      <canvas ref={canvasRef} className="hidden" aria-hidden="true" />
                    </>
                  ) : (
                    <div className="flex flex-col items-center gap-2 text-xs text-slate-600">
                      <QrCode className="size-7" />
                      <span>暂无二维码</span>
                    </div>
                  )}

                  {(currentStatus === 'expired' || currentStatus === 'error') && !startingQr && (
                    <div className="absolute inset-0 flex flex-col items-center justify-center gap-2.5 bg-background/92 backdrop-blur-xs">
                      <span className="text-xs font-medium text-foreground">
                        {pollState?.message || '二维码已超时'}
                      </span>
                      <Button
                        type="button"
                        size="sm"
                        className="h-10 px-4 font-medium"
                        disabled={startingQr || isLocked('relogin:qr')}
                        onClick={() => void startQr()}
                      >
                        <RefreshCw className="size-3.5" />
                        刷新二维码
                      </Button>
                    </div>
                  )}
                </div>

                {/* Clean 3-Line Single-Phone Scan Instructions */}
                <div className="rounded-md border border-border bg-muted/20 p-3 text-xs leading-relaxed text-muted-foreground space-y-1">
                  <div className="font-medium text-foreground">单手机相册扫码步骤</div>
                  <div>1. 长按上方二维码图片保存至相册（或点击下方保存按钮）。</div>
                  <div>2. 打开闲鱼 App 左上角「扫一扫」，从右下角相册选取该二维码。</div>
                  <div>3. 点击确认登录，返回本页等待恢复完成提示。</div>
                </div>

                <div className="grid grid-cols-2 gap-2">
                  {qrPngDataUrl && (
                    <Button
                      type="button"
                      variant="outline"
                      className="h-11 text-xs font-medium"
                      onClick={handleDownloadQr}
                    >
                      <ImageDown className="size-3.5" />
                      保存二维码
                    </Button>
                  )}
                  <Button
                    type="button"
                    variant="outline"
                    className={cn(
                      'h-11 text-xs font-medium',
                      !qrPngDataUrl && 'col-span-2'
                    )}
                    disabled={startingQr || isLocked('relogin:qr')}
                    onClick={() => void startQr()}
                  >
                    <RefreshCw
                      className={cn(
                        'size-3.5',
                        (startingQr || isLocked('relogin:qr')) && 'animate-spin'
                      )}
                    />
                    刷新二维码
                  </Button>
                </div>

                {qrContent && (
                  <Button
                    type="button"
                    variant="ghost"
                    className="h-9 w-full text-xs text-muted-foreground"
                    onClick={async () => {
                      const ok = await copyToClipboard(qrContent)
                      if (ok) {
                        setCopied(true)
                        window.setTimeout(() => setCopied(false), 1800)
                      }
                    }}
                  >
                    {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
                    {copied ? '已复制登录链接' : '复制登录链接'}
                  </Button>
                )}
              </div>
            </>
          )}
        </div>
      </div>
    </main>
  )
}
