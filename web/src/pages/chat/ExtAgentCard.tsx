import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, ChevronRight, Loader2, Plug } from 'lucide-react'
import { toast } from 'sonner'
import { apiClient } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

export function ExtAgentCard() {
  const qc = useQueryClient()
  const [open, setOpen] = useState(false)
  const [enabled, setEnabled] = useState(false)
  const [protocol, setProtocol] = useState<'webhook_v1' | 'dify' | 'fastgpt'>('dify')
  const [baseUrl, setBaseUrl] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [timeoutSec, setTimeoutSec] = useState('20')
  const [passStage, setPassStage] = useState(true)
  const [testing, setTesting] = useState(false)
  const [testResult, setTestResult] = useState<string>('')

  const cfgQuery = useQuery({
    queryKey: ['ext-agent-config'],
    queryFn: () => apiClient.getExtAgentConfig(),
  })

  useEffect(() => {
    if (cfgQuery.data) {
      setEnabled(Boolean(cfgQuery.data.enabled))
      setProtocol(cfgQuery.data.protocol || 'webhook_v1')
      setBaseUrl(cfgQuery.data.base_url || '')
      setTimeoutSec(String(cfgQuery.data.timeout_sec || 20))
      setPassStage(Boolean(cfgQuery.data.pass_order_stage))
    }
  }, [cfgQuery.data])

  const saveMutation = useMutation({
    mutationFn: () =>
      apiClient.putExtAgentConfig({
        enabled,
        protocol,
        base_url: baseUrl.trim(),
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
        timeout_sec: Math.max(3, Math.min(60, Number(timeoutSec) || 20)),
        pass_order_stage: passStage,
      }),
    onSuccess: () => {
      setApiKey('')
      void qc.invalidateQueries({ queryKey: ['ext-agent-config'] })
      toast.success('外部 Agent 配置已保存')
    },
    onError: (err) => toast.error(errorMessage(err, '保存外部 Agent 配置失败')),
  })

  const handleTest = async () => {
    setTesting(true)
    setTestResult('')
    try {
      const res = await apiClient.testExtAgent({
        protocol,
        base_url: baseUrl.trim(),
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
      })
      if (res.ok) {
        const msg = `${res.message}${res.reply_text ? `｜回复：${res.reply_text.slice(0, 60)}` : ''}`
        setTestResult(msg)
        toast.success('外部 Agent 测试连通')
      } else {
        setTestResult(res.message)
        toast.warning(res.message)
      }
    } catch (err) {
      const msg = errorMessage(err, '测试失败')
      setTestResult(msg)
      toast.error(msg)
    } finally {
      setTesting(false)
    }
  }

  return (
    <div className="rounded-lg border bg-card">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center justify-between px-4 py-3 text-left text-xs font-medium text-foreground cursor-pointer"
      >
        <span className="inline-flex items-center gap-2">
          <Plug className="size-3.5 text-muted-foreground" />
          外部 Agent 工作流对接（Dify / FastGPT / Webhook）
          {enabled && (
            <span className="rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-300">
              已启用 · {protocol}
            </span>
          )}
        </span>
        {open ? <ChevronDown className="size-4 text-muted-foreground" /> : <ChevronRight className="size-4 text-muted-foreground" />}
      </button>

      {open && (
        <div className="border-t border-border px-4 py-3.5 space-y-3">
          <p className="text-[11px] text-muted-foreground">
            未命中关键词规则时，优先转发给你的 Dify / FastGPT / 自定义 HTTP Agent；对方未接手或超时时自动回落内置 AI 客服，外部回复仍须经过违禁词合规门控。
          </p>

          <div className="flex flex-wrap items-center justify-between gap-3">
            <label className="flex items-center gap-2 text-xs font-medium cursor-pointer">
              <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="启用外部 Agent" />
              <span>启用外部 Agent 优先接管</span>
            </label>
            <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer">
              <Switch checked={passStage} onCheckedChange={setPassStage} aria-label="携带订单阶段" />
              <span>携带买家订单阶段</span>
            </label>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <div className="space-y-1">
              <Label htmlFor="ext-agent-proto" className="text-xs">协议</Label>
              <Select value={protocol} onValueChange={(v) => setProtocol(v as 'webhook_v1' | 'dify' | 'fastgpt')}>
                <SelectTrigger id="ext-agent-proto" className="h-8 text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="dify">Dify</SelectItem>
                  <SelectItem value="fastgpt">FastGPT</SelectItem>
                  <SelectItem value="webhook_v1">Webhook v1</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1 sm:col-span-2">
              <Label htmlFor="ext-agent-url" className="text-xs">接口地址</Label>
              <Input
                id="ext-agent-url"
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
                placeholder="例如 https://api.dify.ai 或自建域名"
                className="h-8 text-xs"
              />
            </div>
          </div>

          <div className="grid gap-3 sm:grid-cols-3">
            <div className="space-y-1 sm:col-span-2">
              <Label htmlFor="ext-agent-key" className="text-xs">
                API Key / Bearer Token {cfgQuery.data?.has_api_key ? '（已保存，留空不改）' : '（选填）'}
              </Label>
              <Input
                id="ext-agent-key"
                type="password"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                placeholder="app-xxxx..."
                className="h-8 text-xs"
              />
            </div>
            <div className="space-y-1">
              <Label htmlFor="ext-agent-timeout" className="text-xs">超时（秒）</Label>
              <Input
                id="ext-agent-timeout"
                type="number"
                min="3"
                max="60"
                value={timeoutSec}
                onChange={(e) => setTimeoutSec(e.target.value)}
                className="h-8 text-xs"
              />
            </div>
          </div>

          {testResult && (
            <div className="rounded bg-muted/40 px-2.5 py-1.5 text-xs text-foreground break-words">
              {testResult}
            </div>
          )}

          <div className="flex items-center justify-end gap-2">
            <Button type="button" variant="outline" size="sm" className="h-8 text-xs" disabled={testing || !baseUrl.trim()} onClick={() => void handleTest()}>
              {testing && <Loader2 className="size-3.5 animate-spin" />}
              测试连通
            </Button>
            <Button type="button" size="sm" className="h-8 text-xs" disabled={saveMutation.isPending} onClick={() => saveMutation.mutate()}>
              {saveMutation.isPending && <Loader2 className="size-3.5 animate-spin" />}
              保存配置
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}
