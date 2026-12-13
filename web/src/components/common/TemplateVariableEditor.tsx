import * as React from 'react'
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  MessageCircle,
  Plus,
  Wand2,
} from 'lucide-react'
import {
  getSceneVars,
  lintTemplate,
  renderTemplatePreview,
  type TemplateLintIssue,
  type TemplateScene,
} from '@/lib/template-vars'
import { cn } from '@/lib/utils'
import type { DeliveryMode } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'

export interface TemplateVariableEditorProps {
  scene: TemplateScene
  deliveryMode?: DeliveryMode | string
  value: string
  onChange: (nextValue: string) => void
  label?: React.ReactNode
  description?: React.ReactNode
  placeholder?: string
  rows?: number
  id?: string
  sampleContent?: string
  productName?: string
  textareaRef?: React.Ref<HTMLTextAreaElement>
  headerExtra?: React.ReactNode
  disabled?: boolean
  showPreview?: boolean
  className?: string
}

const SCENE_CONTEXT_LABELS: Record<
  TemplateScene,
  { incomingHint: string; bubbleTag: string }
> = {
  delivery: {
    incomingHint: '买家已付款 · 会员月卡自动秒发',
    bubbleTag: '自动发货私信',
  },
  autoreply: {
    incomingHint: '买家：现在拍下怎么发货？',
    bubbleTag: '关键词自动回复',
  },
  nudge: {
    incomingHint: '已发货满设定时长 · 待买家确认收货',
    bubbleTag: '收货提醒',
  },
  rate: {
    incomingHint: '买家已确认收货 · 交易完成',
    bubbleTag: '自动回评内容',
  },
}

export function TemplateVariableEditor({
  scene,
  deliveryMode,
  value,
  onChange,
  label,
  description,
  placeholder,
  rows = 5,
  id,
  sampleContent,
  productName,
  textareaRef,
  headerExtra,
  disabled = false,
  showPreview = true,
  className,
}: TemplateVariableEditorProps): React.JSX.Element {
  const generatedId = React.useId()
  const textareaId = id ?? `tmpl-editor-${generatedId}`
  const internalRef = React.useRef<HTMLTextAreaElement | null>(null)
  const [multiQty, setMultiQty] = React.useState(false)
  const [mobilePreviewOpen, setMobilePreviewOpen] = React.useState(true)

  const setMergedRef = React.useCallback(
    (node: HTMLTextAreaElement | null) => {
      internalRef.current = node
      if (!textareaRef) return
      if (typeof textareaRef === 'function') {
        textareaRef(node)
      } else {
        ;(textareaRef as React.MutableRefObject<HTMLTextAreaElement | null>).current = node
      }
    },
    [textareaRef]
  )

  const sceneVars = React.useMemo(() => getSceneVars(scene), [scene])
  const lint = React.useMemo(
    () => lintTemplate(value, scene, deliveryMode),
    [value, scene, deliveryMode]
  )

  const previewText = React.useMemo(
    () =>
      renderTemplatePreview(value, scene, {
        multiQty: scene === 'delivery' ? multiQty : false,
        sampleContent,
        productName,
      }),
    [value, scene, multiQty, sampleContent, productName]
  )

  const insertTokenAtCursor = (token: string) => {
    if (disabled) return
    const el = internalRef.current
    const current = value ?? ''
    const start =
      el && typeof el.selectionStart === 'number' ? el.selectionStart : current.length
    const end =
      el && typeof el.selectionEnd === 'number' ? el.selectionEnd : start
    const nextValue = current.slice(0, start) + token + current.slice(end)
    const nextCursorPos = start + token.length

    onChange(nextValue)

    window.requestAnimationFrame(() => {
      const target = internalRef.current
      if (!target) return
      target.focus()
      target.setSelectionRange(nextCursorPos, nextCursorPos)
    })
  }

  const handleApplyIssueFix = (issue: TemplateLintIssue) => {
    if (issue.kind === 'missing_content') {
      const current = value ?? ''
      const sep = current.length > 0 && !current.endsWith('\n') ? '\n' : ''
      const nextValue = `${current}${sep}{{content}}`
      onChange(nextValue)
      window.requestAnimationFrame(() => {
        const target = internalRef.current
        if (!target) return
        target.focus()
        target.setSelectionRange(nextValue.length, nextValue.length)
      })
      return
    }

    if (issue.token && issue.suggestion !== undefined) {
      const nextValue = (value ?? '').replace(issue.token, issue.suggestion)
      onChange(nextValue)
      window.requestAnimationFrame(() => {
        internalRef.current?.focus()
      })
    }
  }

  const hasHardSyntaxError = lint.issues.some(
    (i) => i.kind === 'unclosed_brace' || i.kind === 'unknown_var'
  )

  const sceneMeta = SCENE_CONTEXT_LABELS[scene]

  return (
    <div className={cn('min-w-0 space-y-2.5', className)}>
      {(label || headerExtra) && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          {label ? (
            <Label htmlFor={textareaId} className="text-sm font-medium">
              {label}
            </Label>
          ) : (
            <span />
          )}
          {headerExtra}
        </div>
      )}

      {description ? (
        <div className="text-xs leading-relaxed text-muted-foreground">{description}</div>
      ) : null}

      {/* Cursor-Aware Variable Insertion Chips */}
      {sceneVars.length > 0 ? (
        <div className="space-y-1.5 rounded-lg border border-border bg-muted/25 p-2.5">
          <div className="flex flex-wrap items-center justify-between gap-1.5 text-[11px] text-muted-foreground">
            <span className="font-medium text-foreground/85">插入动态变量</span>
            <span>点击插入光标位置</span>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            {sceneVars.map((v) => {
              const isContentChip = v.token === '{{content}}'
              const alreadyPresent = value.includes(v.token)
              return (
                <button
                  key={v.token}
                  type="button"
                  disabled={disabled}
                  title={v.description ? `${v.label}：${v.description}（示例：${v.sample}）` : v.label}
                  onClick={() => insertTokenAtCursor(v.token)}
                  className={cn(
                    'inline-flex min-h-8 cursor-pointer items-center gap-1.5 rounded-md border px-2 py-1 text-xs font-medium transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50',
                    isContentChip
                      ? alreadyPresent
                        ? 'border-emerald-600/30 bg-emerald-500/10 text-emerald-800 hover:bg-emerald-500/16 dark:text-emerald-300'
                        : 'border-foreground/30 bg-card text-foreground hover:bg-accent font-medium'
                      : alreadyPresent
                        ? 'border-border bg-accent/60 text-foreground hover:bg-accent'
                        : 'border-border bg-card text-foreground hover:bg-accent'
                  )}
                >
                  {alreadyPresent ? (
                    <Check className="size-3 shrink-0 text-emerald-600 dark:text-emerald-400" />
                  ) : (
                    <Plus className="size-3 shrink-0 text-muted-foreground" />
                  )}
                  <span>{v.label}</span>
                  <code
                    translate="no"
                    className="rounded bg-muted px-1 py-0.5 font-mono text-[11px] text-muted-foreground"
                  >
                    {v.token}
                  </code>
                </button>
              )
            })}
          </div>
        </div>
      ) : (
        <div className="rounded-md border border-border bg-muted/25 px-3 py-2 text-xs text-muted-foreground">
          售前关键词回复在买家下单前触发，仅支持纯文本固定话术（不支持{' '}
          <code translate="no" className="font-mono">
            {'{{content}}'}
          </code>{' '}
          等动态订单变量）。
        </div>
      )}

      {/* Side-by-Side Editor & Real-Time Buyer IM Chat Bubble Preview */}
      <div
        className={cn(
          'grid min-w-0 gap-3',
          showPreview ? 'md:grid-cols-12' : 'grid-cols-1'
        )}
      >
        <div className={cn('min-w-0 space-y-2', showPreview && 'md:col-span-7')}>
          <Textarea
            ref={setMergedRef}
            id={textareaId}
            rows={rows}
            disabled={disabled}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            placeholder={placeholder}
            aria-invalid={hasHardSyntaxError || undefined}
            className={cn(
              'text-xs leading-relaxed sm:text-sm',
              hasHardSyntaxError && 'border-destructive focus-visible:ring-destructive/40'
            )}
          />

          {/* Live Lint Issues & 1-Click Auto-Fix Alerts */}
          {lint.issues.length > 0 && (
            <div aria-live="polite" className="space-y-1.5">
              {lint.issues.map((issue, idx) => {
                const isMissingContent = issue.kind === 'missing_content'
                const canAutoFix =
                  isMissingContent ||
                  (Boolean(issue.token) && issue.suggestion !== undefined)
                return (
                  <div
                    key={`${issue.kind}-${issue.token ?? idx}`}
                    role="alert"
                    className={cn(
                      'flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs',
                      isMissingContent
                        ? 'border-amber-600/35 bg-amber-500/10 text-amber-900 dark:text-amber-200'
                        : 'border-rose-600/35 bg-rose-500/10 text-rose-800 dark:text-rose-200'
                    )}
                  >
                    <div className="flex min-w-0 flex-1 items-start gap-1.5 font-medium">
                      <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
                      <span className="break-words">{issue.message}</span>
                    </div>
                    {canAutoFix && !disabled && (
                      <Button
                        type="button"
                        size="sm"
                        variant="secondary"
                        className="h-7 shrink-0 px-2.5 text-xs"
                        onClick={() => handleApplyIssueFix(issue)}
                      >
                        <Wand2 className="size-3" />
                        {isMissingContent
                          ? '补全 {{content}}'
                          : issue.suggestion === ''
                            ? `移除 ${issue.token}`
                            : `改为 ${issue.suggestion}`}
                      </Button>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>

        {/* Real-Time Buyer IM Chat Bubble Preview */}
        {showPreview && (
          <div className="min-w-0 md:col-span-5">
            <div className="flex h-full flex-col overflow-hidden rounded-lg border border-border bg-muted/20">
              <div className="flex flex-wrap items-center justify-between gap-1.5 border-b border-border bg-card px-3 py-2">
                <button
                  type="button"
                  onClick={() => setMobilePreviewOpen((p) => !p)}
                  aria-expanded={mobilePreviewOpen}
                  className="inline-flex cursor-pointer items-center gap-1.5 text-xs font-medium text-foreground md:pointer-events-none"
                >
                  <MessageCircle className="size-3.5 shrink-0 text-muted-foreground" />
                  <span>发送效果预览</span>
                  <span className="text-muted-foreground md:hidden">
                    {mobilePreviewOpen ? (
                      <ChevronDown className="size-3.5" />
                    ) : (
                      <ChevronRight className="size-3.5" />
                    )}
                  </span>
                </button>

                {scene === 'delivery' ? (
                  <div
                    role="group"
                    aria-label="预览件数切换"
                    className="inline-flex items-center rounded-md border border-border bg-muted/60 p-0.5 text-[11px]"
                  >
                    <button
                      type="button"
                      onClick={() => setMultiQty(false)}
                      className={cn(
                        'cursor-pointer rounded px-2 py-0.5 font-medium transition-colors',
                        !multiQty
                          ? 'bg-card text-foreground shadow-2xs'
                          : 'text-muted-foreground hover:text-foreground'
                      )}
                    >
                      单件 ×1
                    </button>
                    <button
                      type="button"
                      onClick={() => setMultiQty(true)}
                      className={cn(
                        'cursor-pointer rounded px-2 py-0.5 font-medium transition-colors',
                        multiQty
                          ? 'bg-card text-foreground shadow-2xs'
                          : 'text-muted-foreground hover:text-foreground'
                      )}
                    >
                      多件 ×2
                    </button>
                  </div>
                ) : (
                  <Badge variant="outline" className="text-[10px]">
                    {sceneMeta.bubbleTag}
                  </Badge>
                )}
              </div>

              <div
                className={cn(
                  'flex-1 space-y-2.5 p-3 text-xs',
                  !mobilePreviewOpen && 'hidden md:block'
                )}
              >
                <div className="text-center">
                  <span className="inline-block rounded-md bg-muted px-2 py-0.5 text-[11px] text-muted-foreground">
                    {sceneMeta.incomingHint}
                  </span>
                </div>

                <div className="flex flex-col items-end gap-1">
                  <div className="chat-bubble-out max-w-[94%] min-w-0 rounded-lg rounded-tr-xs bg-primary px-3 py-2 text-xs leading-relaxed text-primary-foreground whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
                    {previewText ? (
                      previewText
                    ) : (
                      <span className="opacity-70">输入话术后实时预览发送内容</span>
                    )}
                  </div>
                  <span className="text-[10px] text-muted-foreground">
                    卖家 · {sceneMeta.bubbleTag}
                  </span>
                </div>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
