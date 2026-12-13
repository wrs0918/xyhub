import * as React from 'react'
import { useMutation } from '@tanstack/react-query'
import {
  AlertCircle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Eye,
  EyeOff,
  Loader2,
  Plus,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type { AiModelInfo, AiTestResponse } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'

export const AI_PROVIDER_PRESETS = [
  {
    id: 'deepseek',
    label: 'DeepSeek',
    baseUrl: 'https://api.deepseek.com/v1',
  },
  {
    id: 'siliconflow',
    label: 'SiliconFlow 硅基流动',
    baseUrl: 'https://api.siliconflow.cn/v1',
  },
  {
    id: 'google',
    label: 'Google Gemini',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
  },
  {
    id: 'openai',
    label: 'OpenAI',
    baseUrl: 'https://api.openai.com/v1',
  },
  {
    id: 'openrouter',
    label: 'OpenRouter',
    baseUrl: 'https://openrouter.ai/api/v1',
  },
] as const

const NON_CHAT_MODEL_RE =
  /(^|[-_/])(embedding|embed|tts|whisper|dall-e|imagen|veo|moderation|rerank|babbage|davinci|aqa|realtime|transcribe|audio|speech|sora|flux|stable-diffusion|sdxl|midjourney)([-_/0-9]|$)/i

function isLikelyChatModel(item: AiModelInfo): boolean {
  return !NON_CHAT_MODEL_RE.test(item.id)
}

export interface AiConfigPanelProps {
  idPrefix: string
  compact?: boolean
  baseUrl: string
  onBaseUrlChange: (val: string) => void
  model: string
  onModelChange: (val: string) => void
  apiKey: string
  onApiKeyChange: (val: string) => void
  apiKeySet: boolean
  proxyUrl: string
  onProxyUrlChange: (val: string) => void
  onSave: () => void
  saving?: boolean
  saveLabel?: string
  onClearApiKey: () => void
  clearingApiKey?: boolean
}

export function AiConfigPanel({
  idPrefix,
  compact = false,
  baseUrl,
  onBaseUrlChange,
  model,
  onModelChange,
  apiKey,
  onApiKeyChange,
  apiKeySet,
  proxyUrl,
  onProxyUrlChange,
  onSave,
  saving = false,
  saveLabel = '保存 AI 配置',
  onClearApiKey,
  clearingApiKey = false,
}: AiConfigPanelProps) {
  const { isLocked, runLocked } = useActionLock()
  const [showKey, setShowKey] = React.useState(false)
  const [testResult, setTestResult] = React.useState<AiTestResponse | null>(null)
  const [models, setModels] = React.useState<AiModelInfo[]>([])
  const [modelsMeta, setModelsMeta] = React.useState<{
    latencyMs?: number
    error?: string
    fetchedBaseUrl?: string
  } | null>(null)
  const [dropdownOpen, setDropdownOpen] = React.useState(false)
  const [modelSearch, setModelSearch] = React.useState('')
  const [chatOnlyFilter, setChatOnlyFilter] = React.useState(true)
  const [manualInputMode, setManualInputMode] = React.useState(false)
  const [proxyExpanded, setProxyExpanded] = React.useState(() => Boolean(proxyUrl.trim()))

  const searchInputRef = React.useRef<HTMLInputElement | null>(null)
  const autoFetchedRef = React.useRef(false)

  React.useEffect(() => {
    if (proxyUrl.trim()) {
      setProxyExpanded(true)
    }
  }, [proxyUrl])

  const fetchModelsMutation = useMutation({
    mutationFn: (opts?: { silent?: boolean }) =>
      apiClient
        .listAiModels({
          ai_base_url: baseUrl.trim() || undefined,
          ai_proxy_url: proxyUrl.trim(),
          ...(apiKey.trim() ? { ai_api_key: apiKey.trim() } : {}),
        })
        .then((res) => ({ res, silent: Boolean(opts?.silent) })),
    onSuccess: ({ res, silent }) => {
      if (res.ok) {
        const list = res.models ?? []
        setModels(list)
        setModelsMeta({
          latencyMs: res.latency_ms,
          fetchedBaseUrl: res.base_url || baseUrl.trim(),
        })
        setManualInputMode(false)
        if (!silent) {
          if (list.length > 0) {
            toast.success(`已获取 ${list.length} 个可用模型（${res.latency_ms ?? 0}ms）`)
            setDropdownOpen(true)
          } else {
            toast.info(res.message || '接口返回的模型列表为空，可切换为手动输入')
          }
        }
      } else {
        setModelsMeta({
          latencyMs: res.latency_ms,
          error: res.message || '获取模型列表失败',
        })
        if (!silent) {
          toast.error(res.message || '获取模型列表失败')
        }
      }
    },
    onError: (err, vars) => {
      const msg = errorMessage(err, '获取模型列表失败')
      setModelsMeta({ error: msg })
      if (!vars?.silent) {
        toast.error(msg)
      }
    },
  })

  const testMutation = useMutation({
    mutationFn: () =>
      apiClient.testAiConnection({
        ai_base_url: baseUrl.trim() || undefined,
        ai_model: model.trim() || undefined,
        ai_proxy_url: proxyUrl.trim(),
        ...(apiKey.trim() ? { ai_api_key: apiKey.trim() } : {}),
      }),
    onSuccess: (res) => {
      setTestResult(res)
      if (res.ok) {
        toast.success(`AI 连接测试通过（${res.latency_ms ?? 0}ms）`)
      } else {
        toast.error(res.message || 'AI 连接测试未通过')
      }
    },
    onError: (err) => {
      const msg = errorMessage(err, 'AI 连接测试未通过')
      setTestResult({ ok: false, message: msg })
      toast.error(msg)
    },
  })

  const modelsLockKey = `ai:models:${idPrefix}`
  const testLockKey = `ai:test:${idPrefix}`
  const saveLockKey = `ai:save:${idPrefix}`
  const clearLockKey = `ai:clear:${idPrefix}`

  const handleFetchModels = (silent = false) => {
    if (fetchModelsMutation.isPending || isLocked(modelsLockKey)) return
    void runLocked(modelsLockKey, () => fetchModelsMutation.mutateAsync({ silent }))
  }

  const handleTestConnection = () => {
    if (testMutation.isPending || isLocked(testLockKey)) return
    void runLocked(testLockKey, () => testMutation.mutateAsync())
  }

  React.useEffect(() => {
    if (autoFetchedRef.current) return
    if (!apiKeySet || !baseUrl.trim()) return
    autoFetchedRef.current = true
    handleFetchModels(true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [apiKeySet, baseUrl])

  React.useEffect(() => {
    if (dropdownOpen) {
      window.setTimeout(() => searchInputRef.current?.focus(), 20)
    }
  }, [dropdownOpen])

  const chatModelsCount = React.useMemo(
    () => models.filter(isLikelyChatModel).length,
    [models]
  )
  const hasNonChatModels = models.length > 0 && chatModelsCount > 0 && chatModelsCount < models.length

  const filteredModels = React.useMemo(() => {
    const kw = modelSearch.trim().toLowerCase()
    const pool =
      !kw && chatOnlyFilter && hasNonChatModels
        ? models.filter(isLikelyChatModel)
        : models
    if (!kw) return pool
    return pool.filter(
      (m) =>
        m.id.toLowerCase().includes(kw) ||
        (m.display_name || '').toLowerCase().includes(kw) ||
        (m.owned_by || '').toLowerCase().includes(kw) ||
        (m.description || '').toLowerCase().includes(kw)
    )
  }, [models, modelSearch, chatOnlyFilter, hasNonChatModels])

  const selectedModelMeta = React.useMemo(
    () => models.find((m) => m.id === model.trim()) ?? null,
    [models, model]
  )

  const canFetchModels = Boolean(baseUrl.trim() && (apiKey.trim() || apiKeySet))
  const inputH = compact ? 'h-8 text-xs bg-background' : 'h-9 text-sm bg-background'
  const labelCls = 'text-xs font-medium text-foreground'

  const invalidateFetchedModels = (nextUrl?: string) => {
    setTestResult(null)
    if (
      models.length > 0 &&
      (!nextUrl || !modelsMeta?.fetchedBaseUrl || modelsMeta.fetchedBaseUrl !== nextUrl.trim())
    ) {
      setModels([])
      setModelsMeta(null)
    } else if (modelsMeta?.error) {
      setModelsMeta(null)
    }
  }

  const handleSelectModel = (id: string) => {
    onModelChange(id)
    setTestResult(null)
    setDropdownOpen(false)
    setModelSearch('')
  }

  const trimmedSearch = modelSearch.trim()
  const exactSearchMatch =
    trimmedSearch !== '' &&
    models.some((m) => m.id.toLowerCase() === trimmedSearch.toLowerCase())

  const showProxyField = compact || proxyExpanded

  return (
    <div className={cn('min-w-0', compact ? 'space-y-3.5' : 'space-y-4')}>
      {/* 1. Provider Base URL Presets */}
      <div className="space-y-1.5 min-w-0">
        <div className="text-xs font-medium text-foreground">服务商预设</div>
        <div className="flex flex-wrap gap-1.5">
          {AI_PROVIDER_PRESETS.map((preset) => {
            const active = baseUrl.trim().replace(/\/+$/, '') === preset.baseUrl
            return (
              <Button
                key={preset.id}
                type="button"
                size="sm"
                variant={active ? 'default' : 'outline'}
                className={compact ? 'h-7 px-2.5 text-[11px]' : 'h-8 px-3 text-xs'}
                onClick={() => {
                  onBaseUrlChange(preset.baseUrl)
                  invalidateFetchedModels(preset.baseUrl)
                }}
              >
                {preset.label}
              </Button>
            )
          })}
        </div>
      </div>

      {/* 2. Base URL & API Key */}
      <div className={cn('grid sm:grid-cols-2 min-w-0', compact ? 'gap-3' : 'gap-4')}>
        <div className="space-y-1.5 min-w-0">
          <Label htmlFor={`${idPrefix}-url`} className={labelCls}>
            接口地址 (Base URL)
          </Label>
          <Input
            id={`${idPrefix}-url`}
            className={cn('font-mono text-xs', inputH)}
            placeholder="https://api.deepseek.com/v1"
            value={baseUrl}
            onChange={(e) => {
              const next = e.target.value
              onBaseUrlChange(next)
              invalidateFetchedModels(next)
            }}
          />
        </div>

        <div className="space-y-1.5 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <Label htmlFor={`${idPrefix}-key`} className={labelCls}>
              API 密钥 (API Key)
            </Label>
            <div className="flex items-center gap-2">
              <span className="inline-flex items-center gap-1.5 text-[11px] text-muted-foreground">
                <span
                  className={cn(
                    'size-1.5 rounded-full',
                    apiKeySet ? 'bg-emerald-500' : 'bg-muted-foreground/35'
                  )}
                />
                {apiKeySet ? '已保存' : '未保存'}
              </span>
              {apiKeySet && (
                <button
                  type="button"
                  disabled={clearingApiKey || isLocked(clearLockKey)}
                  onClick={() => {
                    if (clearingApiKey || isLocked(clearLockKey)) return
                    void runLocked(clearLockKey, async () => {
                      setModels([])
                      setModelsMeta(null)
                      setTestResult(null)
                      await Promise.resolve(onClearApiKey())
                    })
                  }}
                  className="inline-flex items-center gap-1 text-[11px] text-destructive hover:underline cursor-pointer disabled:opacity-50"
                >
                  {clearingApiKey || isLocked(clearLockKey) ? (
                    <Loader2 className="size-3 animate-spin" />
                  ) : (
                    <Trash2 className="size-3" />
                  )}
                  清除
                </button>
              )}
            </div>
          </div>
          <div className="flex items-center gap-1.5 min-w-0">
            <Input
              id={`${idPrefix}-key`}
              type={showKey ? 'text' : 'password'}
              autoComplete="off"
              className={cn('min-w-0 flex-1 font-mono text-xs', inputH)}
              placeholder={
                apiKeySet
                  ? '•••••••• 留空沿用现有密钥，输入则覆盖'
                  : 'sk-... 或 AIza...'
              }
              value={apiKey}
              onChange={(e) => {
                onApiKeyChange(e.target.value)
                invalidateFetchedModels()
              }}
            />
            <Button
              type="button"
              variant="outline"
              size={compact ? 'icon-sm' : 'icon'}
              className={cn('shrink-0', compact ? 'size-8 bg-background' : 'size-9')}
              title={showKey ? '隐藏密钥' : '显示密钥'}
              aria-label={showKey ? '隐藏 AI 密钥' : '显示 AI 密钥'}
              onClick={() => setShowKey((v) => !v)}
            >
              {showKey ? (
                <EyeOff className="size-3.5" />
              ) : (
                <Eye className="size-3.5" />
              )}
            </Button>
          </div>
        </div>
      </div>

      {/* 3. Model Selector & Optional Proxy URL */}
      <div
        className={cn(
          'grid min-w-0',
          showProxyField ? 'sm:grid-cols-2' : 'grid-cols-1',
          compact ? 'gap-3' : 'gap-4'
        )}
      >
        <div className="space-y-1.5 min-w-0">
          <div className="flex items-center justify-between gap-2">
            <Label htmlFor={`${idPrefix}-model`} className={labelCls}>
              对话模型 (Model)
            </Label>
            <div className="flex items-center gap-2">
              {models.length > 0 && (
                <span className="text-[11px] text-muted-foreground tabular-nums">
                  {models.length} 个可用
                </span>
              )}
              <button
                type="button"
                onClick={() => {
                  setManualInputMode((v) => !v)
                  setDropdownOpen(false)
                }}
                className="text-[11px] text-muted-foreground hover:text-foreground underline-offset-2 hover:underline cursor-pointer"
              >
                {manualInputMode ? '从列表选择' : '手动输入'}
              </button>
            </div>
          </div>

          <div className="flex items-center gap-1.5 min-w-0">
            {manualInputMode ? (
              <Input
                id={`${idPrefix}-model`}
                className={cn('min-w-0 flex-1 font-mono text-xs', inputH)}
                placeholder="例如 deepseek-chat"
                value={model}
                onChange={(e) => {
                  onModelChange(e.target.value)
                  setTestResult(null)
                }}
              />
            ) : (
              <Popover open={dropdownOpen} onOpenChange={setDropdownOpen}>
                <PopoverTrigger asChild>
                  <button
                    id={`${idPrefix}-model`}
                    type="button"
                    onClick={(e) => {
                      if (
                        !dropdownOpen &&
                        models.length === 0 &&
                        canFetchModels &&
                        !fetchModelsMutation.isPending &&
                        !isLocked(modelsLockKey)
                      ) {
                        e.preventDefault()
                        handleFetchModels(false)
                      }
                    }}
                    className={cn(
                      'border-input focus-visible:border-ring focus-visible:ring-ring/50 flex min-w-0 flex-1 items-center justify-between gap-2 rounded-md border bg-background px-3 text-left transition-colors outline-none focus-visible:ring-[3px] cursor-pointer hover:bg-muted/30',
                      compact ? 'h-8 text-xs' : 'h-9 text-xs'
                    )}
                  >
                    <span className="min-w-0 flex-1 truncate">
                      {model.trim() ? (
                        <span className="font-mono">
                          {model.trim()}
                          {selectedModelMeta?.display_name &&
                            selectedModelMeta.display_name.toLowerCase() !==
                              model.trim().toLowerCase() && (
                              <span className="ml-1.5 font-sans text-xs text-muted-foreground">
                                ({selectedModelMeta.display_name})
                              </span>
                            )}
                        </span>
                      ) : (
                        <span className="text-muted-foreground">
                          {models.length > 0
                            ? `选择模型（共 ${models.length} 个）`
                            : '填写密钥后点击右侧获取模型列表'}
                        </span>
                      )}
                    </span>
                    <ChevronDown
                      className={cn(
                        'size-3.5 shrink-0 text-muted-foreground transition-transform',
                        dropdownOpen && 'rotate-180'
                      )}
                    />
                  </button>
                </PopoverTrigger>

                <PopoverContent
                  align="start"
                  sideOffset={6}
                  className="w-[var(--radix-popover-trigger-width)] min-w-[260px] max-w-[92vw] p-0 overflow-hidden"
                >
                  <div className="flex items-center gap-2 border-b border-border px-2.5 py-2">
                    <Search className="size-3.5 shrink-0 text-muted-foreground" />
                    <input
                      ref={searchInputRef}
                      type="text"
                      aria-label="搜索 AI 模型名称"
                      value={modelSearch}
                      onChange={(e) => setModelSearch(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === 'Enter') {
                          e.preventDefault()
                          if (filteredModels.length > 0) {
                            handleSelectModel(filteredModels[0].id)
                          } else if (trimmedSearch) {
                            handleSelectModel(trimmedSearch)
                          }
                        }
                      }}
                      placeholder="搜索模型 ID…"
                      className="w-full bg-transparent text-xs outline-none placeholder:text-muted-foreground"
                    />
                    {modelSearch && (
                      <button
                        type="button"
                        onClick={() => setModelSearch('')}
                        className="shrink-0 text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                      >
                        清空
                      </button>
                    )}
                  </div>

                  {hasNonChatModels && !trimmedSearch && (
                    <div className="flex items-center justify-between gap-2 border-b border-border bg-muted/30 px-2.5 py-1.5 text-[11px]">
                      <span className="text-muted-foreground">
                        {chatOnlyFilter
                          ? `聊天模型 (${chatModelsCount})`
                          : `全部模型 (${models.length})`}
                      </span>
                      <div className="inline-flex rounded border border-border bg-background p-0.5">
                        <button
                          type="button"
                          onClick={() => setChatOnlyFilter(true)}
                          className={cn(
                            'rounded-xs px-1.5 py-0.5 text-[10px] font-medium cursor-pointer transition-colors',
                            chatOnlyFilter
                              ? 'bg-primary text-primary-foreground'
                              : 'text-muted-foreground hover:text-foreground'
                          )}
                        >
                          对话 ({chatModelsCount})
                        </button>
                        <button
                          type="button"
                          onClick={() => setChatOnlyFilter(false)}
                          className={cn(
                            'rounded-xs px-1.5 py-0.5 text-[10px] font-medium cursor-pointer transition-colors',
                            !chatOnlyFilter
                              ? 'bg-primary text-primary-foreground'
                              : 'text-muted-foreground hover:text-foreground'
                          )}
                        >
                          全部 ({models.length})
                        </button>
                      </div>
                    </div>
                  )}

                  <div className="max-h-64 overflow-y-auto p-1">
                    {models.length === 0 ? (
                      <div className="px-3 py-5 text-center text-xs text-muted-foreground space-y-2">
                        <div>尚未拉取模型列表</div>
                        {canFetchModels && (
                          <Button
                            type="button"
                            size="sm"
                            variant="outline"
                            className="h-8 text-xs"
                            disabled={
                              fetchModelsMutation.isPending || isLocked(modelsLockKey)
                            }
                            onClick={() => handleFetchModels(false)}
                          >
                            {fetchModelsMutation.isPending || isLocked(modelsLockKey) ? (
                              <Loader2 className="size-3 animate-spin" />
                            ) : (
                              <RefreshCw className="size-3" />
                            )}
                            获取模型列表
                          </Button>
                        )}
                      </div>
                    ) : filteredModels.length === 0 ? (
                      <div className="px-3 py-4 text-center text-xs text-muted-foreground">
                        未找到匹配「{modelSearch}」的模型
                      </div>
                    ) : (
                      filteredModels.map((item) => {
                        const isSelected = model.trim() === item.id
                        const showDisplayName =
                          item.display_name &&
                          item.display_name.toLowerCase() !== item.id.toLowerCase()
                        return (
                          <button
                            key={item.id}
                            type="button"
                            onClick={() => handleSelectModel(item.id)}
                            className={cn(
                              'flex w-full items-start gap-2 rounded px-2.5 py-2 text-left text-xs transition-colors cursor-pointer',
                              isSelected
                                ? 'bg-accent text-accent-foreground font-medium'
                                : 'hover:bg-accent/60 hover:text-accent-foreground'
                            )}
                          >
                            <Check
                              className={cn(
                                'mt-0.5 size-3.5 shrink-0',
                                isSelected ? 'opacity-100' : 'opacity-0'
                              )}
                            />
                            <div className="min-w-0 flex-1 space-y-0.5">
                              <div className="flex items-center justify-between gap-2">
                                <span className="truncate font-mono">{item.id}</span>
                                {item.owned_by && (
                                  <Badge
                                    variant="outline"
                                    className="h-4 shrink-0 px-1 text-[10px] font-normal"
                                  >
                                    {item.owned_by}
                                  </Badge>
                                )}
                              </div>
                              {showDisplayName && (
                                <div className="truncate text-[11px] text-muted-foreground">
                                  {item.display_name}
                                </div>
                              )}
                            </div>
                          </button>
                        )
                      })
                    )}

                    {trimmedSearch && !exactSearchMatch && (
                      <button
                        type="button"
                        onClick={() => handleSelectModel(trimmedSearch)}
                        className="mt-1 flex w-full items-center gap-2 rounded border border-dashed border-border px-2.5 py-2 text-left text-xs text-foreground hover:bg-muted/40 cursor-pointer"
                      >
                        <Plus className="size-3.5 shrink-0" />
                        <span className="truncate">
                          使用自定义模型：<code className="font-mono">{trimmedSearch}</code>
                        </span>
                      </button>
                    )}
                  </div>
                </PopoverContent>
              </Popover>
            )}

            <Button
              type="button"
              variant="outline"
              size="sm"
              className={cn('shrink-0', compact ? 'h-8 px-2.5 text-xs' : 'h-9 px-3 text-xs')}
              disabled={
                fetchModelsMutation.isPending ||
                isLocked(modelsLockKey) ||
                !canFetchModels
              }
              title={
                canFetchModels
                  ? '拉取当前接口支持的模型列表'
                  : '请先填写接口地址与密钥'
              }
              onClick={() => handleFetchModels(false)}
            >
              {fetchModelsMutation.isPending || isLocked(modelsLockKey) ? (
                <Loader2 className="size-3.5 animate-spin" />
              ) : (
                <RefreshCw className="size-3.5" />
              )}
              获取模型
            </Button>
          </div>

          {modelsMeta?.error && (
            <p className="text-[11px] text-destructive leading-snug break-words">
              获取模型失败：{modelsMeta.error}
            </p>
          )}
        </div>

        {showProxyField && (
          <div className="space-y-1.5 min-w-0">
            <Label htmlFor={`${idPrefix}-proxy`} className={labelCls}>
              网络代理 (Proxy URL，海外接口选填)
            </Label>
            <Input
              id={`${idPrefix}-proxy`}
              className={cn('font-mono text-xs', inputH)}
              placeholder="http://127.0.0.1:7890（直连留空）"
              value={proxyUrl}
              onChange={(e) => {
                onProxyUrlChange(e.target.value)
                setTestResult(null)
              }}
            />
            {!compact && (
              <p className="text-[11px] text-muted-foreground">
                仅 AI 模型请求经过此代理，闲鱼连接始终走本地直连网络。
              </p>
            )}
          </div>
        )}
      </div>

      {!compact && !proxyExpanded && (
        <div>
          <button
            type="button"
            onClick={() => setProxyExpanded(true)}
            className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground cursor-pointer"
          >
            <ChevronRight className="size-3.5" />
            <span>配置 HTTP / SOCKS 网络代理（访问海外模型时选填）</span>
          </button>
        </div>
      )}

      {/* Inline Test Result Banner */}
      {testResult && (
        <div
          className={cn(
            'flex items-start gap-2.5 rounded-lg border px-3.5 py-2.5 text-xs min-w-0',
            testResult.ok
              ? 'border-emerald-500/30 bg-emerald-500/[0.06] text-emerald-800 dark:text-emerald-300'
              : 'border-destructive/30 bg-destructive/[0.06] text-destructive'
          )}
        >
          {testResult.ok ? (
            <CheckCircle2 className="mt-0.5 size-4 shrink-0" />
          ) : (
            <AlertCircle className="mt-0.5 size-4 shrink-0" />
          )}
          <div className="min-w-0 flex-1 space-y-0.5">
            <div className="flex flex-wrap items-center gap-2 font-medium">
              <span>{testResult.ok ? '连接测试通过' : '连接测试未通过'}</span>
              {testResult.latency_ms != null && (
                <Badge variant="outline" className="h-4 px-1.5 font-mono text-[10px] tabular-nums">
                  {testResult.latency_ms} ms
                </Badge>
              )}
              {testResult.model && (
                <Badge variant="secondary" className="h-4 px-1.5 font-mono text-[10px]">
                  {testResult.model}
                </Badge>
              )}
            </div>
            {(testResult.reply || testResult.message) && (
              <p className="break-words text-[11px] opacity-90">
                {testResult.ok ? testResult.reply || testResult.message : testResult.message}
              </p>
            )}
          </div>
        </div>
      )}

      {/* Footer Actions */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border/60 pt-3.5">
        <span className="text-xs text-muted-foreground">
          {compact
            ? '闲鱼业务始终保持本地网络直连。'
            : '国内环境推荐使用 DeepSeek 或 SiliconFlow 直连，无需额外配置代理。'}
        </span>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            size="sm"
            className={compact ? 'h-8 px-2.5 text-xs' : 'min-h-9 px-3.5 text-xs'}
            disabled={testMutation.isPending || isLocked(testLockKey)}
            onClick={handleTestConnection}
          >
            {(testMutation.isPending || isLocked(testLockKey)) && (
              <Loader2 className="size-3.5 animate-spin" />
            )}
            测试连接
          </Button>
          <Button
            type="button"
            size="sm"
            className={compact ? 'h-8 px-3 text-xs' : 'min-h-9 px-4 text-xs font-medium'}
            disabled={saving || isLocked(saveLockKey)}
            onClick={() => {
              if (saving || isLocked(saveLockKey)) return
              void runLocked(saveLockKey, async () => {
                await Promise.resolve(onSave())
              })
            }}
          >
            {(saving || isLocked(saveLockKey)) && (
              <Loader2 className="size-3.5 animate-spin" />
            )}
            {saveLabel}
          </Button>
        </div>
      </div>
    </div>
  )
}
