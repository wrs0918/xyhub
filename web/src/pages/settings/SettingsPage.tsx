import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Bell,
  Bot,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  KeyRound,
  Loader2,
  Lock,
  MapPin,
  RefreshCw,
  Send,
  Shield,
  Terminal,
} from 'lucide-react'
import { toast } from 'sonner'
import { api, apiClient } from '@/lib/api'
import { copyToClipboard, errorMessage } from '@/lib/utils'
import type { AppSettings, SettingsPatchPayload } from '@/types/index'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { PageHeader } from '@/components/common/PageHeader'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Separator } from '@/components/ui/separator'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'

interface ExtendedAppSettings extends AppSettings {
  message_jitter_enabled?: boolean
  fx_rate_usd_cny?: number
  watchdog_interval_sec?: number
}

interface ExtendedSettingsPatch extends SettingsPatchPayload {
  message_jitter_enabled?: boolean
  fx_rate_usd_cny?: number
  watchdog_interval_sec?: number
}

const NOTIFY_EVENTS: Array<{ id: string; label: string; desc: string }> = [
  { id: 'order_delivered', label: '自动发货成功', desc: '买家付款后已完成自动履约' },
  { id: 'order_failed', label: '发货异常 / 倒挂熔断', desc: '发货失败或成本倒挂被拦截' },
  { id: 'low_stock', label: '卡密库存不足', desc: '本地卡密低于告警阈值' },
  { id: 'account_risk', label: '账号掉线 / 风控', desc: '闲鱼 Cookie 失效或触发风控' },
  { id: 'publish_result', label: '自动上架结果', desc: '商品自动发布成功或失败' },
  { id: 'buyer_message', label: '买家人工咨询', desc: '未命中自动回复的买家消息' },
]

function parseChatIds(text: string): string[] {
  return text
    .split(/[,，\n]+/)
    .map((s) => s.trim())
    .filter(Boolean)
}

export function SettingsPage() {
  const qc = useQueryClient()

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: () => apiClient.getSettings() as Promise<ExtendedAppSettings>,
  })

  const settings = settingsQuery.data

  // Agent token & collapsible sections
  const [showToken, setShowToken] = React.useState(false)
  const [mcpExpanded, setMcpExpanded] = React.useState(false)
  const [aiExpanded, setAiExpanded] = React.useState(false)
  const [confirmRotateOpen, setConfirmRotateOpen] = React.useState(false)

  // Automation & Anti-Risk
  const [automationEnabled, setAutomationEnabled] = React.useState(false)
  const [messageJitterEnabled, setMessageJitterEnabled] = React.useState(true)
  const [fxRate, setFxRate] = React.useState('7.25')
  const [watchdogIntervalSec, setWatchdogIntervalSec] = React.useState('600')
  const [polishHour, setPolishHour] = React.useState('9')
  const [rateDefaultText, setRateDefaultText] = React.useState('感谢购买，祝您使用愉快！')

  // Notifications
  const [wecomBotId, setWecomBotId] = React.useState('')
  const [wecomSecret, setWecomSecret] = React.useState('')
  const [wecomChatIdsText, setWecomChatIdsText] = React.useState('')
  const [webhookUrl, setWebhookUrl] = React.useState('')
  const [notifyEvents, setNotifyEvents] = React.useState<string[]>([])
  const [testNotifyMsg, setTestNotifyMsg] = React.useState('【xyhub】这是一条来自 Web 控制台的测试通知')

  // Amap & Optional AI
  const [amapKey, setAmapKey] = React.useState('')
  const [aiBaseUrl, setAiBaseUrl] = React.useState('')
  const [aiModel, setAiModel] = React.useState('')
  const [aiApiKey, setAiApiKey] = React.useState('')

  // Admin Password
  const [currentPassword, setCurrentPassword] = React.useState('')
  const [newPassword, setNewPassword] = React.useState('')
  const [confirmPassword, setConfirmPassword] = React.useState('')

  React.useEffect(() => {
    if (!settings) return
    setAutomationEnabled(Boolean(settings.automation_enabled))
    setMessageJitterEnabled(settings.message_jitter_enabled ?? true)
    setFxRate(String(settings.fx_rate_usd_cny ?? 7.25))
    setWatchdogIntervalSec(String(settings.watchdog_interval_sec ?? 600))
    setPolishHour(String(settings.polish_hour ?? 9))
    setRateDefaultText(settings.rate_default_text || '感谢购买，祝您使用愉快！')
    setWecomBotId(settings.notify_wecom_bot_id || '')
    setWecomChatIdsText((settings.notify_wecom_chat_ids || []).join(', '))
    setWebhookUrl(settings.notify_webhook_url || '')
    setNotifyEvents(settings.notify_events || [])
    setAiBaseUrl(settings.ai_base_url || '')
    setAiModel(settings.ai_model || '')
  }, [settings])

  const saveMutation = useMutation({
    mutationFn: () => {
      const payload: ExtendedSettingsPatch = {
        automation_enabled: automationEnabled,
        message_jitter_enabled: messageJitterEnabled,
        fx_rate_usd_cny: Math.max(1, Number(fxRate) || 7.25),
        watchdog_interval_sec: Math.max(60, Math.floor(Number(watchdogIntervalSec) || 600)),
        polish_hour: Math.min(23, Math.max(0, Math.floor(Number(polishHour) || 9))),
        rate_default_text: rateDefaultText.trim(),
        notify_wecom_bot_id: wecomBotId.trim(),
        ...(wecomSecret.trim() ? { notify_wecom_secret: wecomSecret.trim() } : {}),
        notify_wecom_chat_ids: parseChatIds(wecomChatIdsText),
        notify_webhook_url: webhookUrl.trim(),
        notify_events: notifyEvents,
        ai_base_url: aiBaseUrl.trim(),
        ai_model: aiModel.trim(),
        ...(aiApiKey.trim() ? { ai_api_key: aiApiKey.trim() } : {}),
        ...(amapKey.trim() ? { amap_key: amapKey.trim() } : {}),
      }
      return api<ExtendedAppSettings>('/settings', { method: 'PATCH', body: payload })
    },
    onSuccess: () => {
      setWecomSecret('')
      setAiApiKey('')
      setAmapKey('')
      toast.success('系统设置已保存并立即生效')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存设置失败')),
  })

  const rotateTokenMutation = useMutation({
    mutationFn: () => apiClient.patchSettings({ regenerate_api_token: true }),
    onSuccess: () => {
      setConfirmRotateOpen(false)
      setShowToken(true)
      toast.success('已轮换 API Token，请同步更新本地 CLI / MCP 配置')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '重置 API Token 失败')),
  })

  const testNotifyMutation = useMutation({
    mutationFn: () => apiClient.testNotify(testNotifyMsg.trim() || undefined),
    onSuccess: (res) => {
      if (res.ok) toast.success(res.detail || '测试通知已发送')
      else toast.error(res.detail || '测试通知发送失败')
    },
    onError: (err) => toast.error(errorMessage(err, '发送测试通知失败')),
  })

  const changePwdMutation = useMutation({
    mutationFn: () => apiClient.changePassword(currentPassword, newPassword),
    onSuccess: (res) => {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      toast.success(res.message || '管理员密码已修改')
    },
    onError: (err) => toast.error(errorMessage(err, '修改密码失败')),
  })

  const handleChangePwd = (e: React.FormEvent) => {
    e.preventDefault()
    if (!currentPassword || !newPassword) {
      toast.error('请输入当前密码和新密码')
      return
    }
    if (newPassword.length < 8) {
      toast.error('新密码长度至少 8 位')
      return
    }
    if (newPassword !== confirmPassword) {
      toast.error('两次输入的新密码不一致')
      return
    }
    changePwdMutation.mutate()
  }

  const baseOrigin =
    typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8080'
  const apiToken = settings?.api_token || 'YOUR_API_TOKEN'
  const maskedToken =
    apiToken.length > 10
      ? `${apiToken.slice(0, 6)}${'•'.repeat(16)}${apiToken.slice(-4)}`
      : '••••••••••••••••'
  const visibleToken = showToken ? apiToken : maskedToken
  const mcpUrl = `${baseOrigin}${settings?.mcp_endpoint || '/mcp'}`

  const cliSnippet = (tok: string) =>
    [
      `# 1. 配置连接地址与 API Token（推荐写入 ~/.zshrc）`,
      `export XIANYU_URL="${baseOrigin}"`,
      `export XIANYU_API_TOKEN="${tok}"`,
      ``,
      `# 2. 使用 xyhub ctl 或 scripts/xyctl.py 操作店铺（省 ~80% Token）`,
      `xyhub ctl status`,
      `python3 scripts/xyctl.py status`,
      `python3 scripts/xyctl.py items list --status online`,
    ].join('\n')

  const mcpSnippet = (tok: string) =>
    JSON.stringify(
      {
        mcpServers: {
          xyhub: {
            serverUrl: mcpUrl,
            headers: { Authorization: `Bearer ${tok}` },
          },
        },
      },
      null,
      2
    )

  const copyText = async (text: string, label: string) => {
    const ok = await copyToClipboard(text)
    if (ok) toast.success(label)
    else toast.error('复制失败')
  }

  const toggleEvent = (id: string) => {
    setNotifyEvents((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]))
  }

  if (settingsQuery.isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-48 w-full rounded-xl" />
        <Skeleton className="h-64 w-full rounded-xl" />
      </div>
    )
  }

  return (
    <div className="space-y-6">
      <PageHeader
        title="系统设置与 Agent 接入"
        description="管理本地 AI Agent 接入密钥、防风控自动化策略、汇率与巡检间隔、消息通知及管理员安全设置。"
        actions={
          <Button
            type="button"
            disabled={saveMutation.isPending}
            onClick={() => saveMutation.mutate()}
          >
            {saveMutation.isPending ? (
              <Loader2 className="size-4 animate-spin" />
            ) : (
              <CheckCircle2 className="size-4" />
            )}
            保存全部设置
          </Button>
        }
      />

      {/* 1. Agent Integration Card at Top */}
      <Card>
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <Bot className="size-4 text-primary" />
                Agent 接入（CLI + Skill 省 Token 推荐）
              </CardTitle>
              <CardDescription>
                使用 <code className="rounded bg-muted px-1">xyhub ctl</code> 或{' '}
                <code className="rounded bg-muted px-1">scripts/xyctl.py</code> 配合本系统{' '}
                API Token，让本地 AI Agent 直接管理多渠道经营。
              </CardDescription>
            </div>
            <Badge className="bg-emerald-600 text-white text-[11px]">CLI 优先</Badge>
          </div>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="space-y-1.5">
            <Label className="flex items-center gap-1.5 text-xs">
              <KeyRound className="size-3.5 text-muted-foreground" />
              API_TOKEN（访问密钥）
            </Label>
            <div className="flex flex-wrap items-center gap-2">
              <code className="flex-1 min-w-[200px] truncate rounded-md border bg-muted/50 px-3 py-2 font-mono text-xs">
                {visibleToken}
              </code>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => setShowToken((v) => !v)}
              >
                {showToken ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
                {showToken ? '隐藏' : '显示'}
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => void copyText(apiToken, 'API Token 已复制')}
              >
                <Copy className="size-3.5" />
                复制
              </Button>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={rotateTokenMutation.isPending}
                onClick={() => setConfirmRotateOpen(true)}
              >
                <RefreshCw
                  className={`size-3.5 ${rotateTokenMutation.isPending ? 'animate-spin' : ''}`}
                />
                轮换密钥
              </Button>
            </div>
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <span className="flex items-center gap-1.5 text-xs font-medium">
                <Terminal className="size-3.5 text-muted-foreground" />
                CLI 快速接入命令（xyhub ctl / scripts/xyctl.py）
              </span>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => void copyText(cliSnippet(apiToken), 'CLI 接入配置已复制（含完整 Token）')}
              >
                <Copy className="size-3" />
                复制脚本
              </Button>
            </div>
            <pre className="overflow-x-auto rounded-lg border bg-muted/40 p-3 font-mono text-xs leading-relaxed">
              {cliSnippet(visibleToken)}
            </pre>
          </div>

          {/* Collapsible /mcp snippet */}
          <div className="rounded-lg border">
            <button
              type="button"
              onClick={() => setMcpExpanded((v) => !v)}
              className="flex w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/40 cursor-pointer"
            >
              <span>纯桌面端无终端环境：展开 Streamable HTTP `/mcp` 配置片段</span>
              {mcpExpanded ? (
                <ChevronDown className="size-4 text-muted-foreground" />
              ) : (
                <ChevronRight className="size-4 text-muted-foreground" />
              )}
            </button>
            {mcpExpanded && (
              <div className="space-y-2 border-t px-3.5 py-3">
                <div className="flex items-center justify-between text-xs">
                  <span className="text-muted-foreground">
                    Endpoint: <code className="text-foreground">{mcpUrl}</code>
                  </span>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => void copyText(mcpSnippet(apiToken), 'MCP JSON 已复制（含完整 Token）')}
                  >
                    <Copy className="size-3" />
                    复制 JSON
                  </Button>
                </div>
                <pre className="overflow-x-auto rounded-md border bg-muted/40 p-2.5 font-mono text-xs">
                  {mcpSnippet(visibleToken)}
                </pre>
              </div>
            )}
          </div>
        </CardContent>
      </Card>

      {/* 2. Automation & Anti-Risk Section */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <Shield className="size-4 text-primary" />
            自动化与反风控策略
          </CardTitle>
          <CardDescription>
            控制全局自动化开关、消息反指纹扰动 (Anti-Fingerprint Jitter)、汇率基准及上游巡检周期。
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid gap-3 md:grid-cols-2">
            <div className="flex items-center justify-between gap-4 rounded-lg border p-3.5">
              <div>
                <div className="text-sm font-medium">全局自动化总开关</div>
                <div className="text-xs text-muted-foreground">
                  开启后自动维持闲鱼长连接、自动发货、自动回复与定时任务
                </div>
              </div>
              <Switch checked={automationEnabled} onCheckedChange={setAutomationEnabled} />
            </div>

            <div className="flex items-center justify-between gap-4 rounded-lg border p-3.5">
              <div>
                <div className="text-sm font-medium">消息反指纹扰动 (Message Jitter)</div>
                <div className="text-xs text-muted-foreground">
                  自动发货与回复时注入随机微延迟与不可见字符扰动，降低闲鱼平台风控识别率
                </div>
              </div>
              <Switch
                checked={messageJitterEnabled}
                onCheckedChange={setMessageJitterEnabled}
              />
            </div>
          </div>

          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <div className="space-y-1.5">
              <Label htmlFor="set-fx">USD / CNY 换算汇率</Label>
              <Input
                id="set-fx"
                type="number"
                step="0.01"
                min="1"
                value={fxRate}
                onChange={(e) => setFxRate(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="set-watchdog">上游巡检周期（秒）</Label>
              <Input
                id="set-watchdog"
                type="number"
                min="60"
                step="60"
                value={watchdogIntervalSec}
                onChange={(e) => setWatchdogIntervalSec(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="set-polish">每日自动擦亮整点 (0–23)</Label>
              <Input
                id="set-polish"
                type="number"
                min="0"
                max="23"
                value={polishHour}
                onChange={(e) => setPolishHour(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="set-rate-text">默认好评回评话术</Label>
              <Input
                id="set-rate-text"
                value={rateDefaultText}
                onChange={(e) => setRateDefaultText(e.target.value)}
              />
            </div>
          </div>
        </CardContent>
      </Card>

      {/* 3. Notifications (WeCom Bot / Webhook) */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <Bell className="size-4 text-primary" />
            告警与消息通知（企微机器人 / Webhook）
          </CardTitle>
          <CardDescription>
            在自动发货、成本倒挂熔断、缺货或账号掉线时及时推送到你的企业微信或任意 Webhook。
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="wecom-bot-id">企业微信机器人 ID (Bot ID)</Label>
              <Input
                id="wecom-bot-id"
                placeholder="aib..."
                value={wecomBotId}
                onChange={(e) => setWecomBotId(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <Label htmlFor="wecom-secret">企业微信机器人 Secret</Label>
                <Badge variant="outline" className="text-[10px]">
                  {settings?.notify_wecom_secret_set ? '已配置' : '未配置'}
                </Badge>
              </div>
              <Input
                id="wecom-secret"
                type="password"
                placeholder={
                  settings?.notify_wecom_secret_set ? '•••••••• 留空保持不变' : '输入机器人 Secret'
                }
                value={wecomSecret}
                onChange={(e) => setWecomSecret(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="wecom-chats">接收会话 Chat ID（逗号分隔）</Label>
              <Input
                id="wecom-chats"
                placeholder="chatid_1, wr_xxxx"
                value={wecomChatIdsText}
                onChange={(e) => setWecomChatIdsText(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="notify-webhook">通用 Webhook URL（飞书 / 钉钉 / Bark）</Label>
              <Input
                id="notify-webhook"
                placeholder="https://example.com/webhook/send?key=..."
                value={webhookUrl}
                onChange={(e) => setWebhookUrl(e.target.value)}
              />
            </div>
          </div>

          <div className="space-y-2">
            <Label className="text-xs">订阅通知事件</Label>
            <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
              {NOTIFY_EVENTS.map((ev) => {
                const checked = notifyEvents.includes(ev.id)
                return (
                  <label
                    key={ev.id}
                    className="flex items-start gap-2.5 rounded-lg border p-2.5 text-xs cursor-pointer hover:bg-muted/30"
                  >
                    <Checkbox
                      checked={checked}
                      onCheckedChange={() => toggleEvent(ev.id)}
                      className="mt-0.5"
                    />
                    <div>
                      <div className="font-medium text-foreground">{ev.label}</div>
                      <div className="text-muted-foreground">{ev.desc}</div>
                    </div>
                  </label>
                )
              })}
            </div>
          </div>

          <Separator />

          <div className="flex flex-wrap items-center gap-2">
            <Input
              value={testNotifyMsg}
              onChange={(e) => setTestNotifyMsg(e.target.value)}
              className="flex-1 min-w-[220px]"
              placeholder="测试通知内容"
            />
            <Button
              type="button"
              variant="outline"
              disabled={testNotifyMutation.isPending}
              onClick={() => testNotifyMutation.mutate()}
            >
              {testNotifyMutation.isPending ? (
                <Loader2 className="size-4 animate-spin" />
              ) : (
                <Send className="size-4" />
              )}
              发送测试通知
            </Button>
          </div>
        </CardContent>
      </Card>

      {/* 4. Amap & Collapsible Optional AI Config */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <MapPin className="size-4 text-primary" />
            发货地搜索与可选内置 AI
          </CardTitle>
          <CardDescription>
            高德 Key 用于发品搜索发货地；内置 OpenAI 兼容 API 仅在不通过本地 Agent 时才需配置。
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <Label htmlFor="set-amap">高德地图 Web 服务 Key（选填）</Label>
              <Badge variant="outline" className="text-[10px]">
                {settings?.amap_key_set ? '已配置' : '未配置'}
              </Badge>
            </div>
            <Input
              id="set-amap"
              type="password"
              placeholder={
                settings?.amap_key_set ? '•••••••• 留空保持不变' : '输入高德开放平台 Web 服务 Key'
              }
              value={amapKey}
              onChange={(e) => setAmapKey(e.target.value)}
            />
          </div>

          <div className="rounded-lg border">
            <button
              type="button"
              onClick={() => setAiExpanded((v) => !v)}
              className="flex w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/40 cursor-pointer"
            >
              <span className="flex items-center gap-2">
                可选：OpenAI 兼容大模型 API 配置
                <Badge variant="secondary" className="text-[10px]">
                  {settings?.ai_api_key_set ? '已配置 Key' : '默认折叠'}
                </Badge>
              </span>
              {aiExpanded ? (
                <ChevronDown className="size-4 text-muted-foreground" />
              ) : (
                <ChevronRight className="size-4 text-muted-foreground" />
              )}
            </button>
            {aiExpanded && (
              <div className="grid gap-4 border-t p-3.5 sm:grid-cols-3">
                <div className="space-y-1.5">
                  <Label htmlFor="ai-url">Base URL</Label>
                  <Input
                    id="ai-url"
                    placeholder="https://api.openai.com/v1"
                    value={aiBaseUrl}
                    onChange={(e) => setAiBaseUrl(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="ai-model">模型名称</Label>
                  <Input
                    id="ai-model"
                    placeholder="gpt-4o-mini"
                    value={aiModel}
                    onChange={(e) => setAiModel(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="ai-key">API Key</Label>
                  <Input
                    id="ai-key"
                    type="password"
                    placeholder={settings?.ai_api_key_set ? '•••••••• 留空保持不变' : 'sk-...'}
                    value={aiApiKey}
                    onChange={(e) => setAiApiKey(e.target.value)}
                  />
                </div>
              </div>
            )}
          </div>
        </CardContent>
      </Card>

      {/* 5. Admin Password Security */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <Lock className="size-4 text-primary" />
            管理员密码修改
          </CardTitle>
          <CardDescription>建议设置 8 位以上强密码，保护控制台与货源密钥安全。</CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={handleChangePwd} className="grid gap-4 sm:grid-cols-4 items-end">
            <div className="space-y-1.5">
              <Label htmlFor="pwd-cur">当前密码</Label>
              <Input
                id="pwd-cur"
                type="password"
                autoComplete="current-password"
                value={currentPassword}
                onChange={(e) => setCurrentPassword(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="pwd-new">新密码 (≥8 位)</Label>
              <Input
                id="pwd-new"
                type="password"
                autoComplete="new-password"
                value={newPassword}
                onChange={(e) => setNewPassword(e.target.value)}
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="pwd-confirm">确认新密码</Label>
              <Input
                id="pwd-confirm"
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(e) => setConfirmPassword(e.target.value)}
              />
            </div>
            <Button type="submit" variant="secondary" disabled={changePwdMutation.isPending}>
              {changePwdMutation.isPending && <Loader2 className="size-4 animate-spin" />}
              修改管理员密码
            </Button>
          </form>
        </CardContent>
      </Card>

      <ConfirmDialog
        open={confirmRotateOpen}
        onOpenChange={setConfirmRotateOpen}
        title="确认轮换 API Token？"
        description="生成新密钥后，旧的 API Token 将立即失效，所有已接入的 CLI / MCP 工具需要同步更新。"
        confirmLabel="确认轮换"
        variant="destructive"
        loading={rotateTokenMutation.isPending}
        onConfirm={() => rotateTokenMutation.mutate()}
      />
    </div>
  )
}
