import { lazy, Suspense, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  BellRing,
  Check,
  CheckCheck,
  Link2,
  Plus,
  QrCode,
  RefreshCw,
  Store,
  Truck,
} from 'lucide-react'
import { toast } from 'sonner'
import { PageHeader } from '@/components/common/PageHeader'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useOnboarding } from '@/hooks/useOnboarding'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
const QrLoginDialog = lazy(() =>
  import('@/pages/accounts/QrLoginDialog').then((m) => ({ default: m.QrLoginDialog }))
)
import { Button } from '@/components/ui/button'
import { Progress } from '@/components/ui/progress'
import { Switch } from '@/components/ui/switch'

const FAQ_ITEMS = [
  {
    q: '关闭电脑或浏览器后，系统还会继续自动发货吗？',
    a: '会。只要部署本服务的服务器或 NAS 处于运行状态，关闭浏览器后依然 24 小时监听订单发货、自动回复并执行会话保活。',
  },
  {
    q: '已在手机闲鱼上架的商品如何接入自动发货？',
    a: '前往「商品管理」，点击同步最新在售商品，在目标商品行绑定对应的发货规则即可生效。',
  },
  {
    q: '本地卡密售罄时如何避免买家误拍？',
    a: '在「自动发货 -> 缺货保护」启用库存保护后，零库存商品可自动临时调高售价防拍，补充库存后自动恢复原价。',
  },
  {
    q: '外出未携带电脑时账号登录过期如何恢复？',
    a: '配置消息通知后，离线告警会附带一次性手机远程重登链接，手机点开即可直接唤起闲鱼 App 恢复连接。',
  },
]

const AUTOMATION_HIGHLIGHTS = [
  '25 分钟周期自动保活',
  '付款订单秒级自动履约',
  '定时自动擦亮在售商品',
  '确认收货后自动回评',
]

export function QuickStartPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [qrOpen, setQrOpen] = useState(false)
  const [refreshing, setRefreshing] = useState(false)

  const onboarding = useOnboarding({ forceFetch: true })
  const {
    step1Done,
    step2Done,
    step3Done,
    step4Done,
    completedCount,
    remainingCount,
    progressPct,
    accountsCount,
    onlineAccountsCount,
    activeProductsCount,
    onlineItemsCount,
    boundOnlineItemsCount,
    unboundOnlineItemsCount,
    notifyActiveCount,
    notifyActiveChannels,
    automationEnabled,
    dismissOnboarding,
  } = onboarding

  const toggleAutomation = useMutation({
    mutationFn: (enabled: boolean) =>
      apiClient.patchSettings({ automation_enabled: enabled }),
    onSuccess: (updated) => {
      queryClient.setQueryData(['settings'], updated)
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      toast.success(
        updated.automation_enabled
          ? '已开启 24 小时自动发货总开关'
          : '已暂停 24 小时自动发货总开关'
      )
    },
    onError: (err) => {
      toast.error(errorMessage(err, '切换自动发货总开关失败'))
    },
  })

  const stepPills = [
    { num: '01', label: '绑定闲鱼账号', done: step1Done },
    { num: '02', label: '配置发货规则', done: step2Done },
    { num: '03', label: '启用消息通知', done: step3Done },
    { num: '04', label: '开启自动值守', done: step4Done },
  ]

  const handleRefresh = async () => {
    setRefreshing(true)
    try {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['accounts'] }),
        queryClient.invalidateQueries({ queryKey: ['products'] }),
        queryClient.invalidateQueries({ queryKey: ['items'] }),
        queryClient.invalidateQueries({ queryKey: ['settings'] }),
      ])
      toast.success('配置进度已刷新')
    } finally {
      setRefreshing(false)
    }
  }

  const handleFinishAndDismiss = () => {
    dismissOnboarding()
    toast.success('已收起开店向导，后续可在「账号与设置」或按 ⌘K 重新打开')
    navigate('/dashboard')
  }

  return (
    <div className="space-y-5 min-w-0">
      <PageHeader
        title="开店配置向导"
        description="按顺序完成以下 4 项基础配置即可启用全自动接单与履约；全部完成后侧边栏入口将自动收起。"
        badge={
          <StatusBadge
            tone={completedCount === 4 ? 'success' : 'neutral'}
            dot={completedCount === 4}
            label={completedCount === 4 ? '已完成 (4/4)' : `进度 ${completedCount} / 4`}
          />
        }
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="min-h-9"
              disabled={refreshing}
              onClick={() => void handleRefresh()}
            >
              <RefreshCw className={cn('size-3.5', refreshing && 'animate-spin')} />
              刷新状态
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9 font-medium"
              onClick={handleFinishAndDismiss}
            >
              <CheckCheck className="size-3.5" />
              完成并收起向导
            </Button>
          </>
        }
      />

      {/* Overall Progress Card */}
      <section className="rounded-lg border border-border bg-card p-5 space-y-4">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="space-y-0.5">
            <h2 className="text-sm font-semibold text-foreground">
              {completedCount === 4
                ? '全部 4 项基础配置已就绪，店铺处于自动值守状态'
                : `已完成 ${completedCount} / 4 项配置，还剩 ${remainingCount} 项待完成`}
            </h2>
            <p className="text-xs text-muted-foreground">
              {completedCount === 4
                ? '您可以收起向导进入日常工作台，或直接前往发布新商品。'
                : '完成下方标记为「待配置」的步骤即可打通自动接单、发卡与异常告警闭环。'}
            </p>
          </div>

          <StatusBadge
            tone={automationEnabled ? 'success' : 'neutral'}
            dot={automationEnabled}
            label={automationEnabled ? '自动值守：运行中' : '自动值守：未开启'}
          />
        </div>

        <div className="space-y-1.5">
          <div className="flex items-center justify-between text-xs">
            <span className="text-muted-foreground">整体完成度</span>
            <span className="font-medium text-foreground tabular-nums">{progressPct}%</span>
          </div>
          <Progress value={progressPct} className="h-1.5" />
        </div>

        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
          {stepPills.map((pill) => (
            <div
              key={pill.num}
              className="flex items-center gap-2 rounded-md border border-border bg-muted/20 px-3 py-2 text-xs"
            >
              {pill.done ? (
                <span className="flex size-4 shrink-0 items-center justify-center rounded-full bg-emerald-500/15 text-emerald-700 dark:text-emerald-300">
                  <Check className="size-3" />
                </span>
              ) : (
                <span className="font-mono text-[11px] font-medium text-muted-foreground">
                  {pill.num}
                </span>
              )}
              <span
                className={cn(
                  'truncate',
                  pill.done ? 'font-medium text-foreground' : 'text-muted-foreground'
                )}
              >
                {pill.label}
              </span>
            </div>
          ))}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border/60 pt-3.5">
          <span className="text-xs text-muted-foreground">
            收起后可随时在「账号与设置」或按{' '}
            <kbd className="rounded border border-border bg-muted px-1 font-mono text-[10px]">
              ⌘K
            </kbd>{' '}
            重新打开向导。
          </span>
          <div className="flex flex-wrap items-center gap-2">
            {completedCount === 4 && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                className="h-8 text-xs"
                onClick={() => navigate('/publish')}
              >
                <Plus className="size-3.5" />
                发布新商品
              </Button>
            )}
            <Button
              type="button"
              variant={completedCount === 4 ? 'default' : 'outline'}
              size="sm"
              className="h-8 text-xs font-medium"
              onClick={handleFinishAndDismiss}
            >
              进入工作台
              <ArrowRight className="size-3.5" />
            </Button>
          </div>
        </div>
      </section>

      {/* 4-Step Configuration Grid */}
      <div className="grid gap-4 md:grid-cols-2">
        {/* Step 1 */}
        <section className="flex flex-col justify-between rounded-lg border border-border bg-card p-5 gap-4">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="space-y-1">
                <div className="font-mono text-xs text-muted-foreground">STEP 01</div>
                <h2 className="text-sm font-semibold text-foreground">绑定闲鱼账号</h2>
              </div>
              <StatusBadge
                tone={step1Done ? 'success' : 'neutral'}
                dot={step1Done}
                label={step1Done ? '已完成' : '待配置'}
              />
            </div>

            <p className="text-xs leading-relaxed text-muted-foreground">
              使用手机闲鱼 App 扫描二维码授权连接，系统将每 25 分钟自动保活续期并实时同步订单。
            </p>

            <div className="flex items-center gap-2 rounded-md border border-border bg-muted/25 px-3 py-2 text-xs">
              <Store className="size-3.5 shrink-0 text-muted-foreground" />
              {accountsCount > 0 ? (
                <span className="text-foreground">
                  已绑定 <strong className="tabular-nums">{accountsCount}</strong> 个账号（
                  <strong className="tabular-nums">{onlineAccountsCount}</strong> 个在线）
                </span>
              ) : (
                <span className="text-muted-foreground">当前尚未绑定任何闲鱼账号</span>
              )}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              className="min-h-9 px-4 text-xs font-medium"
              variant={step1Done && onlineAccountsCount > 0 ? 'outline' : 'default'}
              onClick={() => setQrOpen(true)}
            >
              <QrCode className="size-3.5" />
              {step1Done
                ? onlineAccountsCount === 0
                  ? '扫码恢复在线'
                  : '添加更多账号'
                : '立即扫码绑定'}
            </Button>
            {accountsCount > 0 && (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="min-h-9 text-xs"
                onClick={() => navigate('/accounts')}
              >
                管理账号
                <ArrowRight className="size-3.5" />
              </Button>
            )}
          </div>
        </section>

        {/* Step 2 */}
        <section className="flex flex-col justify-between rounded-lg border border-border bg-card p-5 gap-4">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="space-y-1">
                <div className="font-mono text-xs text-muted-foreground">STEP 02</div>
                <h2 className="text-sm font-semibold text-foreground">
                  配置发货规则并关联在售商品
                </h2>
              </div>
              <StatusBadge
                tone={
                  step2Done
                    ? unboundOnlineItemsCount > 0
                      ? 'warning'
                      : 'success'
                    : 'neutral'
                }
                dot={step2Done}
                label={
                  step2Done
                    ? unboundOnlineItemsCount > 0
                      ? `${unboundOnlineItemsCount} 件未绑`
                      : '已完成'
                    : '待配置'
                }
              />
            </div>

            <p className="text-xs leading-relaxed text-muted-foreground">
              创建固定文本、本地卡密池或上游代发规则，并关联到在售商品，买家付款后自动触发交付。
            </p>

            <div className="grid grid-cols-2 gap-2.5 rounded-md border border-border bg-muted/25 px-3 py-2 text-xs">
              <div className="flex items-center gap-2">
                <Truck className="size-3.5 shrink-0 text-muted-foreground" />
                <div>
                  <div className="text-[11px] text-muted-foreground">已启用规则</div>
                  <div className="font-semibold text-foreground tabular-nums">
                    {activeProductsCount} 条
                  </div>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <Link2 className="size-3.5 shrink-0 text-muted-foreground" />
                <div>
                  <div className="text-[11px] text-muted-foreground">已关联在售商品</div>
                  <div className="font-semibold text-foreground tabular-nums">
                    {boundOnlineItemsCount} / {onlineItemsCount} 件
                  </div>
                </div>
              </div>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              className="min-h-9 px-4 text-xs font-medium"
              variant={activeProductsCount > 0 && step2Done ? 'outline' : 'default'}
              onClick={() => navigate('/delivery/rules')}
            >
              配置发货规则
              <ArrowRight className="size-3.5" />
            </Button>
            <Button
              type="button"
              size="sm"
              className="min-h-9 text-xs"
              variant={
                activeProductsCount > 0 && unboundOnlineItemsCount > 0 ? 'default' : 'outline'
              }
              onClick={() => navigate('/items?unbound=1')}
            >
              关联商品
              {unboundOnlineItemsCount > 0 ? ` (${unboundOnlineItemsCount})` : ''}
            </Button>
          </div>
        </section>

        {/* Step 3 */}
        <section className="flex flex-col justify-between rounded-lg border border-border bg-card p-5 gap-4">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="space-y-1">
                <div className="font-mono text-xs text-muted-foreground">STEP 03</div>
                <h2 className="text-sm font-semibold text-foreground">启用消息通知渠道</h2>
              </div>
              <StatusBadge
                tone={step3Done ? 'success' : 'neutral'}
                dot={step3Done}
                label={step3Done ? '已完成' : '待配置'}
              />
            </div>

            <p className="text-xs leading-relaxed text-muted-foreground">
              支持 QQ 邮箱（微信提醒弹窗）、iOS Bark、ntfy、飞书、钉钉与企业微信，及时接收异常与离线通知。
            </p>

            <div className="flex items-center gap-2 rounded-md border border-border bg-muted/25 px-3 py-2 text-xs">
              <BellRing className="size-3.5 shrink-0 text-muted-foreground" />
              {step3Done ? (
                <span className="text-foreground truncate">
                  已启用 {notifyActiveCount > 0 ? `${notifyActiveCount} 个` : ''}通知渠道
                  {notifyActiveChannels.length > 0
                    ? `（${notifyActiveChannels.join('、')}）`
                    : ''}
                </span>
              ) : (
                <span className="text-muted-foreground">尚未启用任何消息通知渠道</span>
              )}
            </div>
          </div>

          <div>
            <Button
              type="button"
              size="sm"
              className="min-h-9 px-4 text-xs font-medium"
              variant={step3Done ? 'outline' : 'default'}
              onClick={() => navigate('/settings?tab=notify')}
            >
              {step3Done ? '管理通知渠道' : '配置消息通知'}
              <ArrowRight className="size-3.5" />
            </Button>
          </div>
        </section>

        {/* Step 4 */}
        <section className="flex flex-col justify-between rounded-lg border border-border bg-card p-5 gap-4">
          <div className="space-y-3">
            <div className="flex items-start justify-between gap-3">
              <div className="space-y-1">
                <div className="font-mono text-xs text-muted-foreground">STEP 04</div>
                <h2 className="text-sm font-semibold text-foreground">
                  开启 24 小时自动发货总开关
                </h2>
              </div>
              <StatusBadge
                tone={step4Done ? 'success' : 'neutral'}
                dot={step4Done}
                label={step4Done ? '已开启' : '未开启'}
              />
            </div>

            <p className="text-xs leading-relaxed text-muted-foreground">
              打开全局自动化开关后，系统自动接管订单发货、关键词回复、定时擦亮与账号保活。
            </p>

            <div className="flex items-center justify-between gap-3 rounded-md border border-border bg-muted/25 px-3.5 py-2.5">
              <div className="min-w-0">
                <div className="text-xs font-medium text-foreground">
                  {automationEnabled ? '24 小时自动值守运行中' : '当前处于暂停状态'}
                </div>
                <div className="text-[11px] text-muted-foreground">
                  随时可通过右侧开关启停全局自动化
                </div>
              </div>
              <Switch
                checked={automationEnabled}
                disabled={toggleAutomation.isPending}
                onCheckedChange={(checked) => toggleAutomation.mutate(checked)}
                aria-label="切换24小时自动发货总开关"
              />
            </div>
          </div>

          <div>
            {!automationEnabled ? (
              <Button
                type="button"
                size="sm"
                className="min-h-9 px-4 text-xs font-medium"
                disabled={toggleAutomation.isPending}
                onClick={() => toggleAutomation.mutate(true)}
              >
                开启自动发货
              </Button>
            ) : (
              <div className="flex flex-wrap gap-1.5">
                {AUTOMATION_HIGHLIGHTS.map((label) => (
                  <span
                    key={label}
                    className="inline-flex items-center rounded bg-muted px-2 py-0.5 text-[11px] text-muted-foreground"
                  >
                    {label}
                  </span>
                ))}
              </div>
            )}
          </div>
        </section>
      </div>

      {/* FAQ Section */}
      <section className="rounded-lg border border-border bg-card">
        <div className="border-b border-border/60 px-5 py-3.5">
          <h2 className="text-sm font-semibold text-foreground">常见问题说明</h2>
        </div>
        <div className="grid gap-4 p-5 md:grid-cols-2">
          {FAQ_ITEMS.map((item) => (
            <div key={item.q} className="space-y-1">
              <h3 className="text-xs font-semibold text-foreground">{item.q}</h3>
              <p className="text-xs leading-relaxed text-muted-foreground">{item.a}</p>
            </div>
          ))}
        </div>
      </section>

      {/* Embedded QR Login Dialog */}
      {qrOpen && (
        <Suspense fallback={null}>
          <QrLoginDialog
            open={qrOpen}
            onOpenChange={setQrOpen}
            onSuccess={(msg) => {
              toast.success(msg || '闲鱼账号绑定成功')
              void queryClient.invalidateQueries({ queryKey: ['accounts'] })
              void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
              void queryClient.invalidateQueries({ queryKey: ['items'] })
            }}
          />
        </Suspense>
      )}
    </div>
  )
}
