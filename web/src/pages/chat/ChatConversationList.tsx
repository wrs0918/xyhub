import { Loader2, Search, User } from 'lucide-react'
import { buildChatMediaUrl } from '@/lib/api'
import { cn } from '@/lib/utils'
import { RelativeTimeTicker } from '@/components/common/RelativeTimeTicker'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { ScrollArea } from '@/components/ui/scroll-area'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Switch } from '@/components/ui/switch'
import type { Account } from '@/types/index'
import type { NormalizedConversation } from './chatHelpers'

export interface ChatConversationListProps {
  mobileShowThread: boolean
  searchText: string
  onSearchTextChange: (value: string) => void
  accountFilter: string
  onAccountFilterChange: (value: string) => void
  accounts: Account[]
  unreadOnly: boolean
  onUnreadOnlyChange: (value: boolean) => void
  roleFilter: 'all' | 'seller' | 'buyer'
  onRoleFilterChange: (value: 'all' | 'seller' | 'buyer') => void
  isLoading: boolean
  isFetching: boolean
  conversations: NormalizedConversation[]
  filteredConversations: NormalizedConversation[]
  conversationsTotal: number
  convLimit: number
  onLoadMore: () => void
  activeConvKey: string | null
  brokenAvatars: Record<string, boolean>
  onMarkAvatarBroken: (key: string) => void
  getConvAiPauseInfo: (conv: NormalizedConversation) => { isPaused: boolean }
  isConvAiActive: (conv: NormalizedConversation) => boolean
  onSelectConversation: (conv: NormalizedConversation) => void
}

export function ChatConversationList({
  mobileShowThread,
  searchText,
  onSearchTextChange,
  accountFilter,
  onAccountFilterChange,
  accounts,
  unreadOnly,
  onUnreadOnlyChange,
  roleFilter,
  onRoleFilterChange,
  isLoading,
  isFetching,
  conversations,
  filteredConversations,
  conversationsTotal,
  convLimit,
  onLoadMore,
  activeConvKey,
  brokenAvatars,
  onMarkAvatarBroken,
  getConvAiPauseInfo,
  isConvAiActive,
  onSelectConversation,
}: ChatConversationListProps) {
  return (
    <div
      className={cn(
        'flex min-h-0 min-w-0 flex-col overflow-hidden md:col-span-5 md:border-r md:border-border lg:col-span-3',
        mobileShowThread ? 'hidden md:flex' : 'flex'
      )}
    >
      <div className="space-y-2 border-b border-border p-2.5">
        <div className="relative">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            aria-label="搜索买家、商品或聊天内容"
            autoComplete="off"
            value={searchText}
            onChange={(e) => onSearchTextChange(e.target.value)}
            placeholder="搜索买家、商品或内容…"
            className="h-8 pl-8 text-xs"
          />
        </div>

        <div className="flex items-center justify-between gap-2">
          <Select value={accountFilter} onValueChange={onAccountFilterChange}>
            <SelectTrigger aria-label="按闲鱼账号筛选会话" className="h-8 min-w-0 flex-1 text-xs">
              <SelectValue placeholder="全部账号" />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部账号</SelectItem>
              {accounts.map((acc) => (
                <SelectItem key={acc.id} value={String(acc.id)}>
                  {acc.nickname || acc.account_id}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground cursor-pointer">
            <Switch
              checked={unreadOnly}
              onCheckedChange={onUnreadOnlyChange}
              aria-label="仅看未读会话"
            />
            仅未读
          </label>
        </div>

        <div className="grid grid-cols-3 gap-1 rounded-md bg-muted/55 p-0.5 text-[11px]">
          {(
            [
              { value: 'all', label: '全部' },
              { value: 'seller', label: '买家咨询' },
              { value: 'buyer', label: '我的买单' },
            ] as const
          ).map((opt) => (
            <button
              key={opt.value}
              type="button"
              onClick={() => onRoleFilterChange(opt.value)}
              className={cn(
                'h-7 rounded-[5px] px-1.5 text-center font-medium transition-colors cursor-pointer',
                roleFilter === opt.value
                  ? 'bg-card font-semibold text-primary shadow-2xs dark:bg-primary/20 dark:text-blue-200'
                  : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {opt.label}
            </button>
          ))}
        </div>
      </div>

      <ScrollArea className="min-h-0 w-full flex-1">
        {isLoading ? (
          <div className="space-y-2 p-2.5">
            {Array.from({ length: 7 }).map((_, i) => (
              <Skeleton key={i} className="h-14 w-full rounded-md" />
            ))}
          </div>
        ) : filteredConversations.length === 0 ? (
          <div className="p-6 text-center text-xs text-muted-foreground">暂无匹配的会话</div>
        ) : (
          <div className="w-full min-w-0 divide-y divide-border/70">
            {filteredConversations.map((conv) => {
              const isActive = activeConvKey === conv.key
              const convPause = getConvAiPauseInfo(conv)
              return (
                <button
                  key={conv.key}
                  type="button"
                  onClick={() => onSelectConversation(conv)}
                  className={cn(
                    'flex min-h-[60px] w-full max-w-full min-w-0 items-start gap-2.5 overflow-hidden border-l-2 px-3 py-2.5 text-left transition-colors cursor-pointer',
                    isActive
                      ? 'border-l-primary bg-primary/[0.07] dark:border-l-blue-400 dark:bg-primary/15'
                      : 'border-l-transparent hover:bg-muted/45'
                  )}
                >
                  {conv.buyerAvatar && !brokenAvatars[conv.key] ? (
                    <img
                      src={buildChatMediaUrl(conv.buyerAvatar)}
                      alt={conv.buyerNick}
                      onError={() => onMarkAvatarBroken(conv.key)}
                      className="size-8 shrink-0 rounded-full bg-muted object-cover"
                    />
                  ) : (
                    <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-muted text-muted-foreground">
                      <User className="size-3.5" />
                    </div>
                  )}
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex min-w-0 items-center justify-between gap-1">
                      <div className="flex min-w-0 items-center gap-1">
                        <span className="truncate text-xs font-medium text-foreground">
                          {conv.buyerNick}
                        </span>
                        {conv.role === 'buyer' && (
                          <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-[10px] text-muted-foreground">
                            买单
                          </span>
                        )}
                        {isConvAiActive(conv) && convPause.isPaused && (
                          <span className="shrink-0 rounded bg-amber-500/14 px-1 py-0.5 text-[10px] text-amber-800 dark:text-amber-300">
                            人工
                          </span>
                        )}
                      </div>
                      <RelativeTimeTicker
                        value={conv.lastMessageAt}
                        className="shrink-0 text-[10px] text-muted-foreground tabular-nums"
                      />
                    </div>
                    {conv.itemTitle && (
                      <div className="truncate text-[11px] text-muted-foreground">
                        {conv.itemTitle}
                      </div>
                    )}
                    <div className="flex min-w-0 items-center justify-between gap-2">
                      <span className="truncate text-xs text-muted-foreground">
                        {conv.lastMessage || '（无文本内容）'}
                      </span>
                      {conv.unreadCount > 0 && (
                        <Badge
                          variant="destructive"
                          className="h-4 min-w-4 shrink-0 px-1 text-[10px] tabular-nums"
                        >
                          {conv.unreadCount}
                        </Badge>
                      )}
                    </div>
                  </div>
                </button>
              )
            })}
            {conversationsTotal > conversations.length && convLimit < 500 && (
              <div className="p-2 text-center">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 w-full text-xs"
                  disabled={isFetching}
                  onClick={onLoadMore}
                >
                  {isFetching && <Loader2 className="size-3 animate-spin" />}
                  加载更多（{conversations.length} / {conversationsTotal}）
                </Button>
              </div>
            )}
          </div>
        )}
      </ScrollArea>
    </div>
  )
}
