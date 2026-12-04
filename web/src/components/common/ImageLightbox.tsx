import { useEffect, useMemo, useState } from 'react'
import { ChevronLeft, ChevronRight, X } from 'lucide-react'
import { resolveMediaUrl } from '@/lib/utils'
import { Button } from '@/components/ui/button'

export interface ImageLightboxProps {
  images: string[]
  initialIndex?: number
  open: boolean
  onClose: () => void
  title?: string
}

export function ImageLightbox({
  images,
  initialIndex = 0,
  open,
  onClose,
  title,
}: ImageLightboxProps) {
  const resolvedImages = useMemo(
    () => images.map((src) => resolveMediaUrl(src)).filter(Boolean),
    [images]
  )

  const [index, setIndex] = useState(0)

  useEffect(() => {
    if (!open) return
    const clamped =
      resolvedImages.length === 0
        ? 0
        : Math.max(0, Math.min(initialIndex, resolvedImages.length - 1))
    setIndex(clamped)
  }, [open, initialIndex, resolvedImages.length])

  useEffect(() => {
    if (!open || resolvedImages.length === 0) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        onClose()
      } else if (e.key === 'ArrowLeft' && resolvedImages.length > 1) {
        e.preventDefault()
        setIndex((prev) => (prev - 1 + resolvedImages.length) % resolvedImages.length)
      } else if (e.key === 'ArrowRight' && resolvedImages.length > 1) {
        e.preventDefault()
        setIndex((prev) => (prev + 1) % resolvedImages.length)
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open, resolvedImages.length, onClose])

  if (!open || resolvedImages.length === 0) return null

  const total = resolvedImages.length
  const safeIndex = Math.max(0, Math.min(index, total - 1))
  const currentSrc = resolvedImages[safeIndex]

  const goPrev = () => setIndex((prev) => (prev - 1 + total) % total)
  const goNext = () => setIndex((prev) => (prev + 1) % total)

  return (
    <div
      className="fixed inset-0 z-50 flex flex-col bg-black/85 backdrop-blur-sm"
      role="dialog"
      aria-modal="true"
      aria-label={title || '图片预览'}
      onClick={onClose}
    >
      <div
        className="flex items-center justify-between px-4 py-3 text-white/90"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center gap-3 min-w-0">
          <span className="rounded-md bg-white/15 px-2 py-0.5 text-xs font-medium tabular-nums">
            {safeIndex + 1} / {total}
          </span>
          {title && (
            <span className="truncate text-sm font-medium" title={title}>
              {title}
            </span>
          )}
        </div>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="关闭预览"
          onClick={onClose}
          className="text-white/80 hover:bg-white/15 hover:text-white"
        >
          <X className="size-5" />
        </Button>
      </div>

      <div
        className="relative flex flex-1 items-center justify-center p-4"
        onClick={(e) => e.stopPropagation()}
      >
        {total > 1 && (
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label="上一张"
            onClick={goPrev}
            className="absolute left-4 z-10 size-10 rounded-full bg-white/10 text-white hover:bg-white/25 hover:text-white"
          >
            <ChevronLeft className="size-6" />
          </Button>
        )}

        <img
          src={currentSrc}
          alt={title || `图片 ${safeIndex + 1}`}
          className="max-h-[82vh] max-w-[88vw] rounded-lg object-contain shadow-2xl select-none"
        />

        {total > 1 && (
          <Button
            type="button"
            variant="ghost"
            size="icon"
            aria-label="下一张"
            onClick={goNext}
            className="absolute right-4 z-10 size-10 rounded-full bg-white/10 text-white hover:bg-white/25 hover:text-white"
          >
            <ChevronRight className="size-6" />
          </Button>
        )}
      </div>
    </div>
  )
}
