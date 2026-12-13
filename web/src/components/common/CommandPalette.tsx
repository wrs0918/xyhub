import * as React from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import {
  ArrowRight,
  Bell,
  Cloud,
  CornerDownLeft,
  HeartPulse,
  ListChecks,
  Loader2,
  QrCode,
  RefreshCw,
  Search,
  Sparkles,
  type LucideIcon,
} from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import { useOnboarding } from '@/hooks/useOnboarding'
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog'
import { Badge } from '@/components/ui/badge'

export interface CommandNavTarget {
  to: string
  label: string
  hint?: string
  group: string
  icon: LucideIcon
  keywords?: string
}

export interface CommandPaletteProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  navTargets: CommandNavTarget[]
  onOpenQrLogin?: () => void
}

interface PaletteItem {
  id: string
  kind: 'action' | 'nav'
  label: string
  description: string
  group: string
  icon: LucideIcon
  keywords: string
  shortcut?: string
  run: () => void | Promise<void>
}

const ROUTE_SEARCH_METADATA: Record<
  string,
  { displayLabel?: string; displayHint?: string; keywords: string }
> = {
  '/quickstart': {
    displayLabel: '开店配置向导',
    displayHint: '核对账号连接、自动发货规则、消息通知与自动值守状态',
    keywords: '怎么开始 新手 小白 向导 教程 开店 第一步 引导',
  },
  '/dashboard': {
    displayLabel: '概览',
    displayHint: '净收入、近期订单、待处理事项与账号货源状态',
    keywords: '看店 首页 今日 赚了多少 收入 净赚 利润 待办 概览 总览 报表',
  },
  '/orders': {
    displayLabel: '订单',
    displayHint: '全渠道订单列表、安全补发、收货提醒与售后证据包',
    keywords:
      '订单 收钱 待发货 补发 手动发货 催收货 提醒收货 到账 退款 售后 白嫖 维权 纠纷 证据包',
  },
  '/chat': {
    displayLabel: '客服会话',
    displayHint: '实时买家私信、语音转文字与订单侧栏',
    keywords: '消息 聊天 买家 客服 会话 私信 沟通 回复 语音 已读',
  },
  '/rules': {
    displayLabel: '自动回复与 AI 客服',
    displayHint: '关键词自动回复规则、AI 客服与议价底线',
    keywords:
      '自动回复 秒回 智能秒回 24小时 智能客服 AI客服 砍价 议价 防砍价 在吗 有货吗 关键词 话术',
  },
  '/items': {
    displayLabel: '商品管理 · 在售商品',
    displayHint: '在售商品列表、绑定发货规则、改价与上下架',
    keywords:
      '我的宝贝 商品 在售 卖什么 改价 上架 下架 绑发货 未绑定 怎么绑定',
  },
  '/items?tab=exposure': {
    displayLabel: '商品管理 · 曝光擦亮',
    displayHint: '每日定时自动擦亮时段、流量诊断与翻新重发',
    keywords: '擦亮 曝光 免费蹭曝光 流量 僵尸 翻新 重发',
  },
  '/publish': {
    displayLabel: '商品管理 · 发布商品',
    displayHint: '发布新商品、AI 标题润色、违禁词检测与同行价格参考',
    keywords: '发宝贝 发新宝贝 上新 发布 写文案 AI文案 违禁词 敏感词 比价 同行',
  },
  '/cards': {
    displayLabel: '商品管理 · 商品模板',
    displayHint: '常用商品模板库，支持一键克隆上架',
    keywords: '模板 宝贝模板 商品卡片 预发 一键重发 克隆 铺货 常用宝贝',
  },
  '/delivery/rules': {
    displayLabel: '自动发货 · 发货规则',
    displayHint: '配置固定内容、一单一码卡密或上游货源自动代发规则',
    keywords:
      '怎么发货 自动发货 发货 设置发货 拍下发什么 网盘 链接 教程 固定密码 话术 多规格 周卡 月卡',
  },
  '/delivery/stock': {
    displayLabel: '自动发货 · 卡密库存',
    displayHint: '批量粘贴导入卡密、重复预检与核销记录',
    keywords: '卡密 激活码 兑换码 存卡密 导入卡密 加库存 补货 一单一码 cdk key',
  },
  '/delivery/suppliers': {
    displayLabel: '自动发货 · 自动货源',
    displayHint: '上游供货商 API 接入、商品目录与余额监控',
    keywords: '货源 代发 自动进货 免囤货 上游 供应商 prodseller api 余额',
  },
  '/delivery/watchdog': {
    displayLabel: '自动发货 · 缺货保护',
    displayHint: '上游断货与成本倒挂巡检，缺货自动调价保护',
    keywords: '缺货 断货 涨价 倒挂 亏本 保护 改价 防误拍 巡检 监控 watchdog',
  },
  '/hub': {
    displayLabel: '多渠道发卡',
    displayHint: 'SellAuth / Digiseller 渠道接入、自助提卡码与利润试算',
    keywords:
      '多渠道 全渠道 中枢 海外 SellAuth Digiseller GGSel 提卡 自助提卡 兑换码 算利润 利润计算器',
  },
  '/accounts': {
    displayLabel: '账号与设置 · 闲鱼账号',
    displayHint: '扫码连接账号、状态检测、远程重登与历史商品导入',
    keywords:
      '绑号 绑定 闲鱼号 账号 扫码 登录 掉线 离线 失效 重登 恢复 保活 cookie 导入历史',
  },
  '/settings': {
    displayLabel: '账号与设置 · 系统设置',
    displayHint: '交易与自动评价、消息通知、AI 客服与安全设置',
    keywords:
      '设置 系统设置 提醒 手机提醒 微信提醒 通知 QQ邮箱 Bark 企微 钉钉 飞书 好评 催收 密码 安全 AI配置',
  },
}

const QUICK_SEARCH_CHIPS = [
  '订单',
  '自动发货',
  '卡密库存',
  '扫码绑号',
  '自动回复',
  '曝光擦亮',
  '消息通知',
]

export function CommandPalette({
  open,
  onOpenChange,
  navTargets,
  onOpenQrLogin,
}: CommandPaletteProps) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const { reopenOnboarding } = useOnboarding()
  const [query, setQuery] = React.useState('')
  const [activeIndex, setActiveIndex] = React.useState(0)
  const [runningId, setRunningId] = React.useState<string | null>(null)
  const inputRef = React.useRef<HTMLInputElement | null>(null)

  // Global Cmd+K / Ctrl+K listener
  React.useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault()
        onOpenChange(!open)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, onOpenChange])

  React.useEffect(() => {
    if (open) {
      setQuery('')
      setActiveIndex(0)
      window.setTimeout(() => inputRef.current?.focus(), 20)
    }
  }, [open])

  const items = React.useMemo<PaletteItem[]>(() => {
    const actions: PaletteItem[] = [
      {
        id: 'act-qr',
        kind: 'action',
        label: '扫码添加或恢复闲鱼账号',
        description: '打开闲鱼登录二维码，绑定新账号或恢复离线账号',
        group: '快捷操作',
        icon: QrCode,
        keywords: 'qr 扫码 登录 绑号 绑定 账号 闲鱼号 掉线 失效 重登 恢复 relogin',
        run: () => {
          onOpenChange(false)
          if (onOpenQrLogin) {
            onOpenQrLogin()
          } else {
            navigate('/accounts')
          }
        },
      },
      {
        id: 'act-polish',
        kind: 'action',
        label: '擦亮全部在售商品',
        description: '立即擦亮今日尚未擦亮的在售商品，提升搜索曝光',
        group: '快捷操作',
        icon: Sparkles,
        keywords: 'polish 擦亮 曝光 增长 商品 宝贝 流量 排名',
        run: async () => {
          const res = await apiClient.polishExposureBatch({})
          void qc.invalidateQueries({ queryKey: ['exposure-insights'] })
          void qc.invalidateQueries({ queryKey: ['items'] })
          if (res.polished > 0 && res.failed === 0) {
            toast.success(`批量擦亮完成：已擦亮 ${res.polished} 件商品`)
          } else if (res.polished > 0) {
            toast.warning(`批量擦亮完成：成功 ${res.polished} 件，失败 ${res.failed} 件`)
          } else {
            toast.info('今日在售商品均已擦亮')
          }
        },
      },
      {
        id: 'act-sync',
        kind: 'action',
        label: '同步闲鱼最新数据',
        description: '拉取全部在线账号的最新订单、商品与会话消息',
        group: '快捷操作',
        icon: RefreshCw,
        keywords: 'sync 刷新闲鱼 立即同步 订单 消息 宝贝 刷新 拉取',
        run: async () => {
          const res = await apiClient.touchSync()
          const count = res.triggered?.length ?? 0
          toast.success(count > 0 ? `已同步 ${count} 个在线账号` : '已触发数据同步')
          void qc.invalidateQueries({ queryKey: ['dashboard'] })
          void qc.invalidateQueries({ queryKey: ['orders'] })
          void qc.invalidateQueries({ queryKey: ['accounts'] })
        },
      },
      {
        id: 'act-keepalive',
        kind: 'action',
        label: '检测账号状态并自动续期',
        description: '检测所有已启用闲鱼账号在线状态并延长凭证有效期',
        group: '快捷操作',
        icon: HeartPulse,
        keywords: 'keepalive 保活 续期 cookie 掉线 离线 检测 在线状态 恢复',
        run: async () => {
          const accounts = await apiClient.listAccounts()
          const enabled = accounts.filter((a) => a.enabled)
          if (enabled.length === 0) {
            toast.info('暂无已启用的闲鱼账号，请先扫码添加')
            return
          }
          let okCount = 0
          let failCount = 0
          for (const acc of enabled) {
            try {
              const res = await apiClient.keepaliveAccount(acc.id)
              if (res.keepalive?.success) okCount += 1
              else failCount += 1
            } catch {
              failCount += 1
            }
          }
          void qc.invalidateQueries({ queryKey: ['accounts'] })
          void qc.invalidateQueries({ queryKey: ['dashboard'] })
          if (failCount === 0) {
            toast.success(`全部 ${okCount} 个账号在线正常，已自动续期`)
          } else {
            toast.warning(`检测完成：${okCount} 个正常，${failCount} 个需扫码恢复`)
          }
        },
      },
      {
        id: 'act-test-notify',
        kind: 'action',
        label: '发送测试消息通知',
        description: '向已启用的邮箱 / Bark / 企微等通知渠道发送测试消息',
        group: '快捷操作',
        icon: Bell,
        keywords: 'notify alert 手机提醒 通知 告警 推送 微信 邮箱 bark webhook 测试',
        run: async () => {
          const res = await apiClient.testNotify('【xyhub】测试通知：消息通知通道工作正常。')
          if (res.ok) toast.success(res.detail || '测试通知已发送')
          else toast.error(res.detail || '测试通知发送失败，请检查通知配置')
          void qc.invalidateQueries({ queryKey: ['notification-logs'] })
        },
      },
      {
        id: 'act-reopen-onboarding',
        kind: 'action',
        label: '打开开店配置向导',
        description: '查看账号连接、自动发货规则、消息通知与自动值守进度',
        group: '快捷操作',
        icon: ListChecks,
        keywords: '新手 4步 开店 向导 引导 重新打开 教程 quickstart onboarding 开店向导',
        run: () => {
          onOpenChange(false)
          reopenOnboarding()
        },
      },
      {
        id: 'act-cookiecloud-pull',
        kind: 'action',
        label: '从 CookieCloud 同步凭证',
        description: '拉取 CookieCloud 加密凭证并更新闲鱼账号会话',
        group: '快捷操作',
        icon: Cloud,
        keywords: 'cookiecloud cookie 同步 滑块 x5sec 风控 免扫码 进阶',
        run: async () => {
          const res = await apiClient.pullCookieCloud({})
          void qc.invalidateQueries({ queryKey: ['accounts'] })
          void qc.invalidateQueries({ queryKey: ['dashboard'] })
          if (res.success) {
            toast.success(
              res.message ||
                `已同步 ${res.nickname || res.account_id}（合并 ${res.cookies_merged} 条 Cookie）`
            )
          } else {
            toast.warning(res.message || '未拉取到有效闲鱼 Cookie')
          }
        },
      },
    ]

    const seenRoutes = new Set<string>()
    const navItems: PaletteItem[] = []
    for (const nav of navTargets) {
      if (seenRoutes.has(nav.to)) continue
      seenRoutes.add(nav.to)
      const meta = ROUTE_SEARCH_METADATA[nav.to]
      const displayLabel = meta?.displayLabel || nav.label
      const displayDesc = meta?.displayHint || nav.hint || nav.to
      navItems.push({
        id: `nav-${nav.to}`,
        kind: 'nav',
        label: displayLabel,
        description: displayDesc,
        group: `页面 · ${nav.group}`,
        icon: nav.icon,
        keywords: `${nav.label} ${displayLabel} ${nav.hint || ''} ${displayDesc} ${nav.to} ${nav.group} ${nav.keywords || ''} ${meta?.keywords || ''}`,
        run: () => {
          onOpenChange(false)
          navigate(nav.to)
        },
      })
    }

    return [...actions, ...navItems]
  }, [navTargets, navigate, onOpenChange, onOpenQrLogin, qc, reopenOnboarding])

  const filtered = React.useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return items
    const tokens = q.split(/\s+/).filter(Boolean)
    return items.filter((item) => {
      const haystack = `${item.label} ${item.description} ${item.keywords}`.toLowerCase()
      return tokens.every((tok) => haystack.includes(tok))
    })
  }, [items, query])

  React.useEffect(() => {
    setActiveIndex(0)
  }, [query])

  const executeItem = React.useCallback(
    async (item: PaletteItem) => {
      if (runningId) return
      if (item.kind === 'nav') {
        void item.run()
        return
      }
      setRunningId(item.id)
      try {
        await item.run()
        onOpenChange(false)
      } catch (err) {
        toast.error(errorMessage(err, `执行「${item.label}」失败`))
      } finally {
        setRunningId(null)
      }
    },
    [onOpenChange, runningId]
  )

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActiveIndex((prev) => (filtered.length === 0 ? 0 : (prev + 1) % filtered.length))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActiveIndex((prev) =>
        filtered.length === 0 ? 0 : (prev - 1 + filtered.length) % filtered.length
      )
    } else if (e.key === 'Enter' && filtered[activeIndex]) {
      e.preventDefault()
      void executeItem(filtered[activeIndex])
    }
  }

  const actionsGroup = filtered.filter((i) => i.kind === 'action')
  const navGroup = filtered.filter((i) => i.kind === 'nav')

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className="gap-0 overflow-hidden p-0 sm:max-w-xl"
        onKeyDown={handleKeyDown}
      >
        <DialogTitle className="sr-only">全局搜索与快捷操作</DialogTitle>
        <div className="flex items-center gap-2.5 border-b border-border py-3 pl-3.5 pr-11">
          <Search className="size-4 shrink-0 text-muted-foreground" />
          <input
            ref={inputRef}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="搜索页面或快捷操作"
            placeholder="搜索订单、商品、设置或快捷操作..."
            className="flex-1 bg-transparent text-sm outline-none placeholder:text-muted-foreground"
          />
          {query && (
            <button
              type="button"
              onClick={() => {
                setQuery('')
                inputRef.current?.focus()
              }}
              className="rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
            >
              清空
            </button>
          )}
          <kbd className="hidden shrink-0 items-center rounded border border-border bg-muted px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground sm:inline-flex">
            ESC
          </kbd>
        </div>

        {/* Quick search chips */}
        <div className="flex flex-wrap items-center gap-1.5 border-b border-border bg-muted/20 px-3.5 py-2">
          <span className="text-[11px] font-medium text-muted-foreground">常用：</span>
          {QUICK_SEARCH_CHIPS.map((chip) => {
            const selected = query.trim() === chip
            return (
              <button
                key={chip}
                type="button"
                onClick={() => {
                  setQuery(selected ? '' : chip)
                  inputRef.current?.focus()
                }}
                className={cn(
                  'h-6.5 cursor-pointer rounded-md border px-2 text-xs font-medium transition-colors',
                  selected
                    ? 'border-primary bg-primary text-primary-foreground'
                    : 'border-border bg-card text-muted-foreground hover:text-foreground'
                )}
              >
                {chip}
              </button>
            )
          })}
        </div>

        <div className="max-h-[380px] space-y-3 overflow-y-auto p-2">
          {filtered.length === 0 ? (
            <div className="space-y-1.5 py-10 text-center">
              <div className="text-sm font-medium text-foreground">
                未找到与「{query}」匹配的功能
              </div>
              <div className="text-xs text-muted-foreground">
                可尝试搜索：发货规则、卡密、绑号、自动回复、曝光擦亮、通知
              </div>
            </div>
          ) : (
            <>
              {actionsGroup.length > 0 && (
                <div className="space-y-0.5">
                  <div className="px-2 py-1 text-[11px] font-medium tracking-wide text-muted-foreground">
                    快捷操作
                  </div>
                  {actionsGroup.map((item) => {
                    const idx = filtered.indexOf(item)
                    const active = idx === activeIndex
                    const Icon = item.icon
                    const isRunning = runningId === item.id
                    return (
                      <button
                        key={item.id}
                        type="button"
                        onMouseEnter={() => setActiveIndex(idx)}
                        onClick={() => void executeItem(item)}
                        disabled={Boolean(runningId)}
                        className={cn(
                          'flex min-h-11 w-full cursor-pointer items-center gap-3 rounded-md px-2.5 py-2 text-left transition-colors',
                          active
                            ? 'bg-primary/[0.08] text-foreground dark:bg-primary/18'
                            : 'hover:bg-accent/70'
                        )}
                      >
                        <div
                          className={cn(
                            'flex size-8 shrink-0 items-center justify-center rounded-md border transition-colors',
                            active
                              ? 'border-primary/25 bg-blue-50 text-primary dark:border-blue-400/30 dark:bg-blue-500/15 dark:text-blue-300'
                              : 'border-border bg-card text-slate-600 dark:text-slate-300'
                          )}
                        >
                          {isRunning ? (
                            <Loader2 className="size-3.5 animate-spin text-primary dark:text-blue-300" />
                          ) : (
                            <Icon className="size-3.5" />
                          )}
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-xs font-medium text-foreground sm:text-[13px]">
                            {item.label}
                          </div>
                          <div className="truncate text-xs text-muted-foreground">
                            {item.description}
                          </div>
                        </div>
                        <Badge variant="secondary" className="shrink-0 text-[11px]">
                          执行
                        </Badge>
                      </button>
                    )
                  })}
                </div>
              )}

              {navGroup.length > 0 && (
                <div className="space-y-0.5">
                  <div className="px-2 py-1 text-[11px] font-medium tracking-wide text-muted-foreground">
                    页面跳转
                  </div>
                  {navGroup.map((item) => {
                    const idx = filtered.indexOf(item)
                    const active = idx === activeIndex
                    const Icon = item.icon
                    return (
                      <button
                        key={item.id}
                        type="button"
                        onMouseEnter={() => setActiveIndex(idx)}
                        onClick={() => void executeItem(item)}
                        className={cn(
                          'flex min-h-11 w-full cursor-pointer items-center gap-3 rounded-md px-2.5 py-2 text-left transition-colors',
                          active
                            ? 'bg-primary/[0.08] text-foreground dark:bg-primary/18'
                            : 'hover:bg-accent/70'
                        )}
                      >
                        <div
                          className={cn(
                            'flex size-8 shrink-0 items-center justify-center rounded-md transition-colors',
                            active
                              ? 'bg-blue-50 text-primary dark:bg-blue-500/15 dark:text-blue-300'
                              : 'bg-muted/80 text-muted-foreground'
                          )}
                        >
                          <Icon className="size-3.5 shrink-0" />
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-xs font-medium text-foreground sm:text-[13px]">
                            {item.label}
                          </div>
                          <div className="truncate text-xs text-muted-foreground">
                            {item.description}
                          </div>
                        </div>
                        <ArrowRight className="size-3.5 shrink-0 text-muted-foreground/70" />
                      </button>
                    )
                  })}
                </div>
              )}
            </>
          )}
        </div>

        <div className="flex items-center justify-between border-t border-border bg-muted/20 px-3.5 py-2 text-[11px] text-muted-foreground">
          <div className="flex items-center gap-3">
            <span className="inline-flex items-center gap-1">
              <kbd className="rounded border border-border bg-card px-1 font-mono text-[10px]">
                ↑↓
              </kbd>
              选择
            </span>
            <span className="inline-flex items-center gap-1">
              <kbd className="rounded border border-border bg-card px-1 font-mono text-[10px]">
                <CornerDownLeft className="inline size-2.5" />
              </kbd>
              确认
            </span>
          </div>
          <span>⌘K / Ctrl+K</span>
        </div>
      </DialogContent>
    </Dialog>
  )
}
