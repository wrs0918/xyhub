import * as React from 'react'
import {
  AlertCircle,
  CheckCircle2,
  Compass,
  Cookie,
  Globe,
  Loader2,
  MousePointerClick,
  Power,
  RefreshCw,
} from 'lucide-react'
import { toast } from 'sonner'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type {
  Account,
  BrowserInteractiveState,
  BrowserSessionActionPayload,
} from '@/types/index'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

const DEFAULT_LOGIN_URL = 'https://www.goofish.com/im'
const DRAG_THRESHOLD_PX = 8
const POLL_INTERVAL_MS = 1500

export interface BrowserKeeperDialogProps {
  open: boolean
  account: Account | null
  onOpenChange: (open: boolean) => void
  onSuccess?: (msg: string) => void
}

interface DragTracking {
  pointerId: number
  startClientX: number
  startClientY: number
  startRelX: number
  startRelY: number
  curRelX: number
  curRelY: number
  isDrag: boolean
}

interface ClickRipple {
  x: number
  y: number
  id: number
}

function buildScreenshotSrc(b64?: string): string {
  if (!b64) return ''
  if (b64.startsWith('data:image/')) return b64
  const mime = b64.startsWith('/9j/') ? 'image/jpeg' : 'image/png'
  return `data:${mime};base64,${b64}`
}

function clamp(val: number, min: number, max: number): number {
  return Math.max(min, Math.min(max, val))
}

function formatCountdown(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return '0s'
  const m = Math.floor(sec / 60)
  const s = Math.floor(sec % 60)
  return m > 0 ? `${m}分${String(s).padStart(2, '0')}秒` : `${s}秒`
}

export function BrowserKeeperDialog({
  open,
  account,
  onOpenChange,
  onSuccess,
}: BrowserKeeperDialogProps) {
  const { isLocked, runLocked } = useActionLock()

  const [state, setState] = React.useState<BrowserInteractiveState | null>(null)
  const [starting, setStarting] = React.useState(false)
  const [acting, setActing] = React.useState(false)
  const [stopping, setStopping] = React.useState(false)
  const [error, setError] = React.useState('')
  const [dragVisual, setDragVisual] = React.useState<DragTracking | null>(null)
  const [clickRipple, setClickRipple] = React.useState<ClickRipple | null>(null)

  const viewportRef = React.useRef<HTMLDivElement | null>(null)
  const dragRef = React.useRef<DragTracking | null>(null)
  const startingRef = React.useRef(false)
  const actionInFlightRef = React.useRef(false)
  const activeSessionAccountIdRef = React.useRef<number | null>(null)
  const notifiedSuccessRef = React.useRef(false)
  const reqSeqRef = React.useRef(0)
  const pollEpochRef = React.useRef(0)
  const openRef = React.useRef(open)
  const accountRef = React.useRef(account)
  const onSuccessRef = React.useRef(onSuccess)
  const rippleTimerRef = React.useRef<number | null>(null)

  React.useEffect(() => {
    openRef.current = open
  }, [open])

  React.useEffect(() => {
    accountRef.current = account
  }, [account])

  React.useEffect(() => {
    onSuccessRef.current = onSuccess
  }, [onSuccess])

  const maybeNotifySuccess = React.useCallback((nextState: BrowserInteractiveState) => {
    if (nextState.logged_in && nextState.synced && !notifiedSuccessRef.current) {
      notifiedSuccessRef.current = true
      const acc = accountRef.current
      const displayName =
        nextState.nickname ||
        acc?.nickname ||
        nextState.account_key ||
        acc?.account_id ||
        `账号 #${nextState.account_id}`
      onSuccessRef.current?.(
        `${displayName}：已保存 30 天长效托管浏览器会话，后续将自动无感续期`
      )
    }
  }, [])

  const stopActiveSession = React.useCallback(async (explicitAccountId?: number) => {
    const targetId = explicitAccountId ?? activeSessionAccountIdRef.current
    if (!targetId) return
    if (activeSessionAccountIdRef.current === targetId) {
      activeSessionAccountIdRef.current = null
    }
    try {
      await apiClient.stopBrowserSession(targetId)
    } catch {
      // Best-effort cleanup when closing modal or releasing memory
    }
  }, [])

  // Stable callback: depends ONLY on runLocked (stable identity) + refs. Never depends on isLocked!
  const startSession = React.useCallback(
    async (accId: number, url = DEFAULT_LOGIN_URL) => {
      if (startingRef.current) return
      startingRef.current = true
      try {
        await runLocked('bk:start', async () => {
          const seq = ++reqSeqRef.current
          pollEpochRef.current += 1
          setStarting(true)
          setError('')
          setDragVisual(null)
          dragRef.current = null
          try {
            const res = await apiClient.startBrowserSession(accId, { url })
            if (!openRef.current || seq !== reqSeqRef.current) {
              // Dialog closed while starting; immediately release browser memory
              void apiClient.stopBrowserSession(accId).catch(() => null)
              return
            }
            activeSessionAccountIdRef.current = accId
            setState(res)
            maybeNotifySuccess(res)
          } catch (err) {
            if (!openRef.current || seq !== reqSeqRef.current) return
            setError(errorMessage(err, '启动托管浏览器失败'))
          } finally {
            if (openRef.current && seq === reqSeqRef.current) {
              setStarting(false)
            }
          }
        })
      } finally {
        startingRef.current = false
      }
    },
    [runLocked, maybeNotifySuccess]
  )

  const sendAction = React.useCallback(
    async (
      payload: BrowserSessionActionPayload,
      options: { lockKey?: string; notifySync?: boolean } = {}
    ) => {
      const acc = accountRef.current
      if (!acc || !openRef.current) return
      const lockKey = options.lockKey || 'bk:action'
      await runLocked(lockKey, async () => {
        const seq = reqSeqRef.current
        const epoch = ++pollEpochRef.current
        actionInFlightRef.current = true
        setActing(true)
        try {
          const res = await apiClient.sendBrowserSessionAction(acc.id, payload)
          if (!openRef.current || seq !== reqSeqRef.current || epoch !== pollEpochRef.current) {
            return
          }
          setError('')
          setState(res)
          maybeNotifySuccess(res)
          if (options.notifySync) {
            if (res.logged_in && res.synced) {
              toast.success('已同步登录凭证并保存 30 天托管浏览器会话')
            } else if (res.message) {
              toast.info(res.message)
            } else {
              toast.info('暂未检测到完整登录态，请先完成扫码或滑块验证')
            }
          }
        } catch (err) {
          if (!openRef.current || seq !== reqSeqRef.current) return
          const msg = errorMessage(err, '执行浏览器操作失败')
          setError(msg)
          toast.error(msg)
        } finally {
          actionInFlightRef.current = false
          if (openRef.current && seq === reqSeqRef.current) {
            setActing(false)
          }
        }
      })
    },
    [runLocked, maybeNotifySuccess]
  )

  // Auto-start session on open; stop and reset on close
  React.useEffect(() => {
    if (!open || !account) {
      reqSeqRef.current += 1
      pollEpochRef.current += 1
      const prevId = activeSessionAccountIdRef.current
      if (prevId !== null) {
        void stopActiveSession(prevId)
      }
      setStarting(false)
      setActing(false)
      setStopping(false)
      setState(null)
      setError('')
      setDragVisual(null)
      setClickRipple(null)
      dragRef.current = null
      notifiedSuccessRef.current = false
      return
    }

    notifiedSuccessRef.current = false
    setState(null)
    setError('')
    void startSession(account.id, DEFAULT_LOGIN_URL)
  }, [open, account?.id, startSession, stopActiveSession])

  // Ensure browser session is released if component unmounts unexpectedly
  React.useEffect(() => {
    return () => {
      if (rippleTimerRef.current !== null) {
        window.clearTimeout(rippleTimerRef.current)
      }
      const prevId = activeSessionAccountIdRef.current
      if (prevId !== null) {
        activeSessionAccountIdRef.current = null
        void apiClient.stopBrowserSession(prevId).catch(() => null)
      }
    }
  }, [])

  // Poll screenshot every 1500ms while open and active
  const sessionActive = Boolean(state?.active)
  const accountId = account?.id ?? null

  React.useEffect(() => {
    if (!open || !accountId || !sessionActive) return

    let cancelled = false
    let timerId: number | null = null

    const scheduleNext = () => {
      if (cancelled) return
      timerId = window.setTimeout(async () => {
        if (cancelled) return
        if (actionInFlightRef.current) {
          scheduleNext()
          return
        }
        const epochBefore = pollEpochRef.current
        try {
          const res = await apiClient.getBrowserSessionScreenshot(accountId)
          if (cancelled) return
          if (epochBefore === pollEpochRef.current) {
            setState(res)
            maybeNotifySuccess(res)
            if (!res.active) {
              activeSessionAccountIdRef.current = null
              cancelled = true
              return
            }
          }
        } catch (err) {
          if (cancelled) return
          const msg = errorMessage(err, '')
          if (msg.includes('404') || msg.includes('未启动') || msg.includes('不存在')) {
            activeSessionAccountIdRef.current = null
            setState((prev) => (prev ? { ...prev, active: false, message: msg } : prev))
            cancelled = true
            return
          }
        }
        scheduleNext()
      }, POLL_INTERVAL_MS)
    }

    scheduleNext()

    return () => {
      cancelled = true
      if (timerId !== null) window.clearTimeout(timerId)
    }
  }, [open, accountId, sessionActive, maybeNotifySuccess])

  const handleCloseAndRelease = async () => {
    if (stopping) return
    setStopping(true)
    try {
      await stopActiveSession(account?.id)
    } finally {
      setStopping(false)
      onOpenChange(false)
    }
  }

  const mapClientToViewport = (clientX: number, clientY: number) => {
    const el = viewportRef.current
    if (!el) return null
    const rect = el.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return null
    const vw = state?.viewport_w || 1280
    const vh = state?.viewport_h || 800
    const normX = clamp((clientX - rect.left) / rect.width, 0, 1)
    const normY = clamp((clientY - rect.top) / rect.height, 0, 1)
    return {
      x: Math.round(normX * vw),
      y: Math.round(normY * vh),
      relX: normX * rect.width,
      relY: normY * rect.height,
    }
  }

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === 'mouse' && e.button !== 0) return
    if (!state?.active || starting || stopping) return
    const el = viewportRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return

    try {
      e.currentTarget.setPointerCapture(e.pointerId)
    } catch {
      // Ignore capture errors on synthetic events
    }

    const relX = clamp(e.clientX - rect.left, 0, rect.width)
    const relY = clamp(e.clientY - rect.top, 0, rect.height)
    const tracking: DragTracking = {
      pointerId: e.pointerId,
      startClientX: e.clientX,
      startClientY: e.clientY,
      startRelX: relX,
      startRelY: relY,
      curRelX: relX,
      curRelY: relY,
      isDrag: false,
    }
    dragRef.current = tracking
    setDragVisual(tracking)
  }

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const current = dragRef.current
    if (!current || current.pointerId !== e.pointerId) return
    const el = viewportRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return

    const relX = clamp(e.clientX - rect.left, 0, rect.width)
    const relY = clamp(e.clientY - rect.top, 0, rect.height)
    const dist = Math.hypot(e.clientX - current.startClientX, e.clientY - current.startClientY)
    const updated: DragTracking = {
      ...current,
      curRelX: relX,
      curRelY: relY,
      isDrag: current.isDrag || dist >= DRAG_THRESHOLD_PX,
    }
    dragRef.current = updated
    setDragVisual(updated)
  }

  const handlePointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    const current = dragRef.current
    if (!current || current.pointerId !== e.pointerId) return
    dragRef.current = null
    setDragVisual(null)

    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) {
        e.currentTarget.releasePointerCapture(e.pointerId)
      }
    } catch {
      // Ignore release errors
    }

    const startMapped = mapClientToViewport(current.startClientX, current.startClientY)
    const endMapped = mapClientToViewport(e.clientX, e.clientY)
    if (!startMapped || !endMapped) return

    const dist = Math.hypot(e.clientX - current.startClientX, e.clientY - current.startClientY)
    if (dist < DRAG_THRESHOLD_PX) {
      const rippleId = Date.now()
      setClickRipple({ x: endMapped.relX, y: endMapped.relY, id: rippleId })
      if (rippleTimerRef.current !== null) {
        window.clearTimeout(rippleTimerRef.current)
      }
      rippleTimerRef.current = window.setTimeout(() => {
        setClickRipple((prev) => (prev?.id === rippleId ? null : prev))
      }, 360)

      void sendAction({
        type: 'click',
        x: endMapped.x,
        y: endMapped.y,
      })
    } else {
      void sendAction({
        type: 'drag',
        x: startMapped.x,
        y: startMapped.y,
        to_x: endMapped.x,
        to_y: endMapped.y,
      })
    }
  }

  const handlePointerCancel = (e: React.PointerEvent<HTMLDivElement>) => {
    const current = dragRef.current
    if (!current || current.pointerId !== e.pointerId) return
    dragRef.current = null
    setDragVisual(null)
    try {
      if (e.currentTarget.hasPointerCapture(e.pointerId)) {
        e.currentTarget.releasePointerCapture(e.pointerId)
      }
    } catch {
      // Ignore release errors
    }
  }

  const screenshotSrc = React.useMemo(
    () => buildScreenshotSrc(state?.screenshot_b64),
    [state?.screenshot_b64]
  )

  const accountLabel = account?.nickname || account?.account_id || '闲鱼账号'
  const isSyncedSuccess = Boolean(state?.logged_in && state?.synced)
  const controlsDisabled = starting || stopping || !state?.active

  const steps = [
    { num: '1', text: '扫码或拖动滑块完成验证' },
    { num: '2', text: '系统自动保存 30 天浏览器环境' },
    { num: '3', text: '关闭弹窗，后续自动无感续期' },
  ]

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-3xl max-h-[92vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle className="flex flex-wrap items-center gap-2 text-base font-semibold">
            <Globe className="size-4 text-primary shrink-0" />
            <span>长效托管浏览器（扫码 / 过滑块）</span>
            {account && (
              <span className="rounded-md border border-border bg-muted/50 px-2 py-0.5 text-xs font-medium text-muted-foreground">
                {accountLabel}
              </span>
            )}
          </DialogTitle>
          <DialogDescription className="text-xs">
            在容器独立浏览器中完成一次扫码登录或安全滑块验证，即可持久化保存完整登录环境，告别 24 小时频繁掉线。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3.5">
          {/* Plain-Chinese 3-Step Strip */}
          <div
            aria-label="托管浏览器操作步骤"
            className="grid grid-cols-1 gap-2 rounded-lg border border-border bg-muted/30 px-3 py-2 text-xs sm:grid-cols-3"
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

          {/* Prominent Emerald Success Banner */}
          {isSyncedSuccess && (
            <div
              role="status"
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-500/40 bg-emerald-50 px-3.5 py-2.5 text-xs text-emerald-900 dark:border-emerald-500/40 dark:bg-emerald-950/40 dark:text-emerald-100"
            >
              <div className="flex items-start gap-2 min-w-0">
                <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-emerald-600 dark:text-emerald-400" />
                <div className="space-y-0.5">
                  <div className="font-semibold">
                    已成功保存 30 天持久化浏览器会话，后续将自动无感续期，可关闭弹窗
                  </div>
                  <div className="text-emerald-800/90 dark:text-emerald-200/90">
                    {state?.nickname || state?.account_key
                      ? `已识别账号：${state.nickname || state.account_key} · `
                      : ''}
                    已同步 {state?.cookies_count ?? 0} 条登录凭证
                  </div>
                </div>
              </div>
              <Button
                type="button"
                size="sm"
                className="min-h-9 shrink-0 bg-emerald-600 text-white hover:bg-emerald-700 dark:bg-emerald-600 dark:hover:bg-emerald-500 text-xs"
                disabled={stopping}
                onClick={() => void handleCloseAndRelease()}
              >
                {stopping ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <Power className="size-3.5" />
                )}
                完成并关闭
              </Button>
            </div>
          )}

          {/* Toolbar */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-9 text-xs"
                disabled={controlsDisabled || isLocked('bk:nav')}
                onClick={() =>
                  void sendAction(
                    { type: 'navigate', url: DEFAULT_LOGIN_URL },
                    { lockKey: 'bk:nav' }
                  )
                }
              >
                {isLocked('bk:nav') ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <Compass className="size-3.5" />
                )}
                前往登录页
              </Button>

              <Button
                type="button"
                variant="outline"
                size="sm"
                className="min-h-9 text-xs"
                disabled={controlsDisabled || isLocked('bk:reload')}
                onClick={() =>
                  void sendAction({ type: 'reload' }, { lockKey: 'bk:reload' })
                }
              >
                <RefreshCw
                  className={cn('size-3.5', isLocked('bk:reload') && 'animate-spin')}
                />
                刷新画面
              </Button>

              <Button
                type="button"
                variant={state?.logged_in && !state?.synced ? 'default' : 'outline'}
                size="sm"
                className="min-h-9 text-xs"
                disabled={controlsDisabled || isLocked('bk:sync')}
                onClick={() =>
                  void sendAction(
                    { type: 'sync' },
                    { lockKey: 'bk:sync', notifySync: true }
                  )
                }
              >
                {isLocked('bk:sync') ? (
                  <Loader2 className="size-3.5 animate-spin" />
                ) : (
                  <Cookie className="size-3.5" />
                )}
                立即同步 Cookie
              </Button>
            </div>

            <div className="flex items-center gap-2 text-xs">
              {isSyncedSuccess ? (
                <StatusBadge tone="success" dot label="已登录并同步" />
              ) : state?.logged_in ? (
                <StatusBadge tone="warning" dot label="已登录，待同步" />
              ) : state?.active ? (
                <StatusBadge tone="neutral" dot pulse label="浏览器运行中" />
              ) : starting ? (
                <StatusBadge tone="neutral" label="正在启动浏览器…" />
              ) : (
                <StatusBadge tone="neutral" label="会话未运行" />
              )}
            </div>
          </div>

          {/* Interactive 16:10 Viewport */}
          <div
            ref={viewportRef}
            role="application"
            aria-label="托管浏览器实时画面，支持点击与按住拖动滑块"
            onPointerDown={handlePointerDown}
            onPointerMove={handlePointerMove}
            onPointerUp={handlePointerUp}
            onPointerCancel={handlePointerCancel}
            className={cn(
              'relative aspect-[16/10] w-full overflow-hidden rounded-xl border border-border bg-muted/40 select-none touch-none shadow-xs',
              state?.active && !starting ? 'cursor-crosshair' : 'cursor-default'
            )}
          >
            {starting ? (
              <div className="flex size-full flex-col items-center justify-center gap-2.5 px-4 text-center text-xs text-muted-foreground">
                <Loader2 className="size-7 animate-spin text-primary" />
                <div className="font-medium text-foreground">正在启动容器托管浏览器…</div>
                <div>首次冷启动约需 3–8 秒，正在加载闲鱼登录页</div>
              </div>
            ) : error && !screenshotSrc ? (
              <div className="flex size-full flex-col items-center justify-center gap-3 px-4 text-center text-xs text-destructive">
                <AlertCircle className="size-7" />
                <div className="max-w-md break-words font-medium">{error}</div>
                {account && (
                  <Button
                    type="button"
                    size="sm"
                    className="min-h-9 text-xs"
                    disabled={starting || isLocked('bk:start')}
                    onClick={() => void startSession(account.id, DEFAULT_LOGIN_URL)}
                  >
                    <RefreshCw className="size-3.5" />
                    重新启动浏览器
                  </Button>
                )}
              </div>
            ) : screenshotSrc ? (
              <>
                <img
                  src={screenshotSrc}
                  alt={state?.title ? `托管浏览器画面：${state.title}` : '托管浏览器实时画面'}
                  draggable={false}
                  className="pointer-events-none size-full object-fill"
                />

                {/* Click feedback ripple */}
                {clickRipple && (
                  <span
                    aria-hidden="true"
                    style={{
                      left: `${clickRipple.x}px`,
                      top: `${clickRipple.y}px`,
                    }}
                    className="pointer-events-none absolute -translate-x-1/2 -translate-y-1/2 size-6 rounded-full border-2 border-primary bg-primary/20 animate-ping"
                  />
                )}

                {/* Live drag trajectory overlay for slider captcha */}
                {dragVisual && (
                  <svg
                    aria-hidden="true"
                    className="pointer-events-none absolute inset-0 size-full"
                  >
                    <circle
                      cx={dragVisual.startRelX}
                      cy={dragVisual.startRelY}
                      r={6}
                      fill="rgba(37, 99, 235, 0.25)"
                      stroke="#2563EB"
                      strokeWidth={2}
                    />
                    {dragVisual.isDrag && (
                      <>
                        <line
                          x1={dragVisual.startRelX}
                          y1={dragVisual.startRelY}
                          x2={dragVisual.curRelX}
                          y2={dragVisual.curRelY}
                          stroke="#2563EB"
                          strokeWidth={2.5}
                          strokeDasharray="6 4"
                          strokeLinecap="round"
                        />
                        <circle
                          cx={dragVisual.curRelX}
                          cy={dragVisual.curRelY}
                          r={7}
                          fill="#2563EB"
                          stroke="#ffffff"
                          strokeWidth={2}
                        />
                      </>
                    )}
                  </svg>
                )}

                {/* Subtle floating drag badge */}
                {dragVisual?.isDrag && (
                  <div className="pointer-events-none absolute top-2.5 left-2.5 inline-flex items-center gap-1.5 rounded-md bg-primary px-2.5 py-1 text-[11px] font-medium text-primary-foreground shadow-sm">
                    <MousePointerClick className="size-3" />
                    拖动滑块中，松开即执行
                  </div>
                )}

                {/* Non-blocking action feedback pill */}
                {acting && (
                  <div className="pointer-events-none absolute top-2.5 right-2.5 inline-flex items-center gap-1.5 rounded-md border border-border/80 bg-background/90 px-2.5 py-1 text-[11px] font-medium text-foreground shadow-xs backdrop-blur-xs">
                    <Loader2 className="size-3 animate-spin text-primary" />
                    正在同步操作…
                  </div>
                )}

                {/* Inactive / Expired session overlay */}
                {state && !state.active && (
                  <div className="absolute inset-0 flex flex-col items-center justify-center gap-2.5 bg-background/88 px-4 text-center backdrop-blur-xs">
                    <div className="text-xs font-medium text-foreground">
                      {state.message || '托管浏览器会话已超时释放'}
                    </div>
                    {account && (
                      <Button
                        type="button"
                        size="sm"
                        className="min-h-9 text-xs"
                        disabled={starting || isLocked('bk:start')}
                        onClick={() => void startSession(account.id, DEFAULT_LOGIN_URL)}
                      >
                        <RefreshCw className="size-3.5" />
                        重新启动浏览器
                      </Button>
                    )}
                  </div>
                )}
              </>
            ) : (
              <div className="flex size-full flex-col items-center justify-center gap-2 text-xs text-muted-foreground">
                <Loader2 className="size-6 animate-spin text-primary" />
                <span>等待浏览器首帧画面…</span>
              </div>
            )}
          </div>

          {/* Inline Error Strip (when screenshot still visible) */}
          {error && screenshotSrc && (
            <div className="flex items-center gap-1.5 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
              <AlertCircle className="size-3.5 shrink-0" />
              <span className="break-all">{error}</span>
            </div>
          )}

          {/* Compact Status & Hint Row */}
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border/70 bg-muted/20 px-3 py-2 text-xs text-muted-foreground">
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 min-w-0">
              <span className="inline-flex items-center gap-1 text-foreground">
                <MousePointerClick className="size-3.5 text-primary shrink-0" />
                支持直接点击画面或按住拖动滑块
              </span>
              {state?.current_url && (
                <span
                  title={state.current_url}
                  className="max-w-[260px] truncate font-mono text-[11px] text-muted-foreground"
                >
                  {state.current_url}
                </span>
              )}
            </div>
            <div className="flex items-center gap-2.5 shrink-0 tabular-nums">
              {typeof state?.cookies_count === 'number' && (
                <span>Cookie：{state.cookies_count} 条</span>
              )}
              {state?.active && state.expires_in_sec > 0 && (
                <span>自动释放：{formatCountdown(state.expires_in_sec)}</span>
              )}
            </div>
          </div>
        </div>

        <DialogFooter className="flex flex-wrap items-center justify-between gap-2 sm:justify-between">
          <div className="text-xs text-muted-foreground">
            {state?.message ? state.message : '验证完成后关闭弹窗即可自动释放 Chromium 内存'}
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            className="min-h-9 px-4 text-xs"
            disabled={stopping}
            onClick={() => void handleCloseAndRelease()}
          >
            {stopping ? (
              <Loader2 className="size-3.5 animate-spin" />
            ) : (
              <Power className="size-3.5" />
            )}
            关闭并释放内存
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
