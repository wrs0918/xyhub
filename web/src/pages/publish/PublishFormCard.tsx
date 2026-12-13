import { type MutableRefObject, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ChevronDown,
  ChevronRight,
  Film,
  ImagePlus,
  Loader2,
  MapPin,
  Trash2,
  Wand2,
} from 'lucide-react'
import { toast } from 'sonner'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { computeProfitFloor } from '@/lib/pricing'
import { cn, errorMessage, formatPrice, resolveMediaUrl } from '@/lib/utils'
import type {
  Account,
  ListingPublishResponse,
  DeliveryProduct,
  XianyuAddress,
  XianyuCategory,
} from '@/types/index'
import { CopyableText } from '@/components/common/CopyableText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  BEGINNER_DESC_TEMPLATE,
  DELIVERY_MODE_LABEL,
  runeLength,
} from './publishHelpers'

export interface PublishFormCardProps {
  editingCardId: number | null
  accounts: Account[]
  products: DeliveryProduct[]
  categories: XianyuCategory[]
  isPersonalSeller: boolean
  isSubmitting: boolean
  accountId: string
  onAccountIdChange: (v: string) => void
  productId: string
  onProductIdChange: (v: string) => void
  title: string
  onTitleChange: (v: string) => void
  description: string
  onDescriptionChange: (v: string) => void
  priceCny: string
  onPriceCnyChange: (v: string) => void
  quantity: string
  onQuantityChange: (v: string) => void
  categoryId: string
  onCategoryIdChange: (v: string) => void
  imagePaths: string[]
  onImagePathsChange: (updater: (prev: string[]) => string[]) => void
  videoPath: string | null
  onVideoPathChange: (v: string | null) => void
  selectedAddress: Record<string, unknown>
  onSelectedAddressChange: (v: Record<string, unknown>) => void
  extraMediaOpen: boolean
  onToggleExtraMedia: () => void
  marketKeywordRef: MutableRefObject<string>
  publishPreview: ListingPublishResponse | null
  onOpenLightbox: (index: number) => void
  onSaveDraft: () => void
  onSaveAndPublish: (dryRun: boolean) => void
}

export function PublishFormCard({
  editingCardId,
  accounts,
  products,
  categories,
  isPersonalSeller,
  isSubmitting,
  accountId,
  onAccountIdChange,
  productId,
  onProductIdChange,
  title,
  onTitleChange,
  description,
  onDescriptionChange,
  priceCny,
  onPriceCnyChange,
  quantity,
  onQuantityChange,
  categoryId,
  onCategoryIdChange,
  imagePaths,
  onImagePathsChange,
  videoPath,
  onVideoPathChange,
  selectedAddress,
  onSelectedAddressChange,
  extraMediaOpen,
  onToggleExtraMedia,
  marketKeywordRef,
  publishPreview,
  onOpenLightbox,
  onSaveDraft,
  onSaveAndPublish,
}: PublishFormCardProps) {
  const navigate = useNavigate()
  const { isLocked, runLocked } = useActionLock()

  // Local AI copy helper state
  const [aiPromptOpen, setAiPromptOpen] = useState(false)
  const [aiNotes, setAiNotes] = useState('')
  const [generatingAi, setGeneratingAi] = useState(false)

  // Local media upload state & refs
  const [uploadingMedia, setUploadingMedia] = useState(false)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const videoInputRef = useRef<HTMLInputElement | null>(null)

  // Local address POI search state
  const [addrKeyword, setAddrKeyword] = useState('')
  const [addrSearching, setAddrSearching] = useState(false)
  const [addrOptions, setAddrOptions] = useState<XianyuAddress[]>([])

  const titleRunes = runeLength(title)

  const selectedProduct = useMemo(
    () => (productId !== 'none' ? products.find((p) => String(p.id) === productId) : undefined),
    [productId, products]
  )

  const addressSummary = useMemo(() => {
    const name = String(selectedAddress.name ?? '')
    const city = String(selectedAddress.city ?? '')
    const district = String(selectedAddress.district ?? selectedAddress.area ?? '')
    return [city, district, name].filter(Boolean).join(' · ')
  }, [selectedAddress])

  const handleGenerateAiCopy = async () => {
    if (generatingAi || isLocked('publish:ai')) return
    const kw = (title || aiNotes || marketKeywordRef.current).trim()
    if (!kw) {
      setAiPromptOpen(true)
      toast.warning('请先输入商品标题草稿或卖点关键词，再点击 AI 润色标题')
      return
    }
    await runLocked('publish:ai', async () => {
      setGeneratingAi(true)
      try {
        const res = await apiClient.generateAiCopy({
          keyword: kw,
          notes: aiNotes.trim() || undefined,
          price_cny: priceCny ? Number(priceCny) : undefined,
        })
        if (res.title) onTitleChange(res.title)
        if (res.description) onDescriptionChange(res.description)
        toast.success('已生成标题与商品描述')
      } catch (err) {
        toast.error(errorMessage(err, 'AI 润色失败，可点击「套用标准模板」填入描述'))
      } finally {
        setGeneratingAi(false)
      }
    })
  }

  const handleSearchAddress = async () => {
    if (addrSearching || isLocked('publish:addr')) return
    if (!addrKeyword.trim()) return
    await runLocked('publish:addr', async () => {
      setAddrSearching(true)
      try {
        const res = await apiClient.searchAddresses(
          addrKeyword.trim(),
          accountId ? Number(accountId) : undefined
        )
        setAddrOptions(res)
        if (res.length === 0) toast.info('未找到匹配的城市或地址')
      } catch (err) {
        toast.error(errorMessage(err, '地址搜索失败'))
      } finally {
        setAddrSearching(false)
      }
    })
  }

  const handleUploadFiles = async (files: FileList | null, kind: 'image' | 'video') => {
    if (!files || files.length === 0) return
    const selectedFiles = Array.from(files)
    await runLocked('publish:upload', async () => {
      setUploadingMedia(true)
      try {
        for (const file of selectedFiles) {
          const res = await apiClient.uploadMedia(file)
          if (kind === 'video' || res.media_type === 'video') {
            onVideoPathChange(res.path || res.url)
          } else {
            onImagePathsChange((prev) => [...prev, res.path || res.url])
          }
        }
        toast.success(
          kind === 'video' ? '视频上传成功' : `已上传 ${selectedFiles.length} 张商品图片`
        )
      } catch (err) {
        toast.error(errorMessage(err, '文件上传失败'))
      } finally {
        setUploadingMedia(false)
        if (fileInputRef.current) fileInputRef.current.value = ''
        if (videoInputRef.current) videoInputRef.current.value = ''
      }
    })
  }

  return (
    <div className="lg:col-span-7 space-y-4 min-w-0">
      <div className="rounded-lg border bg-card divide-y divide-border/70">
        {/* Section 1: Account & Auto-Delivery Rule */}
        <div className="p-4 sm:p-5 space-y-3">
          {accounts.length === 0 ? (
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-dashed bg-muted/25 px-4 py-3 text-xs">
              <span className="text-muted-foreground">
                尚未绑定闲鱼账号，扫码连接后即可发布商品。
              </span>
              <Button
                type="button"
                size="sm"
                className="h-8 text-xs"
                onClick={() => navigate('/accounts')}
              >
                添加闲鱼账号
              </Button>
            </div>
          ) : (
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="min-w-0 space-y-1.5">
                <Label htmlFor="pub-account" className="text-xs font-medium">
                  发布闲鱼账号 *
                </Label>
                <Select value={accountId} onValueChange={onAccountIdChange}>
                  <SelectTrigger id="pub-account" className="h-9 text-xs">
                    <SelectValue placeholder="选择发布账号" />
                  </SelectTrigger>
                  <SelectContent>
                    {accounts.map((acc) => (
                      <SelectItem key={acc.id} value={String(acc.id)}>
                        {acc.nickname || acc.account_id}
                        {acc.ws_connected && acc.enabled ? '（在线）' : '（离线）'}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="min-w-0 space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor="pub-delivery-rule" className="text-xs font-medium">
                    自动发货规则
                  </Label>
                  <button
                    type="button"
                    onClick={() => navigate('/delivery/rules')}
                    className="text-[11px] text-muted-foreground hover:text-foreground underline-offset-4 hover:underline cursor-pointer"
                  >
                    管理规则
                  </button>
                </div>
                <Select value={productId} onValueChange={onProductIdChange}>
                  <SelectTrigger id="pub-delivery-rule" className="h-9 text-xs">
                    <SelectValue placeholder="选择发货规则" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="none">暂不绑定（手动发货）</SelectItem>
                    {products.map((p) => (
                      <SelectItem key={p.id} value={String(p.id)}>
                        {p.name}（{DELIVERY_MODE_LABEL[p.delivery_mode] ?? p.delivery_mode}）
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>
          )}
        </div>

        {/* Section 2: Title & Description */}
        <div className="p-4 sm:p-5 space-y-4">
          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <Label htmlFor="pub-title" className="text-xs font-medium">
                商品标题 *
              </Label>
              <div className="flex items-center gap-2">
                <span
                  className={cn(
                    'text-xs font-mono tabular-nums',
                    titleRunes > 30
                      ? 'text-destructive font-semibold'
                      : 'text-muted-foreground'
                  )}
                >
                  {titleRunes}/30
                </span>
                <button
                  type="button"
                  onClick={() => setAiPromptOpen((v) => !v)}
                  className="text-[11px] text-muted-foreground hover:text-foreground cursor-pointer"
                >
                  {aiPromptOpen ? '收起卖点' : '补充卖点'}
                </button>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  className="h-7 px-2.5 text-xs font-medium"
                  disabled={generatingAi || isLocked('publish:ai')}
                  onClick={() => void handleGenerateAiCopy()}
                >
                  {generatingAi ? (
                    <Loader2 className="size-3 animate-spin" />
                  ) : (
                    <Wand2 className="size-3" />
                  )}
                  {generatingAi ? '润色中…' : 'AI 润色标题'}
                </Button>
              </div>
            </div>
            <Input
              id="pub-title"
              value={title}
              onChange={(e) => onTitleChange(e.target.value)}
              placeholder="输入核心商品名与发货方式，如：PS零基础修图视频教程 24小时自动秒发"
              className="h-10 text-sm"
            />
            {aiPromptOpen && (
              <div className="flex gap-2 pt-1">
                <Input
                  aria-label="补充 AI 卖点说明"
                  value={aiNotes}
                  onChange={(e) => setAiNotes(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && void handleGenerateAiCopy()}
                  placeholder="补充商品卖点供 AI 生成标题与描述（例如：百度网盘秒发、附安装包与答疑）…"
                  className="h-8 text-xs"
                />
              </div>
            )}
          </div>

          <div className="space-y-1.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <Label htmlFor="pub-desc" className="text-xs font-medium">
                商品描述
              </Label>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-7 px-2 text-xs text-muted-foreground hover:text-foreground"
                onClick={() => {
                  onDescriptionChange(
                    description.trim()
                      ? `${description.trim()}\n\n${BEGINNER_DESC_TEMPLATE}`
                      : BEGINNER_DESC_TEMPLATE
                  )
                  toast.success('已填入标准商品描述模板')
                }}
              >
                套用标准模板
              </Button>
            </div>
            <Textarea
              id="pub-desc"
              rows={6}
              value={description}
              onChange={(e) => onDescriptionChange(e.target.value)}
              placeholder="说明交付内容、自动发货时效与虚拟商品售后须知…"
              className="text-sm leading-relaxed"
            />
          </div>
        </div>

        {/* Section 3: Images */}
        <div className="p-4 sm:p-5 space-y-2.5">
          <div className="flex items-center justify-between">
            <Label className="text-xs font-medium">商品图片（首张作为列表封面）</Label>
            <span className="text-xs text-muted-foreground tabular-nums">
              已传 {imagePaths.length} 张
            </span>
          </div>

          <input
            ref={fileInputRef}
            type="file"
            aria-label="上传商品图片"
            accept="image/*"
            multiple
            className="hidden"
            onChange={(e) => void handleUploadFiles(e.target.files, 'image')}
          />
          <input
            ref={videoInputRef}
            type="file"
            aria-label="上传商品视频"
            accept="video/mp4,video/*"
            className="hidden"
            onChange={(e) => void handleUploadFiles(e.target.files, 'video')}
          />

          <div className="grid grid-cols-3 gap-2.5 sm:grid-cols-5">
            {imagePaths.map((path, idx) => (
              <div
                key={`${path}-${idx}`}
                className="relative aspect-square overflow-hidden rounded-lg border bg-muted"
              >
                <button
                  type="button"
                  aria-label={`预览第 ${idx + 1} 张图片`}
                  className="size-full cursor-pointer"
                  onClick={() => onOpenLightbox(idx)}
                >
                  <img
                    src={resolveMediaUrl(path)}
                    alt={`商品图片 ${idx + 1}`}
                    className="size-full object-cover"
                  />
                </button>
                {idx === 0 && (
                  <span className="pointer-events-none absolute top-1.5 left-1.5 rounded bg-primary px-1.5 py-0.5 text-[10px] font-medium text-primary-foreground">
                    主图
                  </span>
                )}
                <button
                  type="button"
                  aria-label={`删除第 ${idx + 1} 张图片`}
                  onClick={() => onImagePathsChange((prev) => prev.filter((_, i) => i !== idx))}
                  className="absolute top-1.5 right-1.5 flex size-6 items-center justify-center rounded-md bg-black/70 text-white hover:bg-destructive cursor-pointer"
                >
                  <Trash2 className="size-3" />
                </button>
              </div>
            ))}

            <button
              type="button"
              disabled={uploadingMedia}
              onClick={() => fileInputRef.current?.click()}
              className="flex aspect-square min-h-20 flex-col items-center justify-center gap-1.5 rounded-lg border border-dashed bg-muted/15 text-xs text-muted-foreground hover:border-primary/45 hover:text-primary cursor-pointer transition-colors"
            >
              <ImagePlus className="size-5" />
              <span>{uploadingMedia ? '上传中…' : '上传图片'}</span>
            </button>
          </div>
        </div>

        {/* Section 4: Price & Region + Optional Fields */}
        <div className="p-4 sm:p-5 space-y-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="min-w-0 space-y-1.5">
              <Label htmlFor="pub-price" className="text-xs font-medium">
                售价 (¥) *
              </Label>
              <Input
                id="pub-price"
                type="number"
                step="0.01"
                min="0.01"
                value={priceCny}
                onChange={(e) => onPriceCnyChange(e.target.value)}
                placeholder="9.90"
                className="h-9 font-semibold tabular-nums"
              />
              {(() => {
                const cost = selectedProduct?.upstream_cost_cny
                if (!selectedProduct || !cost || cost <= 0) return null
                const floor = computeProfitFloor(cost, selectedProduct.min_profit_cny)
                const parsedPrice = Number(priceCny)
                const hasPrice =
                  priceCny.trim() !== '' && Number.isFinite(parsedPrice) && parsedPrice > 0
                const profit = hasPrice
                  ? Math.round((parsedPrice - cost) * 100) / 100
                  : null
                const belowFloor =
                  floor !== null && hasPrice && parsedPrice < floor - 1e-6
                return (
                  <p
                    className={cn(
                      'text-[11px] leading-snug tabular-nums',
                      belowFloor
                        ? 'font-medium text-amber-700 dark:text-amber-300'
                        : 'text-muted-foreground'
                    )}
                  >
                    进价 {formatPrice(cost)}
                    {floor !== null ? ` · 防亏保底价 ${formatPrice(floor)}` : ''}
                    {profit !== null ? ` · 预计每单赚 ${formatPrice(profit)}` : ''}
                    {belowFloor && '（低于防亏保底价，买家拍下会被防亏本拦截）'}
                  </p>
                )
              })()}
            </div>

            <div className="min-w-0 space-y-1.5">
              <Label
                htmlFor="pub-addr-kw"
                className="flex items-center gap-1 text-xs font-medium"
              >
                <MapPin className="size-3.5 text-muted-foreground" />
                发货城市 / 地区（选填）
              </Label>
              <div className="flex gap-1.5">
                <Input
                  id="pub-addr-kw"
                  value={addrKeyword}
                  onChange={(e) => setAddrKeyword(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && void handleSearchAddress()}
                  placeholder="如：杭州西湖 / 深圳南山"
                  className="h-9 text-xs"
                />
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-9 px-3 text-xs shrink-0"
                  disabled={addrSearching}
                  onClick={() => void handleSearchAddress()}
                >
                  {addrSearching ? '查询…' : '定位'}
                </Button>
              </div>
            </div>
          </div>

          {addressSummary && (
            <div className="flex items-center justify-between rounded-md border bg-muted/30 px-3 py-1.5 text-xs">
              <span className="text-foreground">已选地区：{addressSummary}</span>
              <button
                type="button"
                onClick={() => onSelectedAddressChange({})}
                className="text-muted-foreground hover:text-foreground cursor-pointer"
              >
                清除
              </button>
            </div>
          )}

          {addrOptions.length > 0 && (
            <div className="max-h-36 divide-y overflow-y-auto rounded-md border bg-background">
              {addrOptions.map((addr, i) => (
                <button
                  key={`${addr.adcode}-${i}`}
                  type="button"
                  onClick={() => {
                    onSelectedAddressChange(addr as unknown as Record<string, unknown>)
                    setAddrOptions([])
                  }}
                  className="flex w-full items-center justify-between px-3 py-2 text-left text-xs hover:bg-muted cursor-pointer"
                >
                  <div>
                    <div className="font-medium">{addr.name}</div>
                    <div className="text-muted-foreground">
                      {addr.prov} {addr.city} {addr.district || addr.area}
                    </div>
                  </div>
                  <span className="text-muted-foreground">选择</span>
                </button>
              ))}
            </div>
          )}

          {/* Quiet Collapsible Optional Fields */}
          <div className="rounded-md border bg-muted/15">
            <button
              type="button"
              aria-expanded={extraMediaOpen}
              onClick={onToggleExtraMedia}
              className="flex h-9 w-full items-center justify-between px-3 text-left text-xs font-medium text-muted-foreground hover:text-foreground cursor-pointer"
            >
              <span>更多选填项（库存数量 / 商品类目 / 演示视频）</span>
              {extraMediaOpen ? (
                <ChevronDown className="size-3.5" />
              ) : (
                <ChevronRight className="size-3.5" />
              )}
            </button>

            {extraMediaOpen && (
              <div className="space-y-3 border-t p-3.5">
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="pub-qty" className="text-xs">
                      库存数量
                    </Label>
                    <Input
                      id="pub-qty"
                      type="number"
                      min="1"
                      value={quantity}
                      onChange={(e) => onQuantityChange(e.target.value)}
                      className="h-9 bg-background text-xs"
                    />
                    {isPersonalSeller && (
                      <p className="text-[11px] text-muted-foreground">
                        闲鱼个人号仅支持单链接 1 件库存，上架时自动按 1 件提交。
                      </p>
                    )}
                  </div>

                  <div className="min-w-0 space-y-1.5">
                    <Label htmlFor="pub-category" className="text-xs">
                      商品类目（选填）
                    </Label>
                    <Select value={categoryId} onValueChange={onCategoryIdChange}>
                      <SelectTrigger id="pub-category" className="h-9 bg-background text-xs">
                        <SelectValue placeholder="自动匹配默认类目" />
                      </SelectTrigger>
                      <SelectContent>
                        {categories.map((cat) => (
                          <SelectItem key={cat.id} value={cat.id}>
                            {cat.group ? `${cat.group} / ` : ''}
                            {cat.name}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border bg-background px-3 py-2">
                  <div className="flex items-center gap-2 text-xs text-muted-foreground min-w-0">
                    <Film className="size-3.5 shrink-0" />
                    {videoPath ? (
                      <span className="font-mono text-foreground truncate max-w-[240px]">
                        已上传：{videoPath}
                      </span>
                    ) : (
                      <span>选填：上传 MP4 演示视频</span>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5">
                    {videoPath && (
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        className="h-7 px-2 text-xs"
                        onClick={() => onVideoPathChange(null)}
                      >
                        移除
                      </Button>
                    )}
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      className="h-7 px-2.5 text-xs"
                      disabled={uploadingMedia}
                      onClick={() => videoInputRef.current?.click()}
                    >
                      {videoPath ? '更换视频' : '上传 MP4'}
                    </Button>
                  </div>
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Footer Action Strip */}
        <div className="flex flex-wrap items-center justify-between gap-2 bg-muted/15 px-4 py-3 sm:px-5">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-9 px-3 text-xs text-muted-foreground hover:text-foreground"
            disabled={isSubmitting || accounts.length === 0}
            onClick={() => onSaveAndPublish(true)}
          >
            预演检查
          </Button>
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              className="h-9 px-3.5 text-xs"
              disabled={isSubmitting || accounts.length === 0}
              onClick={onSaveDraft}
            >
              {editingCardId ? '保存模板' : '存为草稿/模板'}
            </Button>
            <Button
              type="button"
              size="sm"
              className="h-9 px-5 text-xs font-medium"
              disabled={isSubmitting || accounts.length === 0}
              onClick={() => onSaveAndPublish(false)}
            >
              {isSubmitting && <Loader2 className="size-3.5 animate-spin" />}
              {isSubmitting ? '正在发布…' : '立即发布'}
            </Button>
          </div>
        </div>
      </div>

      {/* Publish / Dry-Run Result Feedback */}
      {publishPreview && (
        <div
          className={cn(
            'rounded-lg border p-4 text-xs space-y-2',
            publishPreview.ok
              ? 'border-emerald-500/35 bg-emerald-500/10'
              : 'border-destructive/40 bg-destructive/10'
          )}
        >
          <div className="flex flex-wrap items-center justify-between gap-2 font-semibold">
            <span>
              {publishPreview.dry_run ? '预演检查结果（尚未发布到闲鱼）' : '商品发布结果'}
            </span>
            <StatusBadge
              tone={
                publishPreview.ok
                  ? publishPreview.dry_run
                    ? 'warning'
                    : 'success'
                  : 'danger'
              }
              dot
              label={
                publishPreview.ok
                  ? publishPreview.dry_run
                    ? '检查通过'
                    : '已成功上架'
                  : '需要处理'
              }
            />
          </div>
          <p className="text-muted-foreground">{publishPreview.message}</p>
          <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
            {publishPreview.platform_item_id ? (
              <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                <span>商品编号：</span>
                <CopyableText
                  value={publishPreview.platform_item_id}
                  label="闲鱼商品编号"
                  className="text-xs"
                />
              </span>
            ) : (
              <span />
            )}
            {!publishPreview.dry_run && publishPreview.ok && (
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-8 bg-background text-xs"
                onClick={() => navigate('/items')}
              >
                查看在售商品
              </Button>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
