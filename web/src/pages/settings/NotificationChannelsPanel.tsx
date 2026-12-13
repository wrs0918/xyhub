import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Dices,
  Loader2,
  RefreshCw,
  XCircle,
} from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage, formatDateTime } from '@/lib/utils'
import type {
  AppSettings,
  NotificationChannelDTO,
  TestSingleChannelResponse,
} from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'

const NOTIFY_EVENTS: Array<{ id: string; label: string; desc: string }> = [
  { id: 'order_delivered', label: '自动发货完成', desc: '买家付款后已自动完成发货' },
  { id: 'fulfillment_failed', label: '发货受阻告警', desc: '发货失败或触发成本倒挂保护拦截' },
  { id: 'order_refunding', label: '买家申请退款', desc: '订单发起退款时第一时间提醒处理' },
  { id: 'low_stock', label: '库存余量不足', desc: '本地卡密池低于预警阈值时提醒补货' },
  { id: 'watchdog_alert', label: '上游缺货与调价', desc: '代发货源断货或价格异常波动提醒' },
  { id: 'account_risk', label: '账号离线告警', desc: '闲鱼登录失效时推送远程重登链接' },
  { id: 'publish_result', label: '商品发布结果', desc: '自动上架任务完成或失败通知' },
  { id: 'buyer_message', label: '买家人工咨询', desc: '自动回复未命中的买家私信提醒' },
]

const WECOM_COMMANDS: Array<{ cmd: string; desc: string }> = [
  { cmd: '状态', desc: '查看在线账号、待发货与今日成交' },
  { cmd: '保活', desc: '触发全账号会话续期并返回结果' },
  { cmd: '重登', desc: '生成一次性手机远程重登链接' },
  { cmd: '待发货', desc: '列出当前待处理订单便于排查' },
]

const SMTP_PRESETS: Array<{ label: string; host: string; port: string; hint: string }> = [
  {
    label: 'QQ 邮箱',
    host: 'smtp.qq.com',
    port: '465',
    hint: '配合微信「QQ 邮箱提醒」接收弹窗',
  },
  {
    label: '163 邮箱',
    host: 'smtp.163.com',
    port: '465',
    hint: '网易 163 邮箱 SSL 端口 465',
  },
  {
    label: 'Gmail',
    host: 'smtp.gmail.com',
    port: '587',
    hint: '需使用 Google 应用专用密码',
  },
]

interface ChannelMeta {
  id: string
  title: string
  subtitle: string
  tag?: string
  guideSteps?: [string, string, string]
}

const CHANNEL_METAS: ChannelMeta[] = [
  {
    id: 'email_smtp',
    title: 'QQ / SMTP 邮箱通知',
    subtitle: '配合微信官方「QQ 邮箱提醒」免费接收订单与掉线弹窗通知',
    tag: '推荐',
    guideSteps: [
      '1. 微信「我 -> 设置 -> 通用 -> 辅助功能 -> QQ 邮箱提醒」启用并绑定 QQ 号。',
      '2. 登录电脑端 mail.qq.com，在「设置 -> 账户」开启 POP3/SMTP 服务并获取 16 位授权码。',
      '3. 填入邮箱地址与授权码，保存后点击「测试」验证弹窗。',
    ],
  },
  {
    id: 'bark',
    title: 'Bark (iOS 推送)',
    subtitle: 'iPhone 免注册即时锁屏推送，点击通知可直达远程重登页面',
    tag: 'iOS 推荐',
    guideSteps: [
      '1. 在 iPhone App Store 安装免费应用「Bark」（无需注册账号）。',
      '2. 打开 Bark 应用复制专属推送链接或 Device Key。',
      '3. 粘贴至下方输入框，保存并点击「测试」即可收到锁屏推送。',
    ],
  },
  {
    id: 'ntfy',
    title: 'ntfy 跨平台推送',
    subtitle: '开源免注册推送服务，支持 Android 与 iOS 订阅专属主题',
    guideSteps: [
      '1. 手机安装开源应用「ntfy」（App Store / Google Play / F-Droid 均可下载）。',
      '2. 点击下方「随机生成主题」并保存配置。',
      '3. 在手机 ntfy 应用中订阅相同主题名，点击「测试」验证接收。',
    ],
  },
  {
    id: 'feishu',
    title: '飞书群机器人',
    subtitle: '通过飞书单人群自定义机器人 Webhook 免费推送实时卡片通知',
    guideSteps: [
      '1. 在飞书创建个人群聊，打开「群设置 -> 群机器人 -> 添加自定义机器人」。',
      '2. 复制生成的 Webhook 地址（可选开启签名校验密钥）。',
      '3. 粘贴至下方并保存，点击「测试」确认群内收到通知。',
    ],
  },
  {
    id: 'dingtalk',
    title: '钉钉群机器人',
    subtitle: '支持钉钉自定义机器人 Webhook 与 SEC 加签密钥自动签名',
    guideSteps: [
      '1. 在钉钉群设置中添加「自定义」机器人，安全设置勾选「加签」。',
      '2. 复制 Webhook 地址与 SEC 开头的加签密钥。',
      '3. 填入下方表单并保存，点击「测试」验证消息送达。',
    ],
  },
  {
    id: 'wecom_webhook',
    title: '企业微信群 Webhook',
    subtitle: '向企业微信内部群机器人推送订单履约、库存与账号告警',
    guideSteps: [
      '1. 在企业微信群右上角设置中添加群机器人。',
      '2. 复制机器人的 Webhook URL 地址。',
      '3. 填入下方输入框并保存，点击「测试」确认送达。',
    ],
  },
  {
    id: 'wecom_bot',
    title: '企业微信智能机器人',
    subtitle: '支持接收告警并在企微会话发送「状态」「重登」指令远程控店',
    guideSteps: [
      '1. 在企业微信后台创建智能机器人并获取 Bot ID 与 Secret。',
      '2. 填写接收通知的会话 Chat ID（多个以逗号分隔）。',
      '3. 保存后可在会话中发送「状态」「保活」「重登」口令交互。',
    ],
  },
  {
    id: 'telegram',
    title: 'Telegram 机器人',
    subtitle: '通过 Bot Token 向指定 Chat ID 推送通知，支持自定义 HTTP 代理',
    guideSteps: [
      '1. 通过 @BotFather 创建机器人获取 Bot Token。',
      '2. 向机器人发送任意消息并填入目标私聊或群组 Chat ID。',
      '3. 如服务器位于国内可按需填写代理地址，保存后点击「测试」。',
    ],
  },
  {
    id: 'custom_webhook',
    title: '自定义 HTTP Webhook',
    subtitle: '向任意第三方通知网关或自建服务发送标准 JSON POST 回调',
    guideSteps: [
      '1. 准备接收 HTTP POST JSON 请求的 Webhook URL。',
      '2. 将完整 URL（含鉴权参数）填入下方输入框。',
      '3. 保存配置并点击「测试」检查接口返回状态。',
    ],
  },
]

const CHANNEL_LABEL_MAP: Record<string, string> = Object.fromEntries(
  CHANNEL_METAS.map((m) => [m.id, m.title])
)

type ChannelFormValues = Record<string, string>

function strVal(v: unknown, fallback = ''): string {
  if (typeof v === 'string') return v
  if (typeof v === 'number' && !Number.isNaN(v)) return String(v)
  return fallback
}

function initialFormFromChannel(ch?: NotificationChannelDTO): ChannelFormValues {
  const cfg = ch?.config || {}
  switch (ch?.id) {
    case 'email_smtp':
      return {
        smtp_host: strVal(cfg.smtp_host, 'smtp.qq.com'),
        smtp_port: strVal(cfg.smtp_port, '465'),
        username: strVal(cfg.username),
        password: '',
        to_email: strVal(cfg.to_email),
      }
    case 'bark':
      return {
        device_key_or_url: strVal(cfg.device_key_or_url),
      }
    case 'ntfy':
      return {
        server_url: strVal(cfg.server_url, 'https://ntfy.sh'),
        topic: strVal(cfg.topic),
      }
    case 'feishu':
    case 'dingtalk':
      return {
        webhook_url: strVal(cfg.webhook_url),
        secret: '',
      }
    case 'wecom_webhook':
    case 'custom_webhook':
      return {
        webhook_url: strVal(cfg.webhook_url),
      }
    case 'telegram':
      return {
        bot_token: '',
        chat_id: strVal(cfg.chat_id),
        proxy_url: strVal(cfg.proxy_url),
      }
    case 'wecom_bot': {
      const ids = Array.isArray(cfg.chat_ids)
        ? cfg.chat_ids.map((x) => String(x)).join(', ')
        : strVal(cfg.chat_ids)
      return {
        bot_id: strVal(cfg.bot_id),
        secret: '',
        chat_ids: ids,
      }
    }
    default:
      return {}
  }
}

function buildChannelConfigPayload(id: string, form: ChannelFormValues): Record<string, unknown> {
  switch (id) {
    case 'email_smtp': {
      const portNum = Math.max(1, Math.min(65535, Math.floor(Number(form.smtp_port) || 465)))
      const out: Record<string, unknown> = {
        smtp_host: (form.smtp_host || '').trim() || 'smtp.qq.com',
        smtp_port: portNum,
        username: (form.username || '').trim(),
        to_email: (form.to_email || '').trim(),
      }
      if ((form.password || '').trim()) {
        out.password = form.password.trim()
      }
      return out
    }
    case 'bark':
      return { device_key_or_url: (form.device_key_or_url || '').trim() }
    case 'ntfy':
      return {
        server_url: (form.server_url || '').trim() || 'https://ntfy.sh',
        topic: (form.topic || '').trim(),
      }
    case 'feishu':
    case 'dingtalk': {
      const out: Record<string, unknown> = {
        webhook_url: (form.webhook_url || '').trim(),
      }
      if ((form.secret || '').trim()) {
        out.secret = form.secret.trim()
      }
      return out
    }
    case 'wecom_webhook':
    case 'custom_webhook':
      return { webhook_url: (form.webhook_url || '').trim() }
    case 'telegram': {
      const out: Record<string, unknown> = {
        chat_id: (form.chat_id || '').trim(),
        proxy_url: (form.proxy_url || '').trim(),
      }
      if ((form.bot_token || '').trim()) {
        out.bot_token = form.bot_token.trim()
      }
      return out
    }
    case 'wecom_bot': {
      const chatIds = (form.chat_ids || '')
        .split(/[,，\n]+/)
        .map((s) => s.trim())
        .filter(Boolean)
      const out: Record<string, unknown> = {
        bot_id: (form.bot_id || '').trim(),
        chat_ids: chatIds,
      }
      if ((form.secret || '').trim()) {
        out.secret = form.secret.trim()
      }
      return out
    }
    default:
      return {}
  }
}

function generateRandomTopic(): string {
  const chars = 'abcdefghjkmnpqrstuvwxyz23456789'
  let suffix = ''
  if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
    const arr = new Uint8Array(10)
    crypto.getRandomValues(arr)
    for (let i = 0; i < arr.length; i += 1) {
      suffix += chars[arr[i] % chars.length]
    }
  } else {
    for (let i = 0; i < 10; i += 1) {
      suffix += chars[Math.floor(Math.random() * chars.length)]
    }
  }
  return `xyhub-${suffix}`
}

interface NotificationChannelsPanelProps {
  settings: AppSettings | undefined
  baseOrigin: string
}

export function NotificationChannelsPanel({
  settings,
  baseOrigin,
}: NotificationChannelsPanelProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const channelsQuery = useQuery({
    queryKey: ['notification-channels'],
    queryFn: () => apiClient.getNotificationChannels(),
  })

  const notifyLogsQuery = useQuery({
    queryKey: ['notification-logs'],
    queryFn: () => apiClient.listNotificationLogs(30),
    retry: 1,
  })

  const [forms, setForms] = React.useState<Record<string, ChannelFormValues>>({})
  const [enabledMap, setEnabledMap] = React.useState<Record<string, boolean>>({})
  const [expandedMap, setExpandedMap] = React.useState<Record<string, boolean>>({})
  const [customSmtpOpen, setCustomSmtpOpen] = React.useState(false)
  const [savingId, setSavingId] = React.useState<string | null>(null)
  const [testingId, setTestingId] = React.useState<string | null>(null)
  const [testResults, setTestResults] = React.useState<Record<string, TestSingleChannelResponse>>({})
  const [eventsExpanded, setEventsExpanded] = React.useState(false)
  const [notifyExtrasOpen, setNotifyExtrasOpen] = React.useState(false)

  const [publicBaseUrl, setPublicBaseUrl] = React.useState('')
  const [notifyEvents, setNotifyEvents] = React.useState<string[]>([])

  React.useEffect(() => {
    if (!settings) return
    setPublicBaseUrl(settings.public_base_url || '')
    const normalizedEvents = Array.from(
      new Set(
        (settings.notify_events || []).map((ev) =>
          ev === 'order_failed' ? 'fulfillment_failed' : ev
        )
      )
    )
    setNotifyEvents(normalizedEvents)
  }, [settings])

  const channelsById = React.useMemo(() => {
    const map: Record<string, NotificationChannelDTO> = {}
    for (const ch of channelsQuery.data?.channels || []) {
      map[ch.id] = ch
    }
    return map
  }, [channelsQuery.data])

  const initializedRef = React.useRef(false)
  React.useEffect(() => {
    const list = channelsQuery.data?.channels
    if (!list || list.length === 0) return
    setEnabledMap((prev) => {
      const next = { ...prev }
      for (const ch of list) {
        next[ch.id] = Boolean(ch.enabled)
      }
      return next
    })
    setForms((prev) => {
      const next = { ...prev }
      for (const ch of list) {
        if (!next[ch.id]) {
          next[ch.id] = initialFormFromChannel(ch)
        }
      }
      return next
    })
    if (!initializedRef.current) {
      initializedRef.current = true
      const emailCh = list.find((c) => c.id === 'email_smtp')
      const emailHost = strVal(emailCh?.config?.smtp_host, 'smtp.qq.com')
      if (emailHost && emailHost !== 'smtp.qq.com') {
        setCustomSmtpOpen(true)
      }
      // If zero channels are enabled on first visit, expand email_smtp cleanly by default
      if (!list.some((ch) => ch.enabled)) {
        setExpandedMap({ email_smtp: true })
      }
    }
  }, [channelsQuery.data])

  const setField = (channelId: string, field: string, value: string) => {
    setForms((prev) => ({
      ...prev,
      [channelId]: {
        ...(prev[channelId] || initialFormFromChannel(channelsById[channelId])),
        [field]: value,
      },
    }))
  }

  const persistChannel = async (
    channelId: string,
    overrideEnabled?: boolean,
    silentSuccessToast?: string
  ) => {
    const lockKey = `notify:save:${channelId}`
    if (isLocked(lockKey)) return
    await runLocked(lockKey, async () => {
      const form = forms[channelId] || initialFormFromChannel(channelsById[channelId])
      const enabled =
        overrideEnabled !== undefined ? overrideEnabled : Boolean(enabledMap[channelId])
      setSavingId(channelId)
      try {
        const res = await apiClient.updateNotificationChannel(channelId, {
          enabled,
          config: buildChannelConfigPayload(channelId, form),
        })
        setEnabledMap((prev) => ({ ...prev, [channelId]: Boolean(res.channel.enabled) }))
        setForms((prev) => ({
          ...prev,
          [channelId]: initialFormFromChannel(res.channel),
        }))
        toast.success(
          silentSuccessToast ||
            `${CHANNEL_LABEL_MAP[channelId] || channelId} 已保存（${res.channel.enabled ? '已启用' : '已停用'}）`
        )
        void qc.invalidateQueries({ queryKey: ['notification-channels'] })
        void qc.invalidateQueries({ queryKey: ['settings'] })
      } catch (err) {
        if (overrideEnabled !== undefined) {
          setEnabledMap((prev) => ({ ...prev, [channelId]: !overrideEnabled }))
        }
        toast.error(errorMessage(err, '保存通知渠道失败'))
      } finally {
        setSavingId((prev) => (prev === channelId ? null : prev))
      }
    })
  }

  const handleToggleChannel = (channelId: string, nextEnabled: boolean) => {
    if (isLocked(`notify:save:${channelId}`)) return
    setEnabledMap((prev) => ({ ...prev, [channelId]: nextEnabled }))
    void persistChannel(
      channelId,
      nextEnabled,
      nextEnabled
        ? `已启用 ${CHANNEL_LABEL_MAP[channelId] || channelId}`
        : `已停用 ${CHANNEL_LABEL_MAP[channelId] || channelId}`
    )
  }

  const handleTestChannel = async (channelId: string) => {
    const lockKey = `notify:test:${channelId}`
    if (isLocked(lockKey)) return
    await runLocked(lockKey, async () => {
      const form = forms[channelId] || initialFormFromChannel(channelsById[channelId])
      setTestingId(channelId)
      try {
        const res = await apiClient.testNotificationChannel(channelId, {
          config: buildChannelConfigPayload(channelId, form),
          message: '【xyhub 通知测试】收到此消息表示通知渠道已配置连通。',
        })
        setTestResults((prev) => ({ ...prev, [channelId]: res }))
        if (res.ok) {
          toast.success(`测试通知已发送（${res.latency_ms}ms）`, {
            description: res.detail,
          })
        } else {
          setExpandedMap((prev) => ({ ...prev, [channelId]: true }))
          toast.error('测试发送未成功，请核对渠道参数', { description: res.detail })
        }
        void qc.invalidateQueries({ queryKey: ['notification-logs'] })
      } catch (err) {
        const msg = errorMessage(err, '发送测试通知失败')
        setTestResults((prev) => ({
          ...prev,
          [channelId]: { ok: false, channel: channelId, detail: msg, latency_ms: 0 },
        }))
        setExpandedMap((prev) => ({ ...prev, [channelId]: true }))
        toast.error(msg)
      } finally {
        setTestingId((prev) => (prev === channelId ? null : prev))
      }
    })
  }

  const saveGeneralNotifyMutation = useMutation({
    mutationFn: () =>
      apiClient.patchSettings({
        public_base_url: publicBaseUrl.trim().replace(/\/+$/, ''),
        notify_events: notifyEvents,
      }),
    onSuccess: () => {
      toast.success('通知事件与公网访问地址已保存')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存设置失败')),
  })

  const toggleEvent = (id: string) => {
    setNotifyEvents((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  const activeCount = channelsQuery.data?.active_count ?? 0
  const activeChannelIds = channelsQuery.data?.active_channels || []

  const renderChannelFields = (meta: ChannelMeta) => {
    const ch = channelsById[meta.id]
    const cfg = ch?.config || {}
    const form = forms[meta.id] || initialFormFromChannel(ch)

    switch (meta.id) {
      case 'email_smtp':
        return (
          <div className="space-y-3 min-w-0">
            <div className="grid gap-3 sm:grid-cols-2 min-w-0">
              <div className="space-y-1 min-w-0">
                <Label htmlFor="ch-smtp-user" className="text-xs">
                  发件邮箱地址
                </Label>
                <Input
                  id="ch-smtp-user"
                  className="h-9 bg-background"
                  value={form.username || ''}
                  onChange={(e) => setField('email_smtp', 'username', e.target.value)}
                  placeholder="123456789@qq.com"
                />
              </div>
              <div className="space-y-1 min-w-0">
                <div className="flex items-center justify-between gap-1">
                  <Label htmlFor="ch-smtp-pass" className="text-xs">
                    SMTP 授权码
                  </Label>
                  {Boolean(cfg.password_set) && (
                    <span className="text-[11px] text-muted-foreground">已保存</span>
                  )}
                </div>
                <Input
                  id="ch-smtp-pass"
                  type="password"
                  className="h-9 bg-background"
                  value={form.password || ''}
                  onChange={(e) => setField('email_smtp', 'password', e.target.value)}
                  placeholder={
                    cfg.password_set ? '•••••••• 留空保持不变' : '输入邮箱 SMTP 授权码'
                  }
                />
              </div>
            </div>

            <div>
              <button
                type="button"
                aria-expanded={customSmtpOpen}
                onClick={() => setCustomSmtpOpen((v) => !v)}
                className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground cursor-pointer"
              >
                {customSmtpOpen ? (
                  <ChevronDown className="size-3.5" />
                ) : (
                  <ChevronRight className="size-3.5" />
                )}
                <span>自定义 SMTP 服务器或指定独立收件邮箱</span>
              </button>
            </div>

            {customSmtpOpen && (
              <div className="space-y-3 rounded-md border border-border bg-background p-3 min-w-0">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[11px] text-muted-foreground">常用预设：</span>
                  {SMTP_PRESETS.map((preset) => (
                    <button
                      key={preset.host}
                      type="button"
                      title={preset.hint}
                      onClick={() => {
                        setForms((prev) => ({
                          ...prev,
                          email_smtp: {
                            ...(prev.email_smtp || initialFormFromChannel(ch)),
                            smtp_host: preset.host,
                            smtp_port: preset.port,
                          },
                        }))
                        toast.info(`已切换为 ${preset.label}`)
                      }}
                      className="inline-flex h-6 items-center rounded border border-border bg-muted/30 px-2 text-[11px] font-medium hover:bg-accent cursor-pointer transition-colors"
                    >
                      {preset.label}
                    </button>
                  ))}
                </div>

                <div className="grid gap-2.5 sm:grid-cols-3 min-w-0">
                  <div className="space-y-1 min-w-0">
                    <Label htmlFor="ch-smtp-host" className="text-xs">
                      SMTP 服务器
                    </Label>
                    <Input
                      id="ch-smtp-host"
                      className="h-8 text-xs"
                      value={form.smtp_host || 'smtp.qq.com'}
                      onChange={(e) => setField('email_smtp', 'smtp_host', e.target.value)}
                      placeholder="smtp.qq.com"
                    />
                  </div>
                  <div className="space-y-1 min-w-0">
                    <Label htmlFor="ch-smtp-port" className="text-xs">
                      端口
                    </Label>
                    <Input
                      id="ch-smtp-port"
                      type="number"
                      className="h-8 text-xs tabular-nums"
                      value={form.smtp_port || '465'}
                      onChange={(e) => setField('email_smtp', 'smtp_port', e.target.value)}
                      placeholder="465"
                    />
                  </div>
                  <div className="space-y-1 min-w-0">
                    <Label htmlFor="ch-smtp-to" className="text-xs">
                      收件邮箱（留空发给自己）
                    </Label>
                    <Input
                      id="ch-smtp-to"
                      className="h-8 text-xs"
                      value={form.to_email || ''}
                      onChange={(e) => setField('email_smtp', 'to_email', e.target.value)}
                      placeholder="可选"
                    />
                  </div>
                </div>
              </div>
            )}
          </div>
        )

      case 'bark':
        return (
          <div className="space-y-1 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <Label htmlFor="ch-bark-key" className="text-xs">
                Bark 推送地址或 Device Key
              </Label>
              {(Boolean(cfg.device_key_or_url_set) ||
                (form.device_key_or_url || '').includes('***')) && (
                <span className="text-[11px] text-muted-foreground">已配置（脱敏）</span>
              )}
            </div>
            <Input
              id="ch-bark-key"
              className="h-9 bg-background"
              value={form.device_key_or_url || ''}
              onChange={(e) => setField('bark', 'device_key_or_url', e.target.value)}
              placeholder="https://api.day.app/YourKey/ 或直接填写 Key"
            />
            {(Boolean(cfg.device_key_or_url_set) ||
              (form.device_key_or_url || '').includes('***')) && (
              <p className="text-[11px] text-muted-foreground">
                含 *** 为脱敏占位，直接保存或测试自动沿用原值；填入新值将覆盖，清空可移除。
              </p>
            )}
          </div>
        )

      case 'ntfy':
        return (
          <div className="grid gap-3 sm:grid-cols-3 min-w-0">
            <div className="space-y-1 sm:col-span-2 min-w-0">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Label htmlFor="ch-ntfy-topic" className="text-xs">
                  订阅主题 (Topic)
                </Label>
                <button
                  type="button"
                  onClick={() => {
                    const topic = generateRandomTopic()
                    setField('ntfy', 'topic', topic)
                    toast.info(`已生成随机主题：${topic}`)
                  }}
                  className="inline-flex items-center gap-1 text-[11px] font-medium text-foreground hover:underline cursor-pointer"
                >
                  <Dices className="size-3" />
                  随机生成主题
                </button>
              </div>
              <Input
                id="ch-ntfy-topic"
                className="h-9 bg-background font-mono text-xs"
                value={form.topic || ''}
                onChange={(e) => setField('ntfy', 'topic', e.target.value)}
                placeholder="xyhub-k9m2p7x4a8"
              />
            </div>
            <div className="space-y-1 min-w-0">
              <Label htmlFor="ch-ntfy-server" className="text-xs">
                服务器地址
              </Label>
              <Input
                id="ch-ntfy-server"
                className="h-9 bg-background text-xs"
                value={form.server_url || 'https://ntfy.sh'}
                onChange={(e) => setField('ntfy', 'server_url', e.target.value)}
                placeholder="https://ntfy.sh"
              />
            </div>
          </div>
        )

      case 'feishu':
        return (
          <div className="grid gap-3 sm:grid-cols-2 min-w-0">
            <div className="space-y-1 min-w-0">
              <div className="flex items-center justify-between gap-1">
                <Label htmlFor="ch-feishu-url" className="text-xs">
                  飞书推送地址
                </Label>
                {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                  <span className="text-[11px] text-muted-foreground">已配置（脱敏）</span>
                )}
              </div>
              <Input
                id="ch-feishu-url"
                className="h-9 bg-background text-xs"
                value={form.webhook_url || ''}
                onChange={(e) => setField('feishu', 'webhook_url', e.target.value)}
                placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..."
              />
              {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                <p className="text-[11px] text-muted-foreground">
                  保持脱敏占位不变将自动沿用原地址，填入完整新地址将覆盖。
                </p>
              )}
            </div>
            <div className="space-y-1 min-w-0">
              <div className="flex items-center justify-between gap-1">
                <Label htmlFor="ch-feishu-secret" className="text-xs">
                  签名密钥（选填）
                </Label>
                {Boolean(cfg.secret_set) && (
                  <span className="text-[11px] text-muted-foreground">已配置</span>
                )}
              </div>
              <Input
                id="ch-feishu-secret"
                type="password"
                className="h-9 bg-background text-xs"
                value={form.secret || ''}
                onChange={(e) => setField('feishu', 'secret', e.target.value)}
                placeholder={cfg.secret_set ? '•••••••• 留空不变' : '未开启签名留空'}
              />
            </div>
          </div>
        )

      case 'dingtalk':
        return (
          <div className="grid gap-3 sm:grid-cols-2 min-w-0">
            <div className="space-y-1 min-w-0">
              <div className="flex items-center justify-between gap-1">
                <Label htmlFor="ch-ding-url" className="text-xs">
                  钉钉推送地址
                </Label>
                {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                  <span className="text-[11px] text-muted-foreground">已配置（脱敏）</span>
                )}
              </div>
              <Input
                id="ch-ding-url"
                className="h-9 bg-background text-xs"
                value={form.webhook_url || ''}
                onChange={(e) => setField('dingtalk', 'webhook_url', e.target.value)}
                placeholder="https://oapi.dingtalk.com/robot/send?access_token=..."
              />
              {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                <p className="text-[11px] text-muted-foreground">
                  保持脱敏占位不变将自动沿用原地址，填入完整新地址将覆盖。
                </p>
              )}
            </div>
            <div className="space-y-1 min-w-0">
              <div className="flex items-center justify-between gap-1">
                <Label htmlFor="ch-ding-secret" className="text-xs">
                  SEC 加签密钥
                </Label>
                {Boolean(cfg.secret_set) && (
                  <span className="text-[11px] text-muted-foreground">已配置</span>
                )}
              </div>
              <Input
                id="ch-ding-secret"
                type="password"
                className="h-9 bg-background text-xs"
                value={form.secret || ''}
                onChange={(e) => setField('dingtalk', 'secret', e.target.value)}
                placeholder={cfg.secret_set ? '•••••••• 留空不变' : 'SEC...'}
              />
            </div>
          </div>
        )

      case 'wecom_webhook':
        return (
          <div className="space-y-1 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <Label htmlFor="ch-wecom-wh" className="text-xs">
                企业微信群机器人推送地址
              </Label>
              {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                <span className="text-[11px] text-muted-foreground">已配置（脱敏）</span>
              )}
            </div>
            <Input
              id="ch-wecom-wh"
              className="h-9 bg-background text-xs"
              value={form.webhook_url || ''}
              onChange={(e) => setField('wecom_webhook', 'webhook_url', e.target.value)}
              placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=..."
            />
            {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
              <p className="text-[11px] text-muted-foreground">
                保持脱敏占位不变将自动沿用原地址，填入完整新地址将覆盖。
              </p>
            )}
          </div>
        )

      case 'telegram':
        return (
          <div className="grid gap-3 sm:grid-cols-3 min-w-0">
            <div className="space-y-1 min-w-0">
              <div className="flex items-center justify-between gap-1">
                <Label htmlFor="ch-tg-token" className="text-xs">
                  Bot Token
                </Label>
                {Boolean(cfg.bot_token_set) && (
                  <span className="text-[11px] text-muted-foreground">已配置</span>
                )}
              </div>
              <Input
                id="ch-tg-token"
                type="password"
                className="h-9 bg-background text-xs"
                value={form.bot_token || ''}
                onChange={(e) => setField('telegram', 'bot_token', e.target.value)}
                placeholder={cfg.bot_token_set ? '•••••••• 留空不变' : '123456:ABC-DEF...'}
              />
            </div>
            <div className="space-y-1 min-w-0">
              <Label htmlFor="ch-tg-chat" className="text-xs">
                Chat ID
              </Label>
              <Input
                id="ch-tg-chat"
                className="h-9 bg-background text-xs"
                value={form.chat_id || ''}
                onChange={(e) => setField('telegram', 'chat_id', e.target.value)}
                placeholder="123456789 或 -100..."
              />
            </div>
            <div className="space-y-1 min-w-0">
              <Label htmlFor="ch-tg-proxy" className="text-xs">
                代理地址（选填）
              </Label>
              <Input
                id="ch-tg-proxy"
                className="h-9 bg-background text-xs"
                value={form.proxy_url || ''}
                onChange={(e) => setField('telegram', 'proxy_url', e.target.value)}
                placeholder="http://127.0.0.1:7890"
              />
            </div>
          </div>
        )

      case 'wecom_bot':
        return (
          <div className="space-y-3 min-w-0">
            <div className="grid gap-3 sm:grid-cols-3 min-w-0">
              <div className="space-y-1 min-w-0">
                <Label htmlFor="ch-wb-id" className="text-xs">
                  Bot ID
                </Label>
                <Input
                  id="ch-wb-id"
                  className="h-9 bg-background text-xs"
                  value={form.bot_id || ''}
                  onChange={(e) => setField('wecom_bot', 'bot_id', e.target.value)}
                  placeholder="aib..."
                />
              </div>
              <div className="space-y-1 min-w-0">
                <div className="flex items-center justify-between gap-1">
                  <Label htmlFor="ch-wb-secret" className="text-xs">
                    Bot Secret
                  </Label>
                  {Boolean(cfg.secret_set) && (
                    <span className="text-[11px] text-muted-foreground">已配置</span>
                  )}
                </div>
                <Input
                  id="ch-wb-secret"
                  type="password"
                  className="h-9 bg-background text-xs"
                  value={form.secret || ''}
                  onChange={(e) => setField('wecom_bot', 'secret', e.target.value)}
                  placeholder={cfg.secret_set ? '•••••••• 留空不变' : '机器人 Secret'}
                />
              </div>
              <div className="space-y-1 min-w-0">
                <Label htmlFor="ch-wb-chats" className="text-xs">
                  会话 Chat ID（逗号分隔）
                </Label>
                <Input
                  id="ch-wb-chats"
                  className="h-9 bg-background text-xs"
                  value={form.chat_ids || ''}
                  onChange={(e) => setField('wecom_bot', 'chat_ids', e.target.value)}
                  placeholder="chatid_1, wr_xxxx"
                />
              </div>
            </div>

            <div className="rounded-md border border-border bg-background p-2.5 text-xs space-y-1.5">
              <div className="font-medium text-foreground">企微会话远程指令</div>
              <div className="grid gap-1.5 sm:grid-cols-2">
                {WECOM_COMMANDS.map((item) => (
                  <div key={item.cmd} className="flex items-center gap-2 text-[11px]">
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono font-medium text-foreground shrink-0">
                      {item.cmd}
                    </code>
                    <span className="text-muted-foreground truncate">{item.desc}</span>
                  </div>
                ))}
              </div>
            </div>
          </div>
        )

      case 'custom_webhook':
        return (
          <div className="space-y-1 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <Label htmlFor="ch-custom-wh" className="text-xs">
                自定义推送地址
              </Label>
              {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
                <span className="text-[11px] text-muted-foreground">已配置（脱敏）</span>
              )}
            </div>
            <Input
              id="ch-custom-wh"
              className="h-9 bg-background text-xs"
              value={form.webhook_url || ''}
              onChange={(e) => setField('custom_webhook', 'webhook_url', e.target.value)}
              placeholder="https://example.com/webhook?token=..."
            />
            {(Boolean(cfg.webhook_url_set) || (form.webhook_url || '').includes('***')) && (
              <p className="text-[11px] text-muted-foreground">
                保持脱敏占位不变将自动沿用原地址，填入完整新地址将覆盖。
              </p>
            )}
          </div>
        )

      default:
        return null
    }
  }

  return (
    <div className="space-y-5 min-w-0">
      {/* Compact Top Summary Strip */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-card px-4 py-3 text-xs">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <span
            className={cn(
              'size-2 shrink-0 rounded-full',
              activeCount > 0 ? 'bg-emerald-500' : 'bg-muted-foreground/35'
            )}
          />
          {channelsQuery.isLoading ? (
            <span className="text-muted-foreground">正在加载通知渠道状态…</span>
          ) : activeCount > 0 ? (
            <>
              <span className="font-medium text-foreground">
                已启用 <span className="tabular-nums">{activeCount}</span> 个通知渠道
              </span>
              <div className="flex flex-wrap gap-1">
                {activeChannelIds.map((id) => (
                  <Badge key={id} variant="secondary" className="text-[11px] font-normal">
                    {CHANNEL_LABEL_MAP[id] || id}
                  </Badge>
                ))}
              </div>
            </>
          ) : (
            <span className="text-muted-foreground">
              尚未启用任何通知渠道；建议开启任一渠道以接收发货异常、低库存与账号离线提醒。
            </span>
          )}
        </div>

        <button
          type="button"
          onClick={() => setNotifyExtrasOpen((v) => !v)}
          className="text-xs font-medium text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer shrink-0"
        >
          {notifyExtrasOpen ? '收起事件与日志' : `事件订阅 (${notifyEvents.length}/${NOTIFY_EVENTS.length}) 与推送日志`}
        </button>
      </div>

      {/* Clean 2-Column Grid of Notification Channel Cards */}
      {channelsQuery.isLoading ? (
        <div className="grid gap-3 md:grid-cols-2">
          <Skeleton className="h-24 w-full rounded-lg" />
          <Skeleton className="h-24 w-full rounded-lg" />
          <Skeleton className="h-24 w-full rounded-lg" />
          <Skeleton className="h-24 w-full rounded-lg" />
        </div>
      ) : (
        <div className="grid gap-3 md:grid-cols-2 items-start">
          {CHANNEL_METAS.map((meta) => {
            const isEnabled = Boolean(enabledMap[meta.id])
            const isExpanded = Boolean(expandedMap[meta.id])
            const isSaving = savingId === meta.id || isLocked(`notify:save:${meta.id}`)
            const isTesting = testingId === meta.id || isLocked(`notify:test:${meta.id}`)
            const testRes = testResults[meta.id]

            return (
              <div
                key={meta.id}
                className="rounded-lg border border-border bg-card transition-colors min-w-0"
              >
                {/* Compact Card Header */}
                <div className="flex items-start justify-between gap-3 p-4">
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={cn(
                          'size-2 shrink-0 rounded-full',
                          isEnabled ? 'bg-emerald-500' : 'bg-muted-foreground/30'
                        )}
                        aria-hidden="true"
                      />
                      <h3 className="text-sm font-semibold text-foreground">{meta.title}</h3>
                      {meta.tag && (
                        <span className="rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
                          {meta.tag}
                        </span>
                      )}
                    </div>
                    <p className="text-xs leading-relaxed text-muted-foreground">
                      {meta.subtitle}
                    </p>
                  </div>

                  {/* Concise 配置 / 测试 / Switch Actions */}
                  <div className="flex items-center gap-1.5 shrink-0">
                    <Button
                      type="button"
                      variant={isExpanded ? 'secondary' : 'ghost'}
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      aria-expanded={isExpanded}
                      onClick={() =>
                        setExpandedMap((prev) => ({ ...prev, [meta.id]: !prev[meta.id] }))
                      }
                    >
                      配置
                    </Button>
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-8 px-2.5 text-xs"
                      disabled={isTesting}
                      onClick={() => void handleTestChannel(meta.id)}
                    >
                      {isTesting && <Loader2 className="size-3 animate-spin" />}
                      测试
                    </Button>
                    <Switch
                      checked={isEnabled}
                      disabled={isSaving}
                      onCheckedChange={(checked) => handleToggleChannel(meta.id, checked)}
                      aria-label={`启用 ${meta.title}`}
                    />
                  </div>
                </div>

                {/* Expanded Configuration Panel */}
                {isExpanded && (
                  <div className="space-y-3.5 border-t border-border/60 bg-muted/15 p-4 min-w-0">
                    {/* Clean 3-Line Setup Hint */}
                    {meta.guideSteps && (
                      <div className="rounded-md border border-border/70 bg-background px-3 py-2.5 text-xs leading-relaxed text-muted-foreground space-y-1">
                        {meta.guideSteps.map((line, idx) => (
                          <div key={idx}>{line}</div>
                        ))}
                      </div>
                    )}

                    {/* Channel Form Inputs */}
                    {renderChannelFields(meta)}

                    {/* Inline Test Result */}
                    {testRes && (
                      <div
                        className={cn(
                          'flex items-start gap-2 rounded-md border px-3 py-2 text-xs',
                          testRes.ok
                            ? 'border-emerald-500/30 bg-emerald-500/[0.06] text-emerald-800 dark:text-emerald-300'
                            : 'border-destructive/30 bg-destructive/[0.06] text-destructive'
                        )}
                      >
                        {testRes.ok ? (
                          <CheckCircle2 className="mt-0.5 size-3.5 shrink-0" />
                        ) : (
                          <XCircle className="mt-0.5 size-3.5 shrink-0" />
                        )}
                        <div className="min-w-0 flex-1">
                          <div className="font-medium">
                            {testRes.ok
                              ? `测试发送成功${testRes.latency_ms ? ` (${testRes.latency_ms}ms)` : ''}`
                              : '测试发送失败'}
                          </div>
                          {testRes.detail && (
                            <div className="mt-0.5 break-all opacity-90">{testRes.detail}</div>
                          )}
                        </div>
                      </div>
                    )}

                    {/* Card Config Footer */}
                    <div className="flex items-center justify-end gap-2 pt-0.5">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-8 px-3 text-xs"
                        disabled={isTesting}
                        onClick={() => void handleTestChannel(meta.id)}
                      >
                        {isTesting && <Loader2 className="size-3.5 animate-spin" />}
                        测试发送
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        className="h-8 px-3.5 text-xs font-medium"
                        disabled={isSaving}
                        onClick={() => void persistChannel(meta.id, true)}
                      >
                        {isSaving && <Loader2 className="size-3.5 animate-spin" />}
                        {isEnabled ? '保存配置' : '保存并启用'}
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            )
          })}
        </div>
      )}

      {/* Collapsible Notification Events, Public Relogin Base URL & Delivery Logs */}
      <section className="rounded-lg border border-border bg-card min-w-0">
        <button
          type="button"
          aria-expanded={notifyExtrasOpen}
          onClick={() => setNotifyExtrasOpen((v) => !v)}
          className="flex min-h-12 w-full items-center justify-between gap-3 px-5 py-3.5 text-left hover:bg-muted/30 transition-colors cursor-pointer rounded-lg"
        >
          <div className="space-y-0.5 min-w-0">
            <div className="text-sm font-semibold text-foreground">
              通知事件订阅、远程重登地址与发送记录
            </div>
            <p className="text-xs text-muted-foreground">
              按需筛选触发通知的业务事件、配置手机访问的后台公网/局域网地址，并查看最近 15 条推送记录。
            </p>
          </div>
          {notifyExtrasOpen ? (
            <ChevronDown className="size-4 shrink-0 text-muted-foreground" />
          ) : (
            <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
          )}
        </button>

        {notifyExtrasOpen && (
          <div className="space-y-5 border-t border-border/60 p-5 min-w-0">
            {/* Public Base URL & Subscribed Events */}
            <div className="rounded-lg border border-border p-4 space-y-4 min-w-0">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-foreground">
                    远程重登跳转地址与订阅事件
                  </h3>
                  <p className="text-xs text-muted-foreground">
                    设置手机可访问的后台地址后，账号掉线告警会自动附带单次免密重登链接。
                  </p>
                </div>
                <ActionLockButton
                  lockKey="notify:save:general"
                  size="sm"
                  className="min-h-9"
                  externalLoading={saveGeneralNotifyMutation.isPending}
                  loadingText="正在保存…"
                  onAction={() =>
                    runLocked('notify:save:general', () =>
                      saveGeneralNotifyMutation.mutateAsync()
                    )
                  }
                >
                  保存订阅配置
                </ActionLockButton>
              </div>

              <div className="space-y-1.5 min-w-0">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Label htmlFor="set-public-base-url" className="text-xs font-medium">
                    手机可访问的后台地址
                  </Label>
                  <button
                    type="button"
                    onClick={() => setPublicBaseUrl(baseOrigin)}
                    className="text-xs text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer"
                  >
                    填入当前地址 ({baseOrigin})
                  </button>
                </div>
                <Input
                  id="set-public-base-url"
                  className="h-9"
                  placeholder="https://xyhub.example.com 或 http://192.168.31.189:9081"
                  value={publicBaseUrl}
                  onChange={(e) => setPublicBaseUrl(e.target.value)}
                />
              </div>

              <div className="rounded-md border border-border">
                <button
                  type="button"
                  aria-expanded={eventsExpanded}
                  onClick={() => setEventsExpanded((v) => !v)}
                  className="flex min-h-10 w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/30 cursor-pointer"
                >
                  <span className="flex items-center gap-2">
                    <span>订阅的通知事件</span>
                    <Badge variant="secondary" className="text-[10px] tabular-nums">
                      {notifyEvents.length} / {NOTIFY_EVENTS.length}
                    </Badge>
                  </span>
                  {eventsExpanded ? (
                    <ChevronDown className="size-4 text-muted-foreground" />
                  ) : (
                    <ChevronRight className="size-4 text-muted-foreground" />
                  )}
                </button>
                {eventsExpanded && (
                  <div className="border-t border-border/60 p-3 grid gap-2 sm:grid-cols-2 lg:grid-cols-4 min-w-0">
                    {NOTIFY_EVENTS.map((ev) => {
                      const checked = notifyEvents.includes(ev.id)
                      return (
                        <label
                          key={ev.id}
                          className="flex items-start gap-2.5 rounded-md border border-border p-2.5 text-xs cursor-pointer hover:bg-muted/25 min-w-0"
                        >
                          <Checkbox
                            checked={checked}
                            onCheckedChange={() => toggleEvent(ev.id)}
                            className="mt-0.5 shrink-0"
                          />
                          <div className="min-w-0">
                            <div className="font-medium text-foreground">{ev.label}</div>
                            <div className="text-[11px] text-muted-foreground">{ev.desc}</div>
                          </div>
                        </label>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>

            {/* Recent Notification Logs */}
            <div className="space-y-3 min-w-0">
              <div className="flex items-center justify-between gap-2">
                <h3 className="text-sm font-semibold text-foreground">最近通知推送记录</h3>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-8 px-2.5 text-xs"
                  disabled={notifyLogsQuery.isFetching}
                  onClick={() => void notifyLogsQuery.refetch()}
                >
                  <RefreshCw
                    className={cn('size-3.5', notifyLogsQuery.isFetching && 'animate-spin')}
                  />
                  刷新
                </Button>
              </div>

              {notifyLogsQuery.isLoading ? (
                <Skeleton className="h-24 w-full rounded-md" />
              ) : !notifyLogsQuery.data || notifyLogsQuery.data.length === 0 ? (
                <div className="rounded-md border border-dashed border-border py-6 text-center text-xs text-muted-foreground">
                  暂无通知发送记录，可点击任一渠道卡片上的「测试」验证连通性。
                </div>
              ) : (
                <>
                  {/* Mobile Card Stack */}
                  <div className="space-y-2 md:hidden">
                    {notifyLogsQuery.data.slice(0, 15).map((log) => (
                      <div
                        key={log.id}
                        className="rounded-lg border border-border bg-background p-3 space-y-1.5 text-xs"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <Badge variant="secondary" className="text-[11px]">
                            {log.channel || 'webhook'}
                          </Badge>
                          <StatusBadge
                            tone={log.success ? 'success' : 'danger'}
                            label={log.success ? '成功' : '失败'}
                          />
                        </div>
                        <div className="font-medium text-foreground">{log.title || log.event}</div>
                        {log.detail && (
                          <div className="text-[11px] text-muted-foreground break-all">
                            {log.detail}
                          </div>
                        )}
                        <div className="text-[11px] text-muted-foreground tabular-nums">
                          {formatDateTime(log.created_at)}
                        </div>
                      </div>
                    ))}
                  </div>

                  {/* Desktop Table */}
                  <div className="hidden md:block min-w-0 max-w-full overflow-x-auto rounded-lg border border-border">
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>时间</TableHead>
                          <TableHead>渠道</TableHead>
                          <TableHead>事件</TableHead>
                          <TableHead>内容摘要</TableHead>
                          <TableHead className="text-right">状态</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {notifyLogsQuery.data.slice(0, 15).map((log) => (
                          <TableRow key={log.id}>
                            <TableCell className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
                              {formatDateTime(log.created_at)}
                            </TableCell>
                            <TableCell>
                              <Badge variant="secondary" className="text-[11px]">
                                {log.channel || 'webhook'}
                              </Badge>
                            </TableCell>
                            <TableCell className="font-mono text-xs text-muted-foreground">
                              {log.event}
                            </TableCell>
                            <TableCell>
                              <div className="min-w-[180px] max-w-[360px]">
                                <div className="truncate text-xs font-medium">
                                  {log.title || '—'}
                                </div>
                                {log.detail && (
                                  <div
                                    className="truncate text-[11px] text-muted-foreground"
                                    title={log.detail}
                                  >
                                    {log.detail}
                                  </div>
                                )}
                              </div>
                            </TableCell>
                            <TableCell className="text-right">
                              <StatusBadge
                                tone={log.success ? 'success' : 'danger'}
                                label={log.success ? '成功' : '失败'}
                              />
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </div>
                </>
              )}
            </div>
          </div>
        )}
      </section>
    </div>
  )
}
