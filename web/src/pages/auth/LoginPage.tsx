import * as React from 'react'
import { AlertCircle, Eye, EyeOff, Loader2 } from 'lucide-react'
import { useActionLock } from '@/hooks/useActionLock'
import { apiClient, setCsrf } from '@/lib/api'
import { errorMessage } from '@/lib/utils'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

export interface LoginPageProps {
  onSuccess?: (user: { username: string; csrf_token: string }) => void
}

export function LoginPage({ onSuccess }: LoginPageProps) {
  const { isLocked, runLocked } = useActionLock()
  const submittingRef = React.useRef(false)
  const [username, setUsername] = React.useState('admin')
  const [password, setPassword] = React.useState('')
  const [showPassword, setShowPassword] = React.useState(false)
  const [loading, setLoading] = React.useState(false)
  const [error, setError] = React.useState('')

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (loading || submittingRef.current || isLocked('auth:login')) return
    if (!username.trim() || !password) {
      setError('请输入管理员账号与密码')
      return
    }
    submittingRef.current = true
    try {
      await runLocked('auth:login', async () => {
        setError('')
        setLoading(true)
        try {
          const res = await apiClient.login(username.trim(), password)
          setCsrf(res.csrf_token || '')
          onSuccess?.({
            username: res.username || username.trim(),
            csrf_token: res.csrf_token || '',
          })
        } catch (err) {
          setError(errorMessage(err, '登录失败，请检查账号或密码是否正确'))
        } finally {
          setLoading(false)
        }
      })
    } finally {
      submittingRef.current = false
    }
  }

  const busy = loading || isLocked('auth:login')

  return (
    <main className="flex min-h-screen w-full flex-col items-center justify-center bg-gradient-to-b from-blue-50/60 via-background to-background px-4 py-12 dark:from-blue-950/20">
      <div className="w-full max-w-[380px] space-y-6">
        {/* Sunlit Daylight Brand Header */}
        <div className="space-y-2 text-center">
          <div className="mx-auto flex size-10 items-center justify-center rounded-xl bg-primary text-xs font-bold tracking-tight text-primary-foreground shadow-sm">
            XY
          </div>
          <div className="space-y-1">
            <h1 className="text-xl font-semibold tracking-tight text-foreground">
              登录 xyhub 管理后台
            </h1>
            <p className="text-xs text-muted-foreground">
              闲鱼与多渠道数字商品自动履约系统
            </p>
          </div>
        </div>

        {/* Elevated Daylight Form Card */}
        <div className="rounded-xl border border-border bg-card p-6 shadow-sm">
          <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
            {error && (
              <Alert variant="destructive" className="py-2.5">
                <AlertCircle className="size-4" />
                <AlertDescription className="text-xs">{error}</AlertDescription>
              </Alert>
            )}

            <div className="space-y-1.5">
              <Label htmlFor="login-username" className="text-xs font-medium">
                管理员账号
              </Label>
              <Input
                id="login-username"
                type="text"
                autoComplete="username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="admin"
                className="h-10 text-sm"
                disabled={busy}
                required
              />
            </div>

            <div className="space-y-1.5">
              <Label htmlFor="login-password" className="text-xs font-medium">
                登录密码
              </Label>
              <div className="relative">
                <Input
                  id="login-password"
                  type={showPassword ? 'text' : 'password'}
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="输入管理密码"
                  className="h-10 pr-10 text-sm"
                  disabled={busy}
                  required
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((prev) => !prev)}
                  className="absolute top-1/2 right-1 flex size-8 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring cursor-pointer"
                  aria-label={showPassword ? '隐藏密码' : '显示密码'}
                >
                  {showPassword ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
                </button>
              </div>
            </div>

            <Button
              type="submit"
              className="mt-1 h-10 w-full text-sm font-medium"
              disabled={busy}
            >
              {busy && <Loader2 className="size-4 animate-spin" />}
              {busy ? '登录中…' : '登录'}
            </Button>
          </form>
        </div>

        <p className="text-center text-xs text-muted-foreground">
          账号凭证与库存数据仅存储于当前私有服务器本地
        </p>
      </div>
    </main>
  )
}
