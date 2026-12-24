import * as React from 'react'
import { useMutation } from '@tanstack/react-query'
import { Check, ChevronDown, Loader2, Plus, RefreshCw, Search } from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { cn, errorMessage } from '@/lib/utils'
import type { AiModelInfo } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from '@/components/ui/popover'

const IMAGE_MODEL_RE =
  /(dall-e|gpt-image|imagen|flux|stable-diffusion|sdxl|sd3|sd-|kolors|midjourney|cogview|wanx|seedream|seededit|hunyuan|qwen-image|image)/i

function isLikelyImageModel(item: AiModelInfo): boolean {
  return IMAGE_MODEL_RE.test(item.id)
}

export interface ImageModelPickerProps {
  id: string
  model: string
  onModelChange: (val: string) => void
  baseUrl: string
  apiKey: string
  proxyUrl: string
  canFetch: boolean
}

export function ImageModelPicker({
  id,
  model,
  onModelChange,
  baseUrl,
  apiKey,
  proxyUrl,
  canFetch,
}: ImageModelPickerProps) {
  const { isLocked, runLocked } = useActionLock()
  const [models, setModels] = React.useState<AiModelInfo[]>([])
  const [modelsError, setModelsError] = React.useState<string | null>(null)
  const [dropdownOpen, setDropdownOpen] = React.useState(false)
  const [modelSearch, setModelSearch] = React.useState('')
  const [imageOnlyFilter, setImageOnlyFilter] = React.useState(true)
  const searchInputRef = React.useRef<HTMLInputElement | null>(null)

  const lockKey = `ai:models:${id}`

  const fetchModelsMutation = useMutation({
    mutationFn: () =>
      apiClient.listAiModels({
        purpose: 'image_gen',
        ai_base_url: baseUrl.trim() || undefined,
        ...(proxyUrl.trim() ? { ai_proxy_url: proxyUrl.trim() } : {}),
        ...(apiKey.trim() ? { ai_api_key: apiKey.trim() } : {}),
      }),
    onSuccess: (res) => {
      if (res.ok) {
        const list = res.models ?? []
        setModels(list)
        setModelsError(null)
        if (list.length > 0) {
          toast.success(`已获取 ${list.length} 个可用模型（${res.latency_ms ?? 0}ms）`)
          setDropdownOpen(true)
        } else {
          toast.info(res.message || '接口返回的模型列表为空，可手动输入模型名称')
        }
      } else {
        const msg = res.message || '获取模型列表失败'
        setModelsError(msg)
        toast.error(msg)
      }
    },
    onError: (err) => {
      const msg = errorMessage(err, '获取模型列表失败')
      setModelsError(msg)
      toast.error(msg)
    },
  })

  const handleFetchModels = () => {
    if (fetchModelsMutation.isPending || isLocked(lockKey) || !canFetch) return
    void runLocked(lockKey, () => fetchModelsMutation.mutateAsync())
  }

  React.useEffect(() => {
    if (dropdownOpen) {
      window.setTimeout(() => searchInputRef.current?.focus(), 20)
    }
  }, [dropdownOpen])

  const imageModelsCount = React.useMemo(
    () => models.filter(isLikelyImageModel).length,
    [models]
  )
  const hasImageFilterSplit = imageModelsCount > 0 && imageModelsCount < models.length

  const filteredModels = React.useMemo(() => {
    const kw = modelSearch.trim().toLowerCase()
    const pool =
      !kw && imageOnlyFilter && imageModelsCount > 0
        ? models.filter(isLikelyImageModel)
        : models
    if (!kw) return pool
    return pool.filter(
      (m) =>
        m.id.toLowerCase().includes(kw) ||
        (m.display_name || '').toLowerCase().includes(kw) ||
        (m.owned_by || '').toLowerCase().includes(kw) ||
        (m.description || '').toLowerCase().includes(kw)
    )
  }, [models, modelSearch, imageOnlyFilter, imageModelsCount])

  const trimmedSearch = modelSearch.trim()
  const exactSearchMatch = React.useMemo(
    () => Boolean(trimmedSearch && models.some((m) => m.id === trimmedSearch)),
    [models, trimmedSearch]
  )

  const handleSelectModel = (val: string) => {
    onModelChange(val)
    setDropdownOpen(false)
    setModelSearch('')
  }

  return (
    <div className="space-y-1.5 min-w-0">
      <div className="flex items-center gap-1.5 min-w-0">
        <Popover open={dropdownOpen} onOpenChange={setDropdownOpen}>
          <PopoverAnchor asChild>
            <div className="relative min-w-0 flex-1">
              <Input
                id={id}
                type="text"
                className="h-9 w-full pr-8 font-mono text-xs text-left"
                placeholder="例如 dall-e-3 或 black-forest-labs/FLUX.1-schnell"
                value={model}
                onChange={(e) => onModelChange(e.target.value)}
              />
              <PopoverTrigger asChild>
                <button
                  type="button"
                  aria-label="展开生图模型列表"
                  className="absolute inset-y-0 right-0 flex items-center px-2.5 text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  <ChevronDown
                    className={cn(
                      'size-3.5 transition-transform',
                      dropdownOpen && 'rotate-180'
                    )}
                  />
                </button>
              </PopoverTrigger>
            </div>
          </PopoverAnchor>

          <PopoverContent
            align="start"
            sideOffset={6}
            className="w-[var(--radix-popover-trigger-width)] min-w-[260px] max-w-[92vw] p-0 overflow-hidden"
            onOpenAutoFocus={(e) => e.preventDefault()}
          >
            <div className="flex items-center gap-2 border-b border-border px-2.5 py-2">
              <Search className="size-3.5 shrink-0 text-muted-foreground" />
              <input
                ref={searchInputRef}
                type="text"
                aria-label="搜索生图模型名称"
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

            {hasImageFilterSplit && !trimmedSearch && (
              <div className="flex items-center justify-between gap-2 border-b border-border bg-muted/30 px-2.5 py-1.5 text-[11px]">
                <span className="text-muted-foreground">
                  {imageOnlyFilter
                    ? `生图模型 (${imageModelsCount})`
                    : `全部模型 (${models.length})`}
                </span>
                <div className="inline-flex rounded border border-border bg-background p-0.5">
                  <button
                    type="button"
                    onClick={() => setImageOnlyFilter(true)}
                    className={cn(
                      'rounded-xs px-1.5 py-0.5 text-[10px] font-medium cursor-pointer transition-colors',
                      imageOnlyFilter
                        ? 'bg-primary text-primary-foreground'
                        : 'text-muted-foreground hover:text-foreground'
                    )}
                  >
                    生图 ({imageModelsCount})
                  </button>
                  <button
                    type="button"
                    onClick={() => setImageOnlyFilter(false)}
                    className={cn(
                      'rounded-xs px-1.5 py-0.5 text-[10px] font-medium cursor-pointer transition-colors',
                      !imageOnlyFilter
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
                  {canFetch && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-8 text-xs"
                      disabled={fetchModelsMutation.isPending || isLocked(lockKey)}
                      onClick={handleFetchModels}
                    >
                      {fetchModelsMutation.isPending || isLocked(lockKey) ? (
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

        <Button
          type="button"
          variant="outline"
          size="sm"
          className="h-9 shrink-0 px-3 text-xs"
          disabled={fetchModelsMutation.isPending || isLocked(lockKey) || !canFetch}
          title={
            canFetch
              ? '拉取当前生图接口支持的模型列表'
              : '请先填写生图接口地址与密钥，或先配置上方文本 AI'
          }
          onClick={handleFetchModels}
        >
          {fetchModelsMutation.isPending || isLocked(lockKey) ? (
            <Loader2 className="size-3.5 animate-spin" />
          ) : (
            <RefreshCw className="size-3.5" />
          )}
          获取模型
        </Button>
      </div>

      {modelsError && (
        <p className="text-[11px] text-destructive leading-snug break-words">
          获取模型失败：{modelsError}
        </p>
      )}
    </div>
  )
}
