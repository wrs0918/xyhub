import * as React from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  Loader2,
  RefreshCw,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { AiConfigPanel } from '@/components/ai/AiConfigPanel'
import { ImageModelPicker } from '@/components/ai/ImageModelPicker'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { ConfirmDialog } from '@/components/common/ConfirmDialog'
import { SectionSubNav } from '@/components/common/SectionSubNav'
import { StatusBadge } from '@/components/common/StatusBadge'
import { TemplateVariableEditor } from '@/components/common/TemplateVariableEditor'
import { useActionLock } from '@/hooks/useActionLock'
import { useOnboarding } from '@/hooks/useOnboarding'
import { apiClient } from '@/lib/api'
import { lintTemplate } from '@/lib/template-vars'
import { cn, copyToClipboard, errorMessage } from '@/lib/utils'
import type {
  CookieCloudCredentialsResponse,
  CookieCloudPullResponse,
  SettingsPatchPayload,
} from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import { NotificationChannelsPanel } from './NotificationChannelsPanel'

type SettingsTab = 'basic' | 'notify' | 'ai' | 'advanced'

const VALID_TABS: SettingsTab[] = ['basic', 'notify', 'ai', 'advanced']

const DEFAULT_NUDGE_TEXT =
  '亲，商品已发出一段时间，如使用顺利麻烦抽空点击确认收货，有任何问题随时留言联系。'

const PRESET_MULTI_RATES =
  '感谢购买，祝您使用愉快！|沟通顺畅的买家，确认收货及时，欢迎下次光临！|交易愉快，如有任何使用问题随时联系客服。'

function parseSettingsTab(raw: string | null): SettingsTab {
  if (raw && (VALID_TABS as string[]).includes(raw)) {
    return raw as SettingsTab
  }
  return 'basic'
}

export function SettingsPage() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const onboarding = useOnboarding()
  const { isLocked, runLocked } = useActionLock()
  const nudgeTextareaRef = React.useRef<HTMLTextAreaElement | null>(null)
  const rateTextareaRef = React.useRef<HTMLTextAreaElement | null>(null)
  const pwdSubmittingRef = React.useRef(false)
  const [searchParams, setSearchParams] = useSearchParams()
  const rawTab = searchParams.get('tab')
  const activeTab = parseSettingsTab(rawTab)

  // Ensure ?tab=basic is normalized in URL so SectionSubNav matches location.search cleanly
  React.useEffect(() => {
    if (!rawTab || !(VALID_TABS as string[]).includes(rawTab)) {
      const next = new URLSearchParams(searchParams)
      next.set('tab', 'basic')
      setSearchParams(next, { replace: true })
    }
  }, [rawTab, searchParams, setSearchParams])

  const settingsQuery = useQuery({
    queryKey: ['settings'],
    queryFn: () => apiClient.getSettings(),
  })

  const accountsQuery = useQuery({
    queryKey: ['accounts'],
    queryFn: () => apiClient.listAccounts(),
  })

  const settings = settingsQuery.data
  const accountsCount = accountsQuery.data?.length ?? 0

  // Basic & Automation state
  const [automationEnabled, setAutomationEnabled] = React.useState(false)
  const [messageJitterEnabled, setMessageJitterEnabled] = React.useState(true)
  const [fxRate, setFxRate] = React.useState('7.25')
  const [watchdogIntervalSec, setWatchdogIntervalSec] = React.useState('600')
  const [rateDefaultText, setRateDefaultText] = React.useState('感谢购买，祝您使用愉快！')
  const [confirmNudgeEnabled, setConfirmNudgeEnabled] = React.useState(false)
  const [confirmNudgeHours, setConfirmNudgeHours] = React.useState('24')
  const [confirmNudgeText, setConfirmNudgeText] = React.useState('')

  // AI LLM Config state
  const [aiBaseUrl, setAiBaseUrl] = React.useState('')
  const [aiModel, setAiModel] = React.useState('')
  const [aiApiKey, setAiApiKey] = React.useState('')
  const [aiProxyUrl, setAiProxyUrl] = React.useState('')

  // Optional AI Image Generation Config state
  const [imageGenBaseUrl, setImageGenBaseUrl] = React.useState('')
  const [imageGenModel, setImageGenModel] = React.useState('')
  const [imageGenApiKey, setImageGenApiKey] = React.useState('')
  const [imageGenProxyUrl, setImageGenProxyUrl] = React.useState('')
  const [showImageGenKey, setShowImageGenKey] = React.useState(false)

  // Advanced: CookieCloud, Amap, Admin Password, Dev CLI/MCP
  const [cookieCloudEnabled, setCookieCloudEnabled] = React.useState(false)
  const [cookieCloudUrl, setCookieCloudUrl] = React.useState('')
  const [cookieCloudUuid, setCookieCloudUuid] = React.useState('')
  const [cookieCloudPassword, setCookieCloudPassword] = React.useState('')
  const [generatedCreds, setGeneratedCreds] = React.useState<CookieCloudCredentialsResponse | null>(
    null
  )
  const [cookiePullResult, setCookiePullResult] = React.useState<CookieCloudPullResponse | null>(
    null
  )
  const [amapKey, setAmapKey] = React.useState('')
  const [currentPassword, setCurrentPassword] = React.useState('')
  const [newPassword, setNewPassword] = React.useState('')
  const [confirmPassword, setConfirmPassword] = React.useState('')

  // Collapsible Developer CLI / MCP section (collapsed by default)
  const [devToolsExpanded, setDevToolsExpanded] = React.useState(false)
  const [showToken, setShowToken] = React.useState(false)
  const [mcpExpanded, setMcpExpanded] = React.useState(false)
  const [confirmRotateOpen, setConfirmRotateOpen] = React.useState(false)

  React.useEffect(() => {
    if (!settings) return
    setAutomationEnabled(Boolean(settings.automation_enabled))
    setMessageJitterEnabled(settings.message_jitter_enabled ?? true)
    setFxRate(String(settings.fx_rate_usd_cny ?? 7.25))
    setWatchdogIntervalSec(String(settings.watchdog_interval_sec ?? 600))
    setRateDefaultText(settings.rate_default_text || '感谢购买，祝您使用愉快！')
    setConfirmNudgeEnabled(Boolean(settings.confirm_nudge_enabled))
    setConfirmNudgeHours(String(settings.confirm_nudge_hours ?? 24))
    setConfirmNudgeText(settings.confirm_nudge_text || DEFAULT_NUDGE_TEXT)
    setCookieCloudEnabled(Boolean(settings.cookiecloud_enabled))
    setCookieCloudUrl(settings.cookiecloud_url || '')
    setCookieCloudUuid(settings.cookiecloud_uuid || '')
    setAiBaseUrl(settings.ai_base_url || '')
    setAiModel(settings.ai_model || '')
    setAiProxyUrl(settings.ai_proxy_url || '')
    setImageGenBaseUrl(settings.image_gen_base_url || '')
    setImageGenModel(settings.image_gen_model || '')
    setImageGenProxyUrl(settings.image_gen_proxy_url || '')
  }, [settings])

  // Save for Tab 1 (Basic & Automation)
  const saveBasicMutation = useMutation({
    mutationFn: () => {
      const payload: SettingsPatchPayload = {
        automation_enabled: automationEnabled,
        message_jitter_enabled: messageJitterEnabled,
        fx_rate_usd_cny: Math.max(1, Number(fxRate) || 7.25),
        watchdog_interval_sec: Math.max(60, Math.floor(Number(watchdogIntervalSec) || 600)),
        rate_default_text: rateDefaultText.trim(),
        confirm_nudge_enabled: confirmNudgeEnabled,
        confirm_nudge_hours: Math.max(1, Math.floor(Number(confirmNudgeHours) || 24)),
        confirm_nudge_text: confirmNudgeText.trim(),
      }
      return apiClient.patchSettings(payload)
    },
    onSuccess: () => {
      toast.success('交易与自动评价设置已保存')
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['dashboard'] })
      void qc.invalidateQueries({ queryKey: ['watchdog-status'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存设置失败')),
  })

  // Save for Tab 3 (AI)
  const saveAiMutation = useMutation({
    mutationFn: () =>
      apiClient.patchSettings({
        ai_base_url: aiBaseUrl.trim(),
        ai_model: aiModel.trim(),
        ai_proxy_url: aiProxyUrl.trim(),
        ...(aiApiKey.trim() ? { ai_api_key: aiApiKey.trim() } : {}),
      }),
    onSuccess: () => {
      setAiApiKey('')
      toast.success('AI 模型接口配置已保存')
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['ai-cs-config'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存 AI 配置失败')),
  })

  const clearAiKeyMutation = useMutation({
    mutationFn: () => apiClient.patchSettings({ clear_ai_api_key: true }),
    onSuccess: () => {
      setAiApiKey('')
      toast.success('已清除已保存的 AI 密钥')
      void qc.invalidateQueries({ queryKey: ['settings'] })
      void qc.invalidateQueries({ queryKey: ['ai-cs-config'] })
    },
    onError: (err) => toast.error(errorMessage(err, '清除密钥失败')),
  })

  const saveImageGenMutation = useMutation({
    mutationFn: () =>
      apiClient.patchSettings({
        image_gen_base_url: imageGenBaseUrl.trim(),
        image_gen_model: imageGenModel.trim(),
        image_gen_proxy_url: imageGenProxyUrl.trim(),
        ...(imageGenApiKey.trim() ? { image_gen_api_key: imageGenApiKey.trim() } : {}),
      }),
    onSuccess: () => {
      setImageGenApiKey('')
      toast.success('AI 生图接口配置已保存')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存 AI 生图接口配置失败')),
  })

  const clearImageGenKeyMutation = useMutation({
    mutationFn: () => apiClient.patchSettings({ clear_image_gen_api_key: true }),
    onSuccess: () => {
      setImageGenApiKey('')
      toast.success('已清除已保存的 AI 生图密钥')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '清除 AI 生图密钥失败')),
  })

  // Save for Tab 4 (CookieCloud + Amap)
  const saveAdvancedMutation = useMutation({
    mutationFn: () => {
      const payload: SettingsPatchPayload = {
        cookiecloud_enabled: cookieCloudEnabled,
        cookiecloud_url: cookieCloudUrl.trim(),
        cookiecloud_uuid: cookieCloudUuid.trim(),
        ...(cookieCloudPassword.trim() ? { cookiecloud_password: cookieCloudPassword.trim() } : {}),
        ...(amapKey.trim() ? { amap_key: amapKey.trim() } : {}),
      }
      return apiClient.patchSettings(payload)
    },
    onSuccess: () => {
      setCookieCloudPassword('')
      setAmapKey('')
      toast.success('系统扩展设置已保存')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '保存高级设置失败')),
  })

  const [freshPlainToken, setFreshPlainToken] = React.useState<string | null>(null)

  const rotateTokenMutation = useMutation({
    mutationFn: () => apiClient.patchSettings({ regenerate_api_token: true }),
    onSuccess: (updated) => {
      setConfirmRotateOpen(false)
      if (updated?.api_token && updated.api_token_masked === false) {
        setFreshPlainToken(updated.api_token)
        setShowToken(true)
        toast.success('已重新生成 API Token，请立即复制保存（离开或刷新后将脱敏隐藏）')
      } else {
        toast.success('已重新生成 API Token，请同步更新外部 CLI / MCP 工具')
      }
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '重新生成 API Token 失败')),
  })

  const genCookieCredsMutation = useMutation({
    mutationFn: () => apiClient.generateCookieCloudCredentials(),
    onSuccess: (res) => {
      setGeneratedCreds(res)
      setCookieCloudEnabled(true)
      setCookieCloudUuid(res.uuid)
      setCookieCloudPassword(res.password)
      toast.success('已生成本地 CookieCloud 接收凭据')
      void qc.invalidateQueries({ queryKey: ['settings'] })
    },
    onError: (err) => toast.error(errorMessage(err, '生成 CookieCloud 凭据失败')),
  })

  const pullCookieCloudMutation = useMutation({
    mutationFn: () =>
      apiClient.pullCookieCloud({
        ...(cookieCloudUrl.trim() ? { url: cookieCloudUrl.trim() } : {}),
        ...(cookieCloudUuid.trim() ? { uuid: cookieCloudUuid.trim() } : {}),
        ...(cookieCloudPassword.trim() ? { password: cookieCloudPassword.trim() } : {}),
      }),
    onSuccess: (res) => {
      setCookiePullResult(res)
      if (res.success) {
        toast.success(
          res.message ||
            `已同步账号 ${res.nickname || res.account_id}（合并 ${res.cookies_merged} 条凭证）`
        )
        void qc.invalidateQueries({ queryKey: ['accounts'] })
        void qc.invalidateQueries({ queryKey: ['dashboard'] })
      } else {
        toast.warning(res.message || '未拉取到有效闲鱼登录凭证')
      }
    },
    onError: (err) => toast.error(errorMessage(err, 'CookieCloud 同步失败')),
  })

  const changePwdMutation = useMutation({
    mutationFn: () => apiClient.changePassword(currentPassword, newPassword),
    onSuccess: (res) => {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmPassword('')
      toast.success(res.message || '管理密码已更新')
    },
    onError: (err) => toast.error(errorMessage(err, '修改密码失败')),
  })

  const handleSaveBasic = () => {
    if (saveBasicMutation.isPending || isLocked('settings:save:basic')) return
    const currentNudgeLint = lintTemplate(confirmNudgeText, 'nudge')
    if (currentNudgeLint.blocking && currentNudgeLint.issues.length > 0) {
      toast.error(`催收提醒话术格式有误：${currentNudgeLint.issues[0].message}`)
      nudgeTextareaRef.current?.focus()
      return
    }
    const currentRateLint = lintTemplate(rateDefaultText, 'rate')
    if (currentRateLint.blocking && currentRateLint.issues.length > 0) {
      toast.error(`自动回评话术格式有误：${currentRateLint.issues[0].message}`)
      rateTextareaRef.current?.focus()
      return
    }
    void runLocked('settings:save:basic', () => saveBasicMutation.mutateAsync())
  }

  const handleChangePwd = async (e: React.FormEvent) => {
    e.preventDefault()
    if (
      changePwdMutation.isPending ||
      pwdSubmittingRef.current ||
      isLocked('settings:pwd')
    ) {
      return
    }
    if (!currentPassword || !newPassword) {
      toast.error('请输入当前密码与新密码')
      return
    }
    if (newPassword.length < 8) {
      toast.error('新密码长度至少需要 8 位')
      return
    }
    if (newPassword !== confirmPassword) {
      toast.error('两次输入的新密码不一致')
      return
    }
    pwdSubmittingRef.current = true
    try {
      await runLocked('settings:pwd', () => changePwdMutation.mutateAsync())
    } finally {
      pwdSubmittingRef.current = false
    }
  }

  const baseOrigin =
    typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8080'
  const hasPlainToken =
    Boolean(freshPlainToken) ||
    (Boolean(settings?.api_token) &&
      settings?.api_token_masked === false &&
      !settings.api_token.includes('***'))
  const apiToken = freshPlainToken || settings?.api_token || 'YOUR_API_TOKEN'
  const isTokenMaskedFromServer =
    !hasPlainToken && (settings?.api_token_masked === true || apiToken.includes('***'))
  const copyableToken = hasPlainToken ? apiToken : 'YOUR_API_TOKEN'
  const maskedToken = isTokenMaskedFromServer
    ? apiToken
    : apiToken.length > 10
      ? `${apiToken.slice(0, 6)}${'•'.repeat(16)}${apiToken.slice(-4)}`
      : '••••••••••••••••'
  const visibleToken = hasPlainToken && showToken ? apiToken : maskedToken
  const mcpUrl = `${baseOrigin}${settings?.mcp_endpoint || '/mcp'}`

  const cliSnippet = (tok: string) =>
    [
      `# 1. 配置服务地址与 API Token`,
      `export XIANYU_URL="${baseOrigin}"`,
      `export XIANYU_API_TOKEN="${tok}"`,
      ``,
      `# 2. 使用 xyhub ctl 或 scripts/xyctl.py 管理店铺`,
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

  const activeNotifyCount =
    settings?.notify_active_count ??
    ((settings?.notify_webhook_url ? 1 : 0) + (settings?.notify_wecom_bot_id ? 1 : 0))

  const rateTemplatesCount = rateDefaultText
    .split('|')
    .map((s) => s.trim())
    .filter(Boolean).length

  const workspaceNavItems = React.useMemo(
    () => [
      {
        to: '/accounts',
        label: '闲鱼账号',
        badge: accountsCount > 0 ? accountsCount : undefined,
      },
      { to: '/settings?tab=basic', label: '交易与自动评价' },
      {
        to: '/settings?tab=notify',
        label: '消息通知',
        badge: activeNotifyCount > 0 ? activeNotifyCount : undefined,
      },
      { to: '/settings?tab=ai', label: 'AI 客服与文案' },
      { to: '/settings?tab=advanced', label: '安全与系统' },
    ],
    [accountsCount, activeNotifyCount]
  )

  if (settingsQuery.isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-10 w-full rounded-md" />
        <Skeleton className="h-64 w-full rounded-lg" />
        <Skeleton className="h-52 w-full rounded-lg" />
      </div>
    )
  }

  const basicSaving = saveBasicMutation.isPending || isLocked('settings:save:basic')

  return (
    <div className="space-y-5 min-w-0">
      <h1 className="sr-only">系统设置</h1>

      {/* Single Unified 5-Tab Workspace Bar — Zero Stacked Duplicate Headers */}
      <SectionSubNav
        items={workspaceNavItems}
        actions={
          activeTab === 'basic' ? (
            <Button
              type="button"
              size="sm"
              className="h-8 px-3.5 text-xs font-medium"
              disabled={basicSaving}
              onClick={handleSaveBasic}
            >
              {basicSaving && <Loader2 className="size-3.5 animate-spin" />}
              保存设置
            </Button>
          ) : undefined
        }
      />

      {/* TAB 1: 交易与自动评价 */}
      {activeTab === 'basic' && (
        <div className="space-y-5 min-w-0">
          {/* Group 1: Automation, Fulfillment & Polling */}
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="border-b border-border/60 px-5 py-4">
              <h2 className="text-sm font-semibold text-foreground">自动值守与交易履约</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                管理全局自动发货开关、消息风控延迟、外币货源汇率与上游库存巡检频率。
              </p>
            </div>

            <div className="divide-y divide-border/60">
              {/* Row 1: 24h Automation Switch */}
              <div className="flex items-center justify-between gap-4 px-5 py-4">
                <div className="min-w-0 space-y-0.5">
                  <div className="text-sm font-medium text-foreground">
                    24 小时自动发货总开关
                  </div>
                  <p className="text-xs text-muted-foreground">
                    开启后自动监听已付款订单秒发卡密、自动回复买家咨询，并每 25 分钟执行会话保活。
                  </p>
                </div>
                <Switch
                  checked={automationEnabled}
                  onCheckedChange={setAutomationEnabled}
                  aria-label="24小时自动发货总开关"
                />
              </div>

              {/* Row 2: Message Jitter */}
              <div className="flex items-center justify-between gap-4 px-5 py-4">
                <div className="min-w-0 space-y-0.5">
                  <div className="text-sm font-medium text-foreground">
                    模拟人工发送随机延迟
                  </div>
                  <p className="text-xs text-muted-foreground">
                    自动发送私信时附加微小随机停顿，降低平台接口频控触发概率。
                  </p>
                </div>
                <Switch
                  checked={messageJitterEnabled}
                  onCheckedChange={setMessageJitterEnabled}
                  aria-label="模拟人工发送随机延迟"
                />
              </div>

              {/* Row 3: Daily Polish Link */}
              <div className="flex flex-col gap-3 px-5 py-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 space-y-0.5">
                  <div className="text-sm font-medium text-foreground">
                    商品定时擦亮与曝光管理
                  </div>
                  <p className="text-xs text-muted-foreground">
                    按早中晚流量时段自动擦亮在售商品，提升自然搜索排序。
                  </p>
                </div>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="min-h-9 w-fit shrink-0 text-xs"
                  onClick={() => navigate('/items?tab=exposure')}
                >
                  配置擦亮策略
                  <ArrowRight className="size-3.5" />
                </Button>
              </div>

              {/* Row 4: USD/CNY FX Rate */}
              <div className="flex flex-col gap-2.5 px-5 py-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 space-y-0.5">
                  <Label htmlFor="set-fx" className="text-sm font-medium text-foreground">
                    海外货源折算汇率 (USD / CNY)
                  </Label>
                  <p className="text-xs text-muted-foreground">
                    用于美元计价代发货源的成本换算与防倒挂利润保护，默认 7.25。
                  </p>
                </div>
                <Input
                  id="set-fx"
                  type="number"
                  step="0.01"
                  min="1"
                  className="h-9 w-32 shrink-0 text-right tabular-nums"
                  value={fxRate}
                  onChange={(e) => setFxRate(e.target.value)}
                />
              </div>

              {/* Row 5: Watchdog Interval */}
              <div className="flex flex-col gap-2.5 px-5 py-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 space-y-0.5">
                  <Label htmlFor="set-watchdog" className="text-sm font-medium text-foreground">
                    上游货源巡检间隔（秒）
                  </Label>
                  <p className="text-xs text-muted-foreground">
                    定时检查代发货源库存与进价波动的轮询间隔，默认 600 秒。
                  </p>
                </div>
                <Input
                  id="set-watchdog"
                  type="number"
                  min="60"
                  step="60"
                  className="h-9 w-32 shrink-0 text-right tabular-nums"
                  value={watchdogIntervalSec}
                  onChange={(e) => setWatchdogIntervalSec(e.target.value)}
                />
              </div>
            </div>
          </section>

          {/* Group 2: Confirm Nudge & Auto-Review */}
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 px-5 py-4">
              <div>
                <h2 className="text-sm font-semibold text-foreground">收货催促与自动回评</h2>
                <p className="mt-0.5 text-xs text-muted-foreground">
                  仅在日间 10:00–21:00 温和提醒超时未确认收货订单，并在订单完成后自动发送好评。
                </p>
              </div>
              <span className="text-xs text-muted-foreground">日间免打扰时段保护：10:00–21:00</span>
            </div>

            <div className="divide-y divide-border/60">
              {/* Row 1: Confirm Nudge Toggle */}
              <div className="flex items-center justify-between gap-4 px-5 py-4">
                <div className="min-w-0 space-y-0.5">
                  <div className="text-sm font-medium text-foreground">
                    发货后日间温和提醒确认收货
                  </div>
                  <p className="text-xs text-muted-foreground">
                    买家超时未确认收货时每单最多在日间发送 1 次礼貌提醒，加快货款结算。
                  </p>
                </div>
                <Switch
                  checked={confirmNudgeEnabled}
                  onCheckedChange={setConfirmNudgeEnabled}
                  aria-label="发货后日间温和提醒确认收货"
                />
              </div>

              {/* Row 2: Nudge Delay Hours */}
              <div className="flex flex-col gap-2.5 px-5 py-4 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 space-y-0.5">
                  <Label htmlFor="set-nudge-hours" className="text-sm font-medium text-foreground">
                    提醒等待时长（小时）
                  </Label>
                  <p className="text-xs text-muted-foreground">
                    发货满指定小时仍未确认收货时触发单次提醒，默认 24 小时。
                  </p>
                </div>
                <Input
                  id="set-nudge-hours"
                  type="number"
                  min="1"
                  max="168"
                  className="h-9 w-32 shrink-0 text-right tabular-nums"
                  value={confirmNudgeHours}
                  onChange={(e) => setConfirmNudgeHours(e.target.value)}
                />
              </div>

              {/* Row 3: Nudge Template */}
              <div className="p-5 min-w-0">
                <TemplateVariableEditor
                  scene="nudge"
                  id="set-nudge-text"
                  value={confirmNudgeText}
                  onChange={setConfirmNudgeText}
                  placeholder={DEFAULT_NUDGE_TEXT}
                  rows={3}
                  textareaRef={nudgeTextareaRef}
                  label="确认收货提醒话术"
                  description="点击变量标签可在光标处插入买家昵称、商品标题或订单号。"
                  headerExtra={
                    <button
                      type="button"
                      onClick={() => {
                        setConfirmNudgeText(DEFAULT_NUDGE_TEXT)
                        toast.info('已恢复默认提醒话术')
                      }}
                      className="text-xs font-medium text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer"
                    >
                      恢复默认话术
                    </button>
                  }
                />
              </div>

              {/* Row 4: Auto-Rate Template */}
              <div className="p-5 min-w-0">
                <TemplateVariableEditor
                  scene="rate"
                  id="set-rate-multi"
                  value={rateDefaultText}
                  onChange={setRateDefaultText}
                  placeholder={PRESET_MULTI_RATES}
                  rows={3}
                  textareaRef={rateTextareaRef}
                  label="买家收货后自动回评话术"
                  description={
                    <>
                      多条评价使用竖线 <code className="rounded bg-muted px-1 font-mono">|</code>{' '}
                      分隔（当前 <strong className="tabular-nums">{rateTemplatesCount}</strong>{' '}
                      条），系统每次随机抽取一条发送。
                    </>
                  }
                  headerExtra={
                    <button
                      type="button"
                      onClick={() => {
                        setRateDefaultText(PRESET_MULTI_RATES)
                        toast.info('已填入 3 条随机回评模板')
                      }}
                      className="text-xs font-medium text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer"
                    >
                      填入多条随机模板
                    </button>
                  }
                />
              </div>
            </div>
          </section>

          {/* Group 3: Reopen Onboarding Wizard */}
          <section className="flex flex-col gap-3 rounded-lg border border-border bg-card px-5 py-4 sm:flex-row sm:items-center sm:justify-between min-w-0">
            <div className="min-w-0 space-y-0.5">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-sm font-medium text-foreground">开店配置向导</h2>
                <Badge variant="secondary" className="text-[11px] tabular-nums">
                  进度 {onboarding.completedCount} / 4
                </Badge>
              </div>
              <p className="text-xs text-muted-foreground">
                首次完成 4 项配置后侧边栏入口会自动收起；如需重新核对账号、发货规则或通知，可随时打开。
              </p>
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9 shrink-0 text-xs font-medium"
              onClick={() => onboarding.reopenOnboarding()}
            >
              重新打开开店向导
            </Button>
          </section>

          {/* Bottom-Right Save CTA */}
          <div className="flex justify-end">
            <Button
              type="button"
              className="min-h-10 px-5 font-medium"
              disabled={basicSaving}
              onClick={handleSaveBasic}
            >
              {basicSaving && <Loader2 className="size-4 animate-spin" />}
              保存设置
            </Button>
          </div>
        </div>
      )}

      {/* TAB 2: 消息通知 */}
      {activeTab === 'notify' && (
        <NotificationChannelsPanel settings={settings} baseOrigin={baseOrigin} />
      )}

      {/* TAB 3: AI 客服与文案 */}
      {activeTab === 'ai' && (
        <div className="space-y-5 min-w-0">
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 px-5 py-4">
              <div className="min-w-0">
                <h2 className="text-sm font-semibold text-foreground">AI 模型接口配置</h2>
                <p className="mt-0.5 text-xs text-muted-foreground">
                  选配功能；未配置时自动发货、关键词回复与保活均正常运作。兼容 DeepSeek、硅基流动、Gemini 与 OpenAI 接口。
                </p>
              </div>
              <StatusBadge
                tone={settings?.ai_api_key_set ? 'success' : 'neutral'}
                dot={Boolean(settings?.ai_api_key_set)}
                label={settings?.ai_api_key_set ? '已配置密钥' : '未配置'}
              />
            </div>
            <div className="p-5 min-w-0">
              <AiConfigPanel
                idPrefix="settings-ai"
                baseUrl={aiBaseUrl}
                onBaseUrlChange={setAiBaseUrl}
                model={aiModel}
                onModelChange={setAiModel}
                apiKey={aiApiKey}
                onApiKeyChange={setAiApiKey}
                apiKeySet={Boolean(settings?.ai_api_key_set)}
                proxyUrl={aiProxyUrl}
                onProxyUrlChange={setAiProxyUrl}
                onSave={() => {
                  if (saveAiMutation.isPending || isLocked('settings:save:ai')) return
                  void runLocked('settings:save:ai', () => saveAiMutation.mutateAsync())
                }}
                saving={saveAiMutation.isPending || isLocked('settings:save:ai')}
                saveLabel="保存设置"
                onClearApiKey={() => {
                  if (clearAiKeyMutation.isPending || isLocked('settings:clear:ai')) return
                  void runLocked('settings:clear:ai', () =>
                    clearAiKeyMutation.mutateAsync()
                  )
                }}
                clearingApiKey={
                  clearAiKeyMutation.isPending || isLocked('settings:clear:ai')
                }
              />
            </div>
          </section>

          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 px-5 py-4">
              <div className="min-w-0">
                <h2 className="text-sm font-semibold text-foreground">AI 生图接口（选配）</h2>
                <p className="mt-0.5 text-xs text-muted-foreground">
                  用于数据驱动优化实验按需生成高对比度商品首图；留空时仅使用本地商品模板图与货源图。兼容 OpenAI Images / 硅基流动接口。
                </p>
              </div>
              <StatusBadge
                tone={
                  settings?.image_gen_api_key_set && settings?.image_gen_model
                    ? 'success'
                    : 'neutral'
                }
                dot={Boolean(settings?.image_gen_api_key_set && settings?.image_gen_model)}
                label={
                  settings?.image_gen_api_key_set
                    ? '已配置密钥'
                    : settings?.image_gen_model
                      ? '沿用文本 AI 密钥'
                      : '未配置'
                }
              />
            </div>

            <div className="p-5 space-y-4 min-w-0">
              <div className="grid gap-4 sm:grid-cols-2 min-w-0">
                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="settings-imggen-url" className="text-xs font-medium">
                    生图接口地址 (Base URL)
                  </Label>
                  <Input
                    id="settings-imggen-url"
                    className="h-9 font-mono text-xs"
                    placeholder="https://api.openai.com/v1 或留空沿用上方接口"
                    value={imageGenBaseUrl}
                    onChange={(e) => setImageGenBaseUrl(e.target.value)}
                  />
                </div>

                <div className="space-y-1.5 min-w-0">
                  <div className="flex items-center justify-between gap-2">
                    <Label htmlFor="settings-imggen-key" className="text-xs font-medium">
                      生图 API 密钥 (API Key)
                    </Label>
                    {settings?.image_gen_api_key_set && (
                      <button
                        type="button"
                        disabled={
                          clearImageGenKeyMutation.isPending ||
                          isLocked('settings:clear:imagegen')
                        }
                        onClick={() => {
                          if (
                            clearImageGenKeyMutation.isPending ||
                            isLocked('settings:clear:imagegen')
                          ) {
                            return
                          }
                          void runLocked('settings:clear:imagegen', () =>
                            clearImageGenKeyMutation.mutateAsync()
                          )
                        }}
                        className="text-[11px] text-destructive hover:underline cursor-pointer disabled:opacity-50"
                      >
                        清除密钥
                      </button>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5 min-w-0">
                    <Input
                      id="settings-imggen-key"
                      type={showImageGenKey ? 'text' : 'password'}
                      autoComplete="off"
                      className="h-9 min-w-0 flex-1 font-mono text-xs"
                      placeholder={
                        settings?.image_gen_api_key_set
                          ? '•••••••• 留空保持不变，输入则覆盖'
                          : '选填，同服务商留空可复用上方密钥'
                      }
                      value={imageGenApiKey}
                      onChange={(e) => setImageGenApiKey(e.target.value)}
                    />
                    <Button
                      type="button"
                      variant="outline"
                      size="icon"
                      className="size-9 shrink-0"
                      aria-label={showImageGenKey ? '隐藏生图密钥' : '显示生图密钥'}
                      onClick={() => setShowImageGenKey((v) => !v)}
                    >
                      {showImageGenKey ? (
                        <EyeOff className="size-3.5" />
                      ) : (
                        <Eye className="size-3.5" />
                      )}
                    </Button>
                  </div>
                </div>
              </div>

              <div className="grid gap-4 sm:grid-cols-2 min-w-0">
                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="settings-imggen-model" className="text-xs font-medium">
                    生图模型 (Model)
                  </Label>
                  <ImageModelPicker
                    id="settings-imggen-model"
                    model={imageGenModel}
                    onModelChange={setImageGenModel}
                    baseUrl={imageGenBaseUrl}
                    apiKey={imageGenApiKey}
                    proxyUrl={imageGenProxyUrl}
                    canFetch={Boolean(
                      (imageGenBaseUrl.trim() || settings?.ai_base_url) &&
                        (imageGenApiKey.trim() ||
                          settings?.image_gen_api_key_set ||
                          settings?.ai_api_key_set)
                    )}
                  />
                </div>

                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="settings-imggen-proxy" className="text-xs font-medium">
                    生图代理地址 (Proxy URL，选填)
                  </Label>
                  <Input
                    id="settings-imggen-proxy"
                    className="h-9 font-mono text-xs"
                    placeholder="留空默认继承上方 AI 代理或直连"
                    value={imageGenProxyUrl}
                    onChange={(e) => setImageGenProxyUrl(e.target.value)}
                  />
                </div>
              </div>

              <div className="flex justify-end border-t border-border/60 pt-3.5">
                <ActionLockButton
                  lockKey="settings:save:imagegen"
                  size="sm"
                  className="min-h-9 px-4 text-xs font-medium"
                  externalLoading={saveImageGenMutation.isPending}
                  loadingText="正在保存…"
                  onAction={() =>
                    runLocked('settings:save:imagegen', () =>
                      saveImageGenMutation.mutateAsync()
                    )
                  }
                >
                  保存生图配置
                </ActionLockButton>
              </div>
            </div>
          </section>
        </div>
      )}

      {/* TAB 4: 安全与系统 */}
      {activeTab === 'advanced' && (
        <div className="space-y-5 min-w-0">
          {/* Card 1: Admin Password */}
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="border-b border-border/60 px-5 py-4">
              <h2 className="text-sm font-semibold text-foreground">修改管理密码</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                更新登录本管理后台的管理员密码，建议设置至少 8 位字母与数字组合。
              </p>
            </div>
            <div className="p-5">
              <form
                onSubmit={(e) => void handleChangePwd(e)}
                className="grid gap-4 sm:grid-cols-4 items-end min-w-0"
              >
                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="pwd-cur" className="text-xs">
                    当前密码
                  </Label>
                  <Input
                    id="pwd-cur"
                    type="password"
                    autoComplete="current-password"
                    className="h-9"
                    placeholder="输入当前密码"
                    value={currentPassword}
                    disabled={changePwdMutation.isPending || isLocked('settings:pwd')}
                    onChange={(e) => setCurrentPassword(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="pwd-new" className="text-xs">
                    新密码（至少 8 位）
                  </Label>
                  <Input
                    id="pwd-new"
                    type="password"
                    autoComplete="new-password"
                    className="h-9"
                    placeholder="设置新密码"
                    value={newPassword}
                    disabled={changePwdMutation.isPending || isLocked('settings:pwd')}
                    onChange={(e) => setNewPassword(e.target.value)}
                  />
                </div>
                <div className="space-y-1.5 min-w-0">
                  <Label htmlFor="pwd-confirm" className="text-xs">
                    确认新密码
                  </Label>
                  <Input
                    id="pwd-confirm"
                    type="password"
                    autoComplete="new-password"
                    className="h-9"
                    placeholder="再次输入新密码"
                    value={confirmPassword}
                    disabled={changePwdMutation.isPending || isLocked('settings:pwd')}
                    onChange={(e) => setConfirmPassword(e.target.value)}
                  />
                </div>
                <Button
                  type="submit"
                  className="h-9 font-medium"
                  disabled={changePwdMutation.isPending || isLocked('settings:pwd')}
                >
                  {(changePwdMutation.isPending || isLocked('settings:pwd')) && (
                    <Loader2 className="size-3.5 animate-spin" />
                  )}
                  更新密码
                </Button>
              </form>
            </div>
          </section>

          {/* Card 2: CookieCloud & Amap Integration */}
          <section className="rounded-lg border border-border bg-card min-w-0">
            <div className="border-b border-border/60 px-5 py-4">
              <h2 className="text-sm font-semibold text-foreground">
                CookieCloud 凭证同步与地图服务
              </h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                可选扩展配置；用于桌面浏览器加密同步闲鱼 Cookie 或发布商品时精确检索发货地点。
              </p>
            </div>

            <div className="divide-y divide-border/60">
              {/* CookieCloud Block */}
              <div className="p-5 space-y-4 min-w-0">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-medium text-foreground">
                        启用 CookieCloud 同步
                      </span>
                      <StatusBadge
                        tone={
                          settings?.cookiecloud_password_set || generatedCreds
                            ? 'success'
                            : 'neutral'
                        }
                        label={
                          settings?.cookiecloud_password_set || generatedCreds
                            ? '已生成凭据'
                            : '未配置'
                        }
                      />
                    </div>
                    <p className="text-xs text-muted-foreground">
                      配合浏览器 CookieCloud 扩展通过端对端 AES 加密同步闲鱼登录状态。
                    </p>
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    <ActionLockButton
                      lockKey="settings:cc:gen"
                      variant="outline"
                      size="sm"
                      className="h-8 text-xs"
                      externalLoading={genCookieCredsMutation.isPending}
                      loadingText="生成中…"
                      onAction={() =>
                        runLocked('settings:cc:gen', () =>
                          genCookieCredsMutation.mutateAsync()
                        )
                      }
                    >
                      <Wand2 className="size-3.5" />
                      生成本地接收凭据
                    </ActionLockButton>
                    <ActionLockButton
                      lockKey="settings:cc:pull"
                      variant="outline"
                      size="sm"
                      className="h-8 text-xs"
                      externalLoading={pullCookieCloudMutation.isPending}
                      loadingText="拉取中…"
                      onAction={() =>
                        runLocked('settings:cc:pull', () =>
                          pullCookieCloudMutation.mutateAsync()
                        )
                      }
                    >
                      <RefreshCw className="size-3.5" />
                      立即拉取
                    </ActionLockButton>
                    <Switch
                      checked={cookieCloudEnabled}
                      onCheckedChange={setCookieCloudEnabled}
                      aria-label="启用 CookieCloud 同步"
                    />
                  </div>
                </div>

                <div className="grid gap-3 sm:grid-cols-3 min-w-0">
                  <div className="space-y-1 min-w-0">
                    <div className="text-xs text-muted-foreground">本地接收端地址</div>
                    <div className="flex items-center gap-1.5">
                      <code className="flex-1 truncate rounded-md border border-border bg-muted/30 px-2.5 py-1.5 font-mono text-xs">
                        {generatedCreds?.push_server_url ||
                          `${baseOrigin}/api/public/cookiecloud`}
                      </code>
                      <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="size-8 shrink-0"
                        aria-label="复制 CookieCloud 服务器地址"
                        onClick={() =>
                          void copyText(
                            generatedCreds?.push_server_url ||
                              `${baseOrigin}/api/public/cookiecloud`,
                            'CookieCloud 服务器地址已复制'
                          )
                        }
                      >
                        <Copy className="size-3.5" />
                      </Button>
                    </div>
                  </div>

                  <div className="space-y-1 min-w-0">
                    <Label htmlFor="set-cc-uuid" className="text-xs text-muted-foreground">
                      UUID (User Key)
                    </Label>
                    <div className="flex items-center gap-1.5">
                      <Input
                        id="set-cc-uuid"
                        spellCheck={false}
                        autoComplete="off"
                        value={cookieCloudUuid}
                        onChange={(e) => setCookieCloudUuid(e.target.value)}
                        placeholder="点击上方生成"
                        className="h-8 font-mono text-xs"
                      />
                      <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="size-8 shrink-0"
                        aria-label="复制 CookieCloud UUID"
                        disabled={!cookieCloudUuid.trim()}
                        onClick={() => void copyText(cookieCloudUuid.trim(), 'UUID 已复制')}
                      >
                        <Copy className="size-3.5" />
                      </Button>
                    </div>
                  </div>

                  <div className="space-y-1 min-w-0">
                    <Label htmlFor="set-cc-pwd" className="text-xs text-muted-foreground">
                      端对端加密密码
                    </Label>
                    <div className="flex items-center gap-1.5">
                      <Input
                        id="set-cc-pwd"
                        type={generatedCreds ? 'text' : 'password'}
                        spellCheck={false}
                        autoComplete="off"
                        value={cookieCloudPassword}
                        onChange={(e) => setCookieCloudPassword(e.target.value)}
                        placeholder={
                          settings?.cookiecloud_password_set
                            ? '•••••••• 留空不变'
                            : '点击生成或手动填写'
                        }
                        className="h-8 font-mono text-xs"
                      />
                      <Button
                        type="button"
                        variant="outline"
                        size="icon-sm"
                        className="size-8 shrink-0"
                        aria-label="复制 CookieCloud 加密密码"
                        disabled={!cookieCloudPassword.trim()}
                        onClick={() =>
                          void copyText(cookieCloudPassword.trim(), '加密密码已复制')
                        }
                      >
                        <Copy className="size-3.5" />
                      </Button>
                    </div>
                  </div>
                </div>

                <div className="space-y-1 min-w-0">
                  <Label htmlFor="set-cookiecloud-url" className="text-xs text-muted-foreground">
                    外部自建 CookieCloud 地址（选填，留空默认使用本地接收端）
                  </Label>
                  <Input
                    id="set-cookiecloud-url"
                    spellCheck={false}
                    autoComplete="off"
                    className="h-9"
                    placeholder="https://cookiecloud.example.com"
                    value={cookieCloudUrl}
                    onChange={(e) => setCookieCloudUrl(e.target.value)}
                  />
                </div>

                {cookiePullResult && (
                  <div className="rounded-md border border-border bg-muted/25 p-3 text-xs space-y-1">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-medium text-foreground">
                        {cookiePullResult.message || 'CookieCloud 同步完成'}
                      </span>
                      <span className="text-muted-foreground tabular-nums">
                        合并 {cookiePullResult.cookies_merged} 条凭证
                        {cookiePullResult.has_x5sec ? ' · 含验证凭证' : ''}
                      </span>
                    </div>
                    <div className="text-muted-foreground">
                      账号：{cookiePullResult.nickname || cookiePullResult.account_id}
                      {cookiePullResult.domains_found?.length > 0
                        ? ` · 域名：${cookiePullResult.domains_found.join(', ')}`
                        : ''}
                    </div>
                  </div>
                )}
              </div>

              {/* Amap Row */}
              <div className="flex flex-col gap-3 px-5 py-4 sm:flex-row sm:items-center sm:justify-between min-w-0">
                <div className="min-w-0 space-y-0.5">
                  <div className="flex items-center gap-2">
                    <Label htmlFor="set-amap" className="text-sm font-medium text-foreground">
                      高德开放平台 Web 服务 Key
                    </Label>
                    <StatusBadge
                      tone={settings?.amap_key_set ? 'success' : 'neutral'}
                      label={settings?.amap_key_set ? '已配置' : '选填'}
                    />
                  </div>
                  <p className="text-xs text-muted-foreground">
                    未配置时仍可选择常用城市发布商品；配置后支持精确检索全国任意发货地点。
                  </p>
                </div>
                <Input
                  id="set-amap"
                  type="password"
                  spellCheck={false}
                  autoComplete="off"
                  className="h-9 sm:w-72 shrink-0"
                  placeholder={
                    settings?.amap_key_set
                      ? '•••••••• 留空保持不变'
                      : '输入高德 Web 服务 Key'
                  }
                  value={amapKey}
                  onChange={(e) => setAmapKey(e.target.value)}
                />
              </div>
            </div>

            <div className="flex justify-end border-t border-border/60 bg-muted/15 px-5 py-3">
              <ActionLockButton
                lockKey="settings:save:adv"
                size="sm"
                className="min-h-9 px-4"
                externalLoading={saveAdvancedMutation.isPending}
                loadingText="正在保存…"
                onAction={() =>
                  runLocked('settings:save:adv', () => saveAdvancedMutation.mutateAsync())
                }
              >
                保存设置
              </ActionLockButton>
            </div>
          </section>

          {/* Card 3: Collapsible Developer CLI / MCP Token */}
          <section className="rounded-lg border border-border bg-card min-w-0">
            <button
              type="button"
              aria-expanded={devToolsExpanded}
              onClick={() => setDevToolsExpanded((v) => !v)}
              className="flex min-h-12 w-full items-center justify-between gap-3 px-5 py-3.5 text-left hover:bg-muted/30 transition-colors cursor-pointer rounded-lg"
            >
              <div className="space-y-0.5 min-w-0">
                <div className="flex flex-wrap items-center gap-2 text-sm font-semibold text-foreground">
                  <span>开发者接口与自动化令牌 (CLI / MCP API Token)</span>
                </div>
                <p className="text-xs text-muted-foreground">
                  用于通过命令行工具 xyhub ctl 或 MCP 客户端远程管理商品、库存与订单。
                </p>
              </div>
              {devToolsExpanded ? (
                <ChevronDown className="size-4 shrink-0 text-muted-foreground" />
              ) : (
                <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
              )}
            </button>

            {devToolsExpanded && (
              <div className="space-y-4 border-t border-border/60 p-5 min-w-0">
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="text-xs font-medium text-foreground">
                      API_TOKEN（接口访问密钥）
                    </div>
                    {isTokenMaskedFromServer && (
                      <span className="text-[11px] text-muted-foreground">已脱敏保护</span>
                    )}
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <code className="flex-1 min-w-[200px] truncate rounded-md border border-border bg-muted/40 px-3 py-2 font-mono text-xs">
                      {visibleToken}
                    </code>
                    {hasPlainToken && (
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        className="h-9"
                        onClick={() => setShowToken((v) => !v)}
                      >
                        {showToken ? (
                          <EyeOff className="size-3.5" />
                        ) : (
                          <Eye className="size-3.5" />
                        )}
                        {showToken ? '隐藏' : '显示'}
                      </Button>
                    )}
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-9"
                      disabled={isTokenMaskedFromServer}
                      title={
                        isTokenMaskedFromServer
                          ? '历史密钥已脱敏，如需明文请点击「重置密钥」一次性获取'
                          : '复制 API Token'
                      }
                      onClick={() => void copyText(apiToken, 'API Token 已复制')}
                    >
                      <Copy className="size-3.5" />
                      复制
                    </Button>
                    <Button
                      type="button"
                      variant="destructive"
                      size="sm"
                      className="h-9"
                      disabled={
                        rotateTokenMutation.isPending || isLocked('settings:token:rotate')
                      }
                      onClick={() => setConfirmRotateOpen(true)}
                    >
                      <RefreshCw
                        className={cn(
                          'size-3.5',
                          rotateTokenMutation.isPending && 'animate-spin'
                        )}
                      />
                      重置密钥
                    </Button>
                  </div>
                  {freshPlainToken ? (
                    <p className="rounded-md border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-800 dark:text-amber-300">
                      新密钥仅本次明文展示，请立即复制保存；离开或刷新页面后将自动脱敏隐藏。
                    </p>
                  ) : isTokenMaskedFromServer ? (
                    <p className="text-[11px] text-muted-foreground">
                      出于安全考虑，已保存的密钥仅展示脱敏预览；如需重新获取明文，请点击右侧「重置密钥」。
                    </p>
                  ) : null}
                </div>

                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-medium text-foreground">CLI 环境变量与示例</span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="h-7 text-xs"
                      onClick={() =>
                        void copyText(
                          cliSnippet(copyableToken),
                          hasPlainToken
                            ? 'CLI 配置已复制'
                            : 'CLI 模板已复制（请替换 YOUR_API_TOKEN）'
                        )
                      }
                    >
                      <Copy className="size-3" />
                      复制脚本
                    </Button>
                  </div>
                  <pre className="overflow-x-auto rounded-md border border-border bg-muted/30 p-3 font-mono text-xs leading-relaxed">
                    {cliSnippet(hasPlainToken ? visibleToken : 'YOUR_API_TOKEN')}
                  </pre>
                </div>

                <div className="rounded-md border border-border">
                  <button
                    type="button"
                    aria-expanded={mcpExpanded}
                    onClick={() => setMcpExpanded((v) => !v)}
                    className="flex w-full items-center justify-between px-3.5 py-2.5 text-left text-xs font-medium hover:bg-muted/30 cursor-pointer"
                  >
                    <span>Streamable HTTP `/mcp` 客户端配置</span>
                    {mcpExpanded ? (
                      <ChevronDown className="size-4 text-muted-foreground" />
                    ) : (
                      <ChevronRight className="size-4 text-muted-foreground" />
                    )}
                  </button>
                  {mcpExpanded && (
                    <div className="space-y-2 border-t border-border/60 px-3.5 py-3">
                      <div className="flex items-center justify-between text-xs">
                        <span className="text-muted-foreground">
                          Endpoint: <code className="text-foreground font-mono">{mcpUrl}</code>
                        </span>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          className="h-7 text-xs"
                          onClick={() =>
                            void copyText(
                              mcpSnippet(copyableToken),
                              hasPlainToken
                                ? 'MCP JSON 已复制'
                                : 'MCP 模板已复制（请替换 YOUR_API_TOKEN）'
                            )
                          }
                        >
                          <Copy className="size-3" />
                          复制 JSON
                        </Button>
                      </div>
                      <pre className="overflow-x-auto rounded-md border border-border bg-muted/30 p-2.5 font-mono text-xs">
                        {mcpSnippet(hasPlainToken ? visibleToken : 'YOUR_API_TOKEN')}
                      </pre>
                    </div>
                  )}
                </div>
              </div>
            )}
          </section>
        </div>
      )}

      <ConfirmDialog
        open={confirmRotateOpen}
        onOpenChange={setConfirmRotateOpen}
        title="确认重新生成 API Token？"
        description="生成新密钥后，旧的 API Token 将立即失效，所有已接入的命令行或 MCP 工具需要同步更新密钥。"
        confirmLabel="确认重置"
        variant="destructive"
        loading={rotateTokenMutation.isPending || isLocked('settings:token:rotate')}
        onConfirm={() => {
          void runLocked('settings:token:rotate', () =>
            rotateTokenMutation.mutateAsync()
          )
        }}
      />
    </div>
  )
}
