import * as React from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plus, ShieldCheck, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { StatusBadge } from '@/components/common/StatusBadge'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { errorMessage, formatPrice } from '@/lib/utils'
import type { ProductSupplierBinding, SupplierRecord } from '@/types/index'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { DELIVERY_METHOD_OPTIONS, WARRANTY_OPTIONS } from './ruleHelpers'

export interface ProductBindingsSectionProps {
  productId: number
  productWarrantyType: string
  productDeliveryMethod: string
  suppliers: SupplierRecord[]
}

function labelForWarranty(raw: string): string {
  const found = WARRANTY_OPTIONS.find((w) => w.value === raw)
  return found ? found.label : raw || '未设置'
}

function labelForDeliveryMethod(raw: string): string {
  const found = DELIVERY_METHOD_OPTIONS.find((d) => d.value === raw)
  return found ? found.label : raw || '自动直发'
}

export function ProductBindingsSection({
  productId,
  productWarrantyType,
  productDeliveryMethod,
  suppliers,
}: ProductBindingsSectionProps): React.JSX.Element {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const bindingsQuery = useQuery({
    queryKey: ['product-bindings', productId],
    queryFn: () => apiClient.listProductBindings(productId),
    enabled: productId > 0,
  })

  const bindings = bindingsQuery.data ?? []

  const [addOpen, setAddOpen] = React.useState(false)
  const [newSupplierId, setNewSupplierId] = React.useState('')
  const [newUpstreamSku, setNewUpstreamSku] = React.useState('')
  const [newWarrantyTier, setNewWarrantyTier] = React.useState(
    productWarrantyType || 'first_login'
  )
  const [newDeliveryMethod, setNewDeliveryMethod] = React.useState(
    productDeliveryMethod || 'auto'
  )
  const [newPriority, setNewPriority] = React.useState('100')

  React.useEffect(() => {
    if (!newSupplierId && suppliers.length > 0) {
      setNewSupplierId(String(suppliers[0].id))
    }
  }, [suppliers, newSupplierId])

  React.useEffect(() => {
    if (!addOpen) {
      setNewWarrantyTier(productWarrantyType || 'first_login')
      setNewDeliveryMethod(productDeliveryMethod || 'auto')
    }
  }, [addOpen, productWarrantyType, productDeliveryMethod])

  const invalidateAll = () => {
    void qc.invalidateQueries({ queryKey: ['product-bindings', productId] })
    void qc.invalidateQueries({ queryKey: ['products'] })
  }

  const createMutation = useMutation({
    mutationFn: () =>
      apiClient.createProductBinding(productId, {
        supplier_id: Number(newSupplierId),
        upstream_sku: newUpstreamSku.trim(),
        warranty_tier: newWarrantyTier,
        delivery_method: newDeliveryMethod,
        priority: Math.max(1, Math.floor(Number(newPriority) || 100)),
        enabled: true,
      }),
    onSuccess: () => {
      toast.success('已添加备选货源绑定，请点击「立即验证」确认可用后参与比价')
      setNewUpstreamSku('')
      setNewPriority('100')
      setAddOpen(false)
      invalidateAll()
    },
    onError: (err) => toast.error(errorMessage(err, '添加货源绑定失败')),
  })

  const verifyMutation = useMutation({
    mutationFn: (bindingId: number) =>
      apiClient.verifyProductBinding(productId, bindingId),
    onSuccess: (res) => {
      invalidateAll()
      if (res.ok) {
        const cost = res.binding?.last_cost_cny
        const stock = res.binding?.last_stock
        const parts: string[] = []
        if (cost !== null && cost !== undefined) parts.push(`进价 ${formatPrice(cost)}`)
        if (stock !== null && stock !== undefined) parts.push(`库存 ${stock}`)
        toast.success(
          `货源验证通过${parts.length > 0 ? `（${parts.join('，')}）` : ''}`
        )
      } else {
        toast.error(res.error || res.compatibility_warnings?.[0] || '货源验证未通过')
      }
    },
    onError: (err) => toast.error(errorMessage(err, '验证货源绑定失败')),
  })

  const toggleMutation = useMutation({
    mutationFn: ({ bindingId, enabled }: { bindingId: number; enabled: boolean }) =>
      apiClient.patchProductBinding(productId, bindingId, { enabled }),
    onSuccess: () => {
      invalidateAll()
    },
    onError: (err) => toast.error(errorMessage(err, '更新货源启用状态失败')),
  })

  const deleteMutation = useMutation({
    mutationFn: (bindingId: number) =>
      apiClient.deleteProductBinding(productId, bindingId),
    onSuccess: () => {
      toast.success('已删除货源绑定')
      invalidateAll()
    },
    onError: (err) => toast.error(errorMessage(err, '删除货源绑定失败')),
  })

  const renderStatusBadge = (b: ProductSupplierBinding) => {
    if (!b.enabled) {
      return <StatusBadge tone="neutral" label="已停用" />
    }
    if (b.verified) {
      return <StatusBadge tone="success" label="已验证" dot />
    }
    return <StatusBadge tone="warning" label="未验证" dot />
  }

  return (
    <div className="space-y-3 rounded-lg border bg-muted/15 p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="space-y-0.5">
          <div className="text-xs font-medium text-foreground">
            多货源比价与自动容灾绑定 ({bindings.length})
          </div>
          <p className="text-[11px] text-muted-foreground">
            仅同质保、同发货方式且验证通过的启用货源参与比价，优先选最低成本；主货源断货时自动切换备选。
          </p>
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="h-8 text-xs shrink-0"
          disabled={suppliers.length === 0}
          onClick={() => setAddOpen((prev) => !prev)}
        >
          <Plus className="size-3.5" />
          {addOpen ? '收起添加' : '添加备选货源'}
        </Button>
      </div>

      {addOpen && (
        <div className="space-y-3 rounded-md border bg-background p-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="min-w-0 space-y-1">
              <Label htmlFor="bind-supplier" className="text-xs">
                备选供货商 *
              </Label>
              <Select value={newSupplierId} onValueChange={setNewSupplierId}>
                <SelectTrigger id="bind-supplier" className="h-8 text-xs">
                  <SelectValue placeholder="请选择供货商" />
                </SelectTrigger>
                <SelectContent>
                  {suppliers.map((s) => (
                    <SelectItem key={s.id} value={String(s.id)}>
                      {s.name} ({s.adapter})
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="min-w-0 space-y-1">
              <Label htmlFor="bind-sku" className="text-xs">
                上游商品编号 (SKU) *
              </Label>
              <Input
                id="bind-sku"
                spellCheck={false}
                autoComplete="off"
                className="h-8 font-mono text-xs"
                placeholder="输入该供货商对应的 SKU"
                value={newUpstreamSku}
                onChange={(e) => setNewUpstreamSku(e.target.value)}
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <div className="min-w-0 space-y-1">
              <Label htmlFor="bind-warranty" className="text-xs">
                质保等级
              </Label>
              <Select value={newWarrantyTier} onValueChange={setNewWarrantyTier}>
                <SelectTrigger id="bind-warranty" className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {WARRANTY_OPTIONS.map((w) => (
                    <SelectItem key={w.value} value={w.value}>
                      {w.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="min-w-0 space-y-1">
              <Label htmlFor="bind-method" className="text-xs">
                发货方式
              </Label>
              <Select value={newDeliveryMethod} onValueChange={setNewDeliveryMethod}>
                <SelectTrigger id="bind-method" className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {DELIVERY_METHOD_OPTIONS.map((m) => (
                    <SelectItem key={m.value} value={m.value}>
                      {m.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="min-w-0 space-y-1">
              <Label htmlFor="bind-priority" className="text-xs">
                优先级 (越小越优先)
              </Label>
              <Input
                id="bind-priority"
                type="number"
                min="1"
                className="h-8 text-xs tabular-nums"
                value={newPriority}
                onChange={(e) => setNewPriority(e.target.value)}
              />
            </div>
          </div>

          <div className="flex items-center justify-end gap-2">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 text-xs"
              onClick={() => setAddOpen(false)}
            >
              取消
            </Button>
            <ActionLockButton
              lockKey={`binding:create:${productId}`}
              size="sm"
              className="h-8 text-xs"
              externalLoading={createMutation.isPending}
              loadingText="添加中…"
              disabled={!newSupplierId || !newUpstreamSku.trim()}
              onAction={() =>
                runLocked(`binding:create:${productId}`, () =>
                  createMutation.mutateAsync()
                )
              }
            >
              保存绑定
            </ActionLockButton>
          </div>
        </div>
      )}

      {bindingsQuery.isLoading ? (
        <div className="text-xs text-muted-foreground py-2">加载货源绑定列表…</div>
      ) : bindings.length === 0 ? (
        <div className="rounded-md border border-dashed bg-background/60 px-3 py-2.5 text-xs text-muted-foreground">
          暂无多货源绑定记录，保存主供货商后会自动同步一条主绑定，也可点击右上角添加备选货源。
        </div>
      ) : (
        <div className="space-y-2">
          {bindings.map((b) => (
            <div
              key={b.id}
              className="flex flex-col gap-2 rounded-md border bg-background px-3 py-2.5 text-xs sm:flex-row sm:items-center sm:justify-between"
            >
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-semibold text-foreground">
                    {b.supplier_name || `供货商 #${b.supplier_id}`}
                  </span>
                  <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                    {b.upstream_sku}
                  </code>
                  <StatusBadge
                    tone="neutral"
                    label={`P${b.priority}`}
                    className="font-mono text-[10px]"
                  />
                  {renderStatusBadge(b)}
                </div>

                <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
                  <span>质保：{labelForWarranty(b.warranty_tier)}</span>
                  <span>方式：{labelForDeliveryMethod(b.delivery_method)}</span>
                  <span>
                    最近进价：
                    {b.last_cost_cny !== null && b.last_cost_cny !== undefined
                      ? formatPrice(b.last_cost_cny)
                      : '未检测'}
                  </span>
                  <span>
                    库存：
                    {b.last_stock !== null && b.last_stock !== undefined
                      ? b.last_stock
                      : '未知'}
                  </span>
                </div>

                {b.last_error && (
                  <div className="text-[11px] text-destructive break-all">
                    最近错误：{b.last_error}
                  </div>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-2 shrink-0">
                <ActionLockButton
                  lockKey={`binding:verify:${b.id}`}
                  variant="outline"
                  size="sm"
                  className="h-8 px-2.5 text-xs"
                  loadingText="验证中…"
                  onAction={() =>
                    runLocked(`binding:verify:${b.id}`, () =>
                      verifyMutation.mutateAsync(b.id)
                    )
                  }
                >
                  <ShieldCheck className="size-3.5" />
                  立即验证
                </ActionLockButton>

                <Switch
                  checked={Boolean(b.enabled)}
                  disabled={
                    isLocked(`binding:toggle:${b.id}`) ||
                    isLocked(`binding:delete:${b.id}`)
                  }
                  aria-label={`启用货源绑定 ${b.supplier_name || b.supplier_id} ${b.upstream_sku}`}
                  onCheckedChange={(enabled) => {
                    void runLocked(`binding:toggle:${b.id}`, () =>
                      toggleMutation.mutateAsync({ bindingId: b.id, enabled })
                    )
                  }}
                />

                <ActionLockButton
                  lockKey={`binding:delete:${b.id}`}
                  variant="ghost"
                  size="icon-sm"
                  className="size-8 text-destructive hover:text-destructive"
                  aria-label={`删除货源绑定 ${b.upstream_sku}`}
                  onAction={() =>
                    runLocked(`binding:delete:${b.id}`, () =>
                      deleteMutation.mutateAsync(b.id)
                    )
                  }
                >
                  <Trash2 className="size-3.5" />
                </ActionLockButton>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
