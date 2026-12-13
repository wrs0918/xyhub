import * as React from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Eye, EyeOff } from 'lucide-react'
import { toast } from 'sonner'
import { ActionLockButton } from '@/components/common/ActionLockButton'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import type { SupplierInput, SupplierRecord } from '@/types/index'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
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
import { Textarea } from '@/components/ui/textarea'
import type { AdapterPreset } from './supplierHelpers'

export interface SupplierFormDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing: SupplierRecord | null
  adapters: AdapterPreset[]
}

export function SupplierFormDialog({
  open,
  onOpenChange,
  editing,
  adapters,
}: SupplierFormDialogProps) {
  const qc = useQueryClient()
  const { isLocked, runLocked } = useActionLock()

  const [name, setName] = React.useState('')
  const [adapter, setAdapter] = React.useState('generic_http')
  const [baseUrl, setBaseUrl] = React.useState('https://api.example.com/v1')
  const [apiKey, setApiKey] = React.useState('')
  const [showKey, setShowKey] = React.useState(false)
  const [enabled, setEnabled] = React.useState(true)
  const [configText, setConfigText] = React.useState('{}')
  const [configErr, setConfigErr] = React.useState('')

  React.useEffect(() => {
    if (!open) return
    if (editing) {
      setName(editing.name)
      setAdapter(editing.adapter)
      setBaseUrl(editing.base_url || '')
      setApiKey('')
      setShowKey(false)
      setEnabled(Boolean(editing.enabled))
      setConfigText(
        editing.config && Object.keys(editing.config).length > 0
          ? JSON.stringify(editing.config, null, 2)
          : '{}'
      )
      setConfigErr('')
    } else {
      const preset = adapters.find((a) => a.key === 'generic_http') ?? adapters[0]
      setName('')
      setAdapter(preset?.key || 'generic_http')
      setBaseUrl(preset?.default_base_url || 'https://api.example.com/v1')
      setApiKey('')
      setShowKey(false)
      setEnabled(true)
      setConfigText(
        preset?.config_example ? JSON.stringify(preset.config_example, null, 2) : '{}'
      )
      setConfigErr('')
    }
  }, [open, editing, adapters])

  const handleAdapterChange = (nextKey: string) => {
    setAdapter(nextKey)
    if (!editing) {
      const preset = adapters.find((a) => a.key === nextKey)
      if (preset?.default_base_url) setBaseUrl(preset.default_base_url)
      if (preset?.config_example) {
        setConfigText(JSON.stringify(preset.config_example, null, 2))
      } else {
        setConfigText('{}')
      }
    }
  }

  const saveMutation = useMutation({
    mutationFn: async () => {
      let parsedConfig: Record<string, unknown> = {}
      if (configText.trim()) {
        try {
          const obj = JSON.parse(configText)
          if (!obj || typeof obj !== 'object' || Array.isArray(obj)) {
            throw new Error('配置必须是 JSON 对象')
          }
          parsedConfig = obj as Record<string, unknown>
        } catch (err) {
          setConfigErr(errorMessage(err, 'JSON 格式无效'))
          throw err
        }
      }
      setConfigErr('')

      const payload: SupplierInput = {
        name: name.trim(),
        adapter,
        base_url: baseUrl.trim(),
        enabled,
        config: parsedConfig,
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
      }

      if (editing) {
        return apiClient.patchSupplier(editing.id, payload)
      }
      return apiClient.createSupplier(payload)
    },
    onSuccess: () => {
      toast.success(editing ? '货源配置已更新' : '货源已创建')
      onOpenChange(false)
      void qc.invalidateQueries({ queryKey: ['suppliers'] })
    },
    onError: (err) => {
      toast.error(errorMessage(err, '保存货源失败'))
    },
  })

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? `编辑货源：${editing.name}` : '新增上游货源'}</DialogTitle>
          <DialogDescription>
            通过通用 HTTP 货源适配器对接上游 API，密钥加密存储且不在前端回显。
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-4 py-1">
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="min-w-0 space-y-1.5">
              <Label htmlFor="sup-name">货源名称 *</Label>
              <Input
                id="sup-name"
                placeholder="例如：主力 HTTP 货源"
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </div>

            <div className="min-w-0 space-y-1.5">
              <Label htmlFor="sup-adapter">适配器类型</Label>
              <Select value={adapter} onValueChange={handleAdapterChange}>
                <SelectTrigger id="sup-adapter">
                  <SelectValue placeholder="选择适配器" />
                </SelectTrigger>
                <SelectContent>
                  {adapters.map((a) => (
                    <SelectItem key={a.key} value={a.key}>
                      {a.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="sup-base-url">接口地址 (Base URL) *</Label>
            <Input
              id="sup-base-url"
              placeholder="https://api.example.com/v1"
              spellCheck={false}
              autoComplete="off"
              value={baseUrl}
              onChange={(e) => setBaseUrl(e.target.value)}
            />
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <Label htmlFor="sup-key">API Key / Token</Label>
              {editing?.has_key && (
                <Badge
                  variant="outline"
                  className="text-[11px] text-emerald-700 dark:text-emerald-400"
                >
                  已保存密钥（留空则保持不变）
                </Badge>
              )}
            </div>
            <div className="relative">
              <Input
                id="sup-key"
                type={showKey ? 'text' : 'password'}
                spellCheck={false}
                autoComplete="off"
                placeholder={editing?.has_key ? '•••••••• 留空保持不变' : '输入上游 API Key'}
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                className="pr-9"
              />
              <button
                type="button"
                onClick={() => setShowKey((v) => !v)}
                className="absolute top-1/2 right-2.5 -translate-y-1/2 text-muted-foreground hover:text-foreground cursor-pointer"
                aria-label={showKey ? '隐藏密钥' : '显示密钥'}
              >
                {showKey ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
              </button>
            </div>
          </div>

          <div className="space-y-1.5">
            <Label htmlFor="sup-config">
              扩展配置 (JSON
              {adapter === 'generic_http' ? '，用于定义请求路径与字段提取' : '，可选'})
            </Label>
            <Textarea
              id="sup-config"
              rows={adapter === 'generic_http' ? 6 : 3}
              spellCheck={false}
              autoComplete="off"
              className="font-mono text-xs"
              value={configText}
              onChange={(e) => {
                setConfigText(e.target.value)
                setConfigErr('')
              }}
            />
            {configErr && <p className="text-xs text-destructive">{configErr}</p>}
          </div>

          <div className="flex items-center justify-between rounded-lg border px-3 py-2.5">
            <div>
              <div className="text-sm font-medium">启用此货源</div>
              <div className="text-xs text-muted-foreground">
                停用后所有关联规则将暂停自动代发
              </div>
            </div>
            <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="启用此货源" />
          </div>
        </div>

        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            disabled={saveMutation.isPending || isLocked('sup:save')}
            onClick={() => onOpenChange(false)}
          >
            取消
          </Button>
          <ActionLockButton
            lockKey="sup:save"
            externalLoading={saveMutation.isPending}
            loadingText="正在保存…"
            disabled={!name.trim() || !baseUrl.trim()}
            onAction={() => runLocked('sup:save', () => saveMutation.mutateAsync())}
          >
            {editing ? '保存修改' : '创建货源'}
          </ActionLockButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
